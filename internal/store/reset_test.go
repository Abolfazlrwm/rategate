package store

import (
	"context"
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func TestStores_ResetKey(t *testing.T) {
	r, _ := newMiniRedis(t)
	stores := map[string]interface {
		Store
		KeyResetter
	}{"memory": NewMemoryStore(MemoryOptions{}), "redis": r}
	now := time.UnixMilli(1_700_000_000_000)
	p := algorithms.Policy{Limit: 1, RefillPerSecond: 0.001, Window: time.Hour}
	for name, s := range stores {
		for _, algo := range []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow} {
			if existed, err := s.ResetKey(context.Background(), algo, "k"); err != nil || existed {
				t.Fatalf("%s/%s: reset of an untouched key: existed=%v err=%v", name, algo, existed, err)
			}
			_, _ = s.Check(context.Background(), algo, "k", p, now)
			if d, _ := s.Check(context.Background(), algo, "k", p, now); d.Allowed {
				t.Fatalf("%s/%s: limit not enforced", name, algo)
			}
			if existed, err := s.ResetKey(context.Background(), algo, "k"); err != nil || !existed {
				t.Fatalf("%s/%s: reset: existed=%v err=%v", name, algo, existed, err)
			}
			if d, _ := s.Check(context.Background(), algo, "k", p, now); !d.Allowed {
				t.Fatalf("%s/%s: still limited after reset", name, algo)
			}
		}
		if _, err := s.ResetKey(context.Background(), "leakybucket", "k"); err == nil {
			t.Fatalf("%s: unknown algorithm must error", name)
		}
	}
	m := NewMemoryStore(MemoryOptions{})
	if _, err := m.ResetKey(context.Background(), algorithms.AlgorithmAdaptive, "k"); err != nil {
		t.Fatalf("memory adaptive reset: %v", err)
	}
	if _, err := r.ResetKey(context.Background(), algorithms.AlgorithmAdaptive, "k"); err == nil {
		t.Fatal("redis must reject adaptive reset")
	}
}

func TestRedisStore_ResetKeyError(t *testing.T) {
	r, _ := newMiniRedis(t)
	_ = r.Close()
	if _, err := r.ResetKey(context.Background(), algorithms.AlgorithmTokenBucket, "k"); err == nil {
		t.Fatal("reset on a closed client must error")
	}
}
