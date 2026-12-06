package algorithms

import (
	"testing"
	"time"
)

func TestTokenBucket_LimitDecreaseSameInstant(t *testing.T) {
	tb := NewTokenBucket(4)
	now := time.Unix(1_700_000_000, 0)
	if _, err := tb.Check("k", Policy{Limit: 10, RefillPerSecond: 1}, now); err != nil {
		t.Fatal(err)
	}
	admitted := 0
	for i := 0; i < 10; i++ {
		d, _ := tb.Check("k", Policy{Limit: 2, RefillPerSecond: 1}, now)
		if d.Allowed {
			admitted++
		}
	}
	if admitted != 2 {
		t.Fatalf("admitted %d after lowering the limit to 2, want 2", admitted)
	}
}

// TestSlidingWindow_WindowChangeKeepsCounting is the regression test for the
// ring geometry bug: the bucket width was fixed when a key was first seen, so
// after an operator widened the window the ring wrapped early and silently
// dropped events that were still inside the new window (over-admission).
func TestSlidingWindow_WindowChangeKeepsCounting(t *testing.T) {
	sw := NewSlidingWindow(SlidingWindowOptions{Shards: 1, Granularity: 60})
	t0 := time.Unix(1_700_000_000, 0)
	short := Policy{Limit: 5, Window: time.Minute}
	for i := 0; i < 5; i++ {
		if d, _ := sw.Check("k", short, t0); !d.Allowed {
			t.Fatalf("event %d denied", i)
		}
	}
	wide := Policy{Limit: 5, Window: 10 * time.Minute}
	// Exactly one old ring-length later: the old geometry mapped this instant
	// onto the t0 bucket and reset it.
	if d, _ := sw.Check("k", wide, t0.Add(time.Minute)); d.Allowed {
		t.Fatal("5 events are still inside the 10m window; the 6th must be denied")
	}
	// Once the carried events age out of the new window, traffic resumes.
	if d, _ := sw.Check("k", wide, t0.Add(time.Minute+10*time.Minute+time.Second)); !d.Allowed {
		t.Fatal("events older than the window must expire after a rebucket")
	}
}

func TestSlidingWindow_RebucketEmptyRing(t *testing.T) {
	st := newSWState(10, time.Second, time.Unix(0, 0), false)
	st.rebucket(time.Minute, time.Unix(5, 0))
	if st.bucketDur != time.Minute {
		t.Fatalf("bucketDur=%v want 1m", st.bucketDur)
	}
	for i, b := range st.buckets {
		if b.count != 0 || !b.start.IsZero() {
			t.Fatalf("bucket %d not empty after rebucketing an empty ring: %+v", i, b)
		}
	}
}
