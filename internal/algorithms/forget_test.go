package algorithms

import (
	"testing"
	"time"
)

func TestForget(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tb := NewTokenBucket(2)
	sw := NewSlidingWindow(SlidingWindowOptions{Shards: 2})
	al := NewAdaptiveLimiter(AdaptiveOptions{Shards: 2})
	p := Policy{Limit: 1, RefillPerSecond: 0.001, Window: time.Hour}

	type limiter interface {
		Check(string, Policy, time.Time) (Decision, error)
		Forget(string) bool
	}
	for name, l := range map[string]limiter{"tokenbucket": tb, "slidingwindow": sw, "adaptive": al} {
		if l.Forget("k") {
			t.Fatalf("%s: Forget on an unknown key reported true", name)
		}
		_, _ = l.Check("k", p, now)
		if d, _ := l.Check("k", p, now); d.Allowed {
			t.Fatalf("%s: limit of 1 not enforced", name)
		}
		if !l.Forget("k") {
			t.Fatalf("%s: Forget on a tracked key reported false", name)
		}
		if d, _ := l.Check("k", p, now); !d.Allowed {
			t.Fatalf("%s: key still limited after Forget", name)
		}
	}
}
