package store

import (
	"context"
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// TestStores_CostParity runs the same weighted sequence against the memory
// and Redis implementations and requires identical decisions.
func TestStores_CostParity(t *testing.T) {
	r, _ := newMiniRedis(t)
	m := NewMemoryStore(MemoryOptions{SWGranularity: 10})
	t0 := time.UnixMilli(1_700_000_000_000)
	steps := []struct {
		algo string
		at   time.Duration
		cost int64
	}{
		{algorithms.AlgorithmTokenBucket, 0, 4},
		{algorithms.AlgorithmTokenBucket, 0, 4},
		{algorithms.AlgorithmTokenBucket, 0, 4}, // denied
		{algorithms.AlgorithmTokenBucket, 2 * time.Second, 4},
		{algorithms.AlgorithmSlidingWindow, 0, 3},
		{algorithms.AlgorithmSlidingWindow, time.Second, 3},
		{algorithms.AlgorithmSlidingWindow, 2 * time.Second, 3},
		{algorithms.AlgorithmSlidingWindow, 3 * time.Second, 2}, // denied
		{algorithms.AlgorithmSlidingWindow, 3 * time.Second, 1},
	}
	for i, s := range steps {
		p := algorithms.Policy{Limit: 10, RefillPerSecond: 1, Window: 10 * time.Second, Cost: s.cost}
		dr, err := r.Check(context.Background(), s.algo, "parity", p, t0.Add(s.at))
		if err != nil {
			t.Fatal(err)
		}
		dm, _ := m.Check(context.Background(), s.algo, "parity", p, t0.Add(s.at))
		if dr.Allowed != dm.Allowed || dr.Remaining != dm.Remaining {
			t.Fatalf("step %d (%s cost %d): redis %+v vs memory %+v", i, s.algo, s.cost, dr, dm)
		}
		if !dr.Allowed && (dr.RetryAfter-dm.RetryAfter).Abs() > time.Millisecond {
			t.Fatalf("step %d: retry redis %v vs memory %v", i, dr.RetryAfter, dm.RetryAfter)
		}
	}
}

// TestRedisStore_SlidingWindowLargeCost exercises the batched ZADD path
// (costs above the per-call batch size) and the need-th member retry.
func TestRedisStore_SlidingWindowLargeCost(t *testing.T) {
	r, mr := newMiniRedis(t)
	t0 := time.UnixMilli(1_700_000_000_000)
	p := algorithms.Policy{Limit: 2500, Window: time.Minute, Cost: 1200}
	for i := 0; i < 2; i++ {
		if d, err := r.Check(context.Background(), algorithms.AlgorithmSlidingWindow, "big", p, t0.Add(time.Duration(i)*time.Second)); err != nil || !d.Allowed {
			t.Fatalf("batch %d: %+v err=%v", i, d, err)
		}
	}
	members, err := mr.ZMembers("rategate:slidingwindow:big")
	if err != nil || len(members) != 2400 {
		t.Fatalf("ZSET holds %d members (err %v), want one per unit = 2400", len(members), err)
	}
	// 2400 used; cost 1200 needs 1100 units to expire: all 1200 from t0
	// cover it, so retry = t0 + 60s - (t0 + 2s) = 58s.
	d, _ := r.Check(context.Background(), algorithms.AlgorithmSlidingWindow, "big", p, t0.Add(2*time.Second))
	if d.Allowed || d.Remaining != 100 || d.RetryAfter != 58*time.Second {
		t.Fatalf("denied large cost: %+v", d)
	}
}
