package store

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func TestSupportedAlgorithms(t *testing.T) {
	if got := SupportedAlgorithms("memory"); len(got) != 3 {
		t.Fatalf("memory supports %v, want all three algorithms", got)
	}
	for _, b := range []string{"redis", "redis-cluster"} {
		got := SupportedAlgorithms(b)
		if len(got) != 2 {
			t.Fatalf("%s supports %v, want tokenbucket+slidingwindow", b, got)
		}
		for _, a := range got {
			if a == algorithms.AlgorithmAdaptive {
				t.Fatalf("%s must not advertise adaptive", b)
			}
		}
	}
	if got := SupportedAlgorithms("etcd"); got != nil {
		t.Fatalf("unknown backend: got %v want nil", got)
	}
}

func TestStores_Supports(t *testing.T) {
	m := NewMemoryStore(MemoryOptions{})
	for _, a := range []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow, algorithms.AlgorithmAdaptive} {
		if !m.Supports(a) {
			t.Fatalf("memory store must support %s", a)
		}
	}
	if m.Supports("leakybucket") {
		t.Fatal("memory store must not support unknown algorithms")
	}

	mr := miniredis.RunT(t)
	r := NewRedisStoreWithClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "")
	defer r.Close()
	if !r.Supports(algorithms.AlgorithmTokenBucket) || !r.Supports(algorithms.AlgorithmSlidingWindow) {
		t.Fatal("redis store must support tokenbucket and slidingwindow")
	}
	if r.Supports(algorithms.AlgorithmAdaptive) {
		t.Fatal("redis store must not claim adaptive support")
	}

	var _ AlgorithmSupporter = m
	var _ AlgorithmSupporter = r
	var _ AlgorithmSupporter = &ClusterStore{RedisStore: r}
}
