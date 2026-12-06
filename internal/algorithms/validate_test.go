package algorithms

import (
	"math"
	"testing"
	"time"
)

func TestIsKnown(t *testing.T) {
	for _, a := range []string{AlgorithmTokenBucket, AlgorithmSlidingWindow, AlgorithmAdaptive} {
		if !IsKnown(a) {
			t.Fatalf("IsKnown(%q)=false want true", a)
		}
	}
	for _, a := range []string{"", "leakybucket", "TokenBucket"} {
		if IsKnown(a) {
			t.Fatalf("IsKnown(%q)=true want false", a)
		}
	}
}

// TestPolicyValidate_NonFiniteRefill is a regression test: NaN compares false
// against everything, so a `<= 0` check alone accepted a NaN refill rate,
// which poisoned bucket state (tokens became NaN) in memory and crashed the
// Lua script in Redis.
func TestPolicyValidate_NonFiniteRefill(t *testing.T) {
	for _, r := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := (Policy{Limit: 1, RefillPerSecond: r}).Validate(AlgorithmTokenBucket); err == nil {
			t.Fatalf("refill=%v: want ErrInvalidPolicy", r)
		}
	}
	if err := (Policy{Limit: 1, RefillPerSecond: 0.5, Window: time.Second}).Validate(AlgorithmTokenBucket); err != nil {
		t.Fatalf("finite refill rejected: %v", err)
	}
}
