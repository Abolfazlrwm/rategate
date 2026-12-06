//go:build integration

// Integration tests against real Redis servers. They run in CI (see the
// "integration" job in .github/workflows/ci.yml) and locally with:
//
//	RATEGATE_TEST_REDIS_ADDR=localhost:6379 \
//	RATEGATE_TEST_REDIS_CLUSTER_ADDRS=127.0.0.1:7000,127.0.0.1:7001,127.0.0.1:7002 \
//	go test -tags integration -race ./internal/store/
//
// Each test skips when its server is not configured.
package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// testPrefix isolates each test run's keys so reruns never see stale state.
func testPrefix(t *testing.T) string {
	return fmt.Sprintf("rategate-it-%s-%d", t.Name(), time.Now().UnixNano())
}

func realRedis(t *testing.T) (*RedisStore, redis.Cmdable) {
	t.Helper()
	addr := os.Getenv("RATEGATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("RATEGATE_TEST_REDIS_ADDR not set")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("redis at %s: %v", addr, err)
	}
	return NewRedisStoreWithClient(client, testPrefix(t)), client
}

func realCluster(t *testing.T) *ClusterStore {
	t.Helper()
	addrs := os.Getenv("RATEGATE_TEST_REDIS_CLUSTER_ADDRS")
	if addrs == "" {
		t.Skip("RATEGATE_TEST_REDIS_CLUSTER_ADDRS not set")
	}
	s := NewClusterStore(ClusterOptions{Addrs: strings.Split(addrs, ","), KeyPrefix: testPrefix(t)})
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Ping(context.Background()); err != nil {
		t.Fatalf("redis cluster at %s: %v", addrs, err)
	}
	return s
}

// stores returns every configured real backend.
func stores(t *testing.T) map[string]Store {
	t.Helper()
	out := map[string]Store{}
	if os.Getenv("RATEGATE_TEST_REDIS_ADDR") != "" {
		s, _ := realRedis(t)
		out["redis"] = s
	}
	if os.Getenv("RATEGATE_TEST_REDIS_CLUSTER_ADDRS") != "" {
		out["redis-cluster"] = realCluster(t)
	}
	if len(out) == 0 {
		t.Skip("no real Redis configured")
	}
	return out
}

// TestIntegration_ExactlyLimitUnderContention fires many concurrent checks at
// one key from separate goroutines (separate pooled connections) and requires
// that exactly `limit` units are admitted: the Lua scripts must be atomic on a
// real server, not just in miniredis.
func TestIntegration_ExactlyLimitUnderContention(t *testing.T) {
	for name, s := range stores(t) {
		for _, algo := range []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow} {
			t.Run(name+"/"+algo, func(t *testing.T) {
				const limit, workers, perWorker = 50, 16, 20
				p := algorithms.Policy{Limit: limit, RefillPerSecond: 0.0001, Window: time.Hour}
				now := time.Now()
				var admitted atomic.Int64
				var wg sync.WaitGroup
				for w := 0; w < workers; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for i := 0; i < perWorker; i++ {
							d, err := s.Check(context.Background(), algo, "hot", p, now)
							if err != nil {
								t.Error(err)
								return
							}
							if d.Allowed {
								admitted.Add(1)
							}
						}
					}()
				}
				wg.Wait()
				if got := admitted.Load(); got != limit {
					t.Fatalf("admitted %d of %d concurrent requests, want exactly %d", got, workers*perWorker, limit)
				}
			})
		}
	}
}

func TestIntegration_CostAndReset(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			p := algorithms.Policy{Limit: 2500, Window: time.Minute, Cost: 1200}
			for i := 0; i < 2; i++ {
				if d, err := s.Check(ctx, algorithms.AlgorithmSlidingWindow, "bulk", p, now); err != nil || !d.Allowed {
					t.Fatalf("batch %d: %+v %v", i, d, err)
				}
			}
			d, err := s.Check(ctx, algorithms.AlgorithmSlidingWindow, "bulk", p, now)
			if err != nil || d.Allowed || d.Remaining != 100 || d.RetryAfter <= 0 {
				t.Fatalf("third batch: %+v %v", d, err)
			}

			existed, err := s.(KeyResetter).ResetKey(ctx, algorithms.AlgorithmSlidingWindow, "bulk")
			if err != nil || !existed {
				t.Fatalf("reset: existed=%v err=%v", existed, err)
			}
			if d, _ := s.Check(ctx, algorithms.AlgorithmSlidingWindow, "bulk", p, now); !d.Allowed {
				t.Fatal("still limited after reset")
			}
		})
	}
}

// TestIntegration_KeysExpire checks that state is written with a TTL, so idle
// keys do not accumulate in Redis.
func TestIntegration_KeysExpire(t *testing.T) {
	s, client := realRedis(t)
	ctx := context.Background()
	p := algorithms.Policy{Limit: 10, RefillPerSecond: 5, Window: 2 * time.Second}
	for _, algo := range []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow} {
		if _, err := s.Check(ctx, algo, "ttl", p, time.Now()); err != nil {
			t.Fatal(err)
		}
		ttl, err := client.PTTL(ctx, s.prefixed(algo, "ttl")).Result()
		if err != nil {
			t.Fatal(err)
		}
		if ttl <= 0 || ttl > 2*time.Minute {
			t.Fatalf("%s: TTL %v, want a positive, bounded expiry", algo, ttl)
		}
	}
}

// TestIntegration_ClusterSpreadsKeys exercises many keys so that checks land
// on every cluster node (every slot owner) and still behave.
func TestIntegration_ClusterSpreadsKeys(t *testing.T) {
	s := realCluster(t)
	p := algorithms.Policy{Limit: 1, RefillPerSecond: 0.0001}
	now := time.Now()
	for i := 0; i < 200; i++ {
		key := fmt.Sprintf("tenant-%d", i)
		if d, err := s.Check(context.Background(), algorithms.AlgorithmTokenBucket, key, p, now); err != nil || !d.Allowed {
			t.Fatalf("%s first: %+v %v", key, d, err)
		}
		if d, _ := s.Check(context.Background(), algorithms.AlgorithmTokenBucket, key, p, now); d.Allowed {
			t.Fatalf("%s second check admitted", key)
		}
	}
}
