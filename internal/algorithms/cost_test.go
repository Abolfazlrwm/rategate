package algorithms

import (
	"testing"
	"time"
)

func TestPolicy_UnitsAndCostValidation(t *testing.T) {
	if (Policy{}).Units() != 1 || (Policy{Cost: 7}).Units() != 7 {
		t.Fatal("Units must default to 1 and honor Cost")
	}
	for _, p := range []Policy{
		{Limit: 5, RefillPerSecond: 1, Cost: -1},
		{Limit: 5, RefillPerSecond: 1, Cost: 6},
	} {
		if err := p.Validate(AlgorithmTokenBucket); err == nil {
			t.Fatalf("cost %d with limit %d must be invalid", p.Cost, p.Limit)
		}
	}
	if err := (Policy{Limit: 5, RefillPerSecond: 1, Cost: 5}).Validate(AlgorithmTokenBucket); err != nil {
		t.Fatalf("cost == limit must be valid: %v", err)
	}
}

func TestTokenBucket_Cost(t *testing.T) {
	tb := NewTokenBucket(1)
	now := time.Unix(1_700_000_000, 0)
	p := Policy{Limit: 10, RefillPerSecond: 1, Cost: 4}
	for i, wantRem := range []int64{6, 2} {
		d, _ := tb.Check("k", p, now)
		if !d.Allowed || d.Remaining != wantRem {
			t.Fatalf("check %d: %+v want allowed with remaining %d", i, d, wantRem)
		}
	}
	d, _ := tb.Check("k", p, now)
	if d.Allowed || d.Remaining != 2 || d.RetryAfter != 2*time.Second {
		t.Fatalf("denied check: %+v want remaining 2 untouched, retry 2s", d)
	}
	p.Cost = 2
	if d, _ := tb.Check("k", p, now); !d.Allowed || d.Remaining != 0 {
		t.Fatalf("a cheaper request must still fit: %+v", d)
	}
}

func TestSlidingWindow_CostExact(t *testing.T) {
	sw := NewSlidingWindow(SlidingWindowOptions{Shards: 1, Granularity: 10})
	t0 := time.Unix(1_700_000_000, 0)
	p := Policy{Limit: 10, Window: 10 * time.Second, Cost: 3}
	for i := 0; i < 3; i++ {
		if d, _ := sw.Check("k", p, t0.Add(time.Duration(i)*time.Second)); !d.Allowed {
			t.Fatalf("event %d denied", i)
		}
	}
	at := t0.Add(3 * time.Second)
	// sum=9: cost 2 needs 1 unit to expire -> the t0 bucket, at t0+10s.
	d, _ := sw.Check("k", Policy{Limit: 10, Window: 10 * time.Second, Cost: 2}, at)
	if d.Allowed || d.Remaining != 1 || d.RetryAfter != 7*time.Second {
		t.Fatalf("cost 2: %+v want denied, remaining 1, retry 7s", d)
	}
	// cost 5 needs 4 units: the t0 bucket (3) is not enough, t0+1s is.
	d, _ = sw.Check("k", Policy{Limit: 10, Window: 10 * time.Second, Cost: 5}, at)
	if d.Allowed || d.RetryAfter != 8*time.Second {
		t.Fatalf("cost 5: %+v want retry 8s", d)
	}
	// cost 1 fits exactly.
	if d, _ := sw.Check("k", Policy{Limit: 10, Window: 10 * time.Second}, at); !d.Allowed || d.Remaining != 0 {
		t.Fatalf("cost 1: %+v", d)
	}
}

func TestRetryAfterForCost_AlreadyExpired(t *testing.T) {
	now := time.Unix(100, 0)
	b := []swBucket{{start: time.Unix(10, 0), count: 1}}
	if got := retryAfterForCost(b, 1, time.Second, now); got != 0 {
		t.Fatalf("expired bucket: retry %v want 0", got)
	}
}

func TestSlidingWindow_CostApprox(t *testing.T) {
	sw := NewSlidingWindow(SlidingWindowOptions{Shards: 1, Approximate: true})
	now := time.Unix(1_700_000_000, 0)
	p := Policy{Limit: 10, Window: 10 * time.Second, Cost: 10}
	if d, _ := sw.Check("k", p, now); !d.Allowed {
		t.Fatalf("full-cost request on an empty window denied: %+v", d)
	}
	d, _ := sw.Check("k", Policy{Limit: 10, Window: 10 * time.Second, Cost: 4}, now)
	if d.Allowed || d.RetryAfter <= 0 {
		t.Fatalf("cost 4 after a full burst: %+v want denied with retry", d)
	}
	// After the suggested wait the request fits.
	if d2, _ := sw.Check("k", Policy{Limit: 10, Window: 10 * time.Second, Cost: 4}, now.Add(d.RetryAfter+time.Millisecond)); !d2.Allowed {
		t.Fatalf("not admitted after RetryAfter=%v: %+v", d.RetryAfter, d2)
	}
}

func TestAdaptive_Cost(t *testing.T) {
	a := NewAdaptiveLimiter(AdaptiveOptions{Shards: 1})
	now := time.Unix(1_700_000_000, 0)
	p := Policy{Limit: 10, Window: time.Second, Cost: 6}
	if d, _ := a.Check("k", p, now); !d.Allowed || d.Remaining != 4 {
		t.Fatalf("first: %+v", d)
	}
	d, _ := a.Check("k", p, now)
	if d.Allowed || d.Remaining != 4 || d.RetryAfter != time.Second {
		t.Fatalf("second: %+v want denied with remaining 4", d)
	}
}
