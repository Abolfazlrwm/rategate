// Package algorithms implements the rate-limiting strategies supported by
// RateGate.
//
// Every algorithm implements the [Algorithm] interface so that the store and
// server layers can compose them uniformly:
//
//   - [TokenBucket] — burst capacity plus a steady refill rate. The default
//     for most APIs (see ADR-0001).
//   - [SlidingWindow] — at most Limit events in any trailing window, counted
//     in a ring of sub-buckets, or estimated with an exponentially decaying
//     counter in approximate mode.
//   - [AdaptiveLimiter] — AIMD: the effective limit grows with rising demand
//     and retracts when it falls (see ADR-0004).
//
// All implementations are safe for concurrent use.
package algorithms

import (
	"math"
	"time"
)

// Decision is the result of a single rate-limit check.
//
// It deliberately uses value types so that stores can return it without
// heap allocation on the hot path.
type Decision struct {
	// Allowed is true when the request is admitted under the configured limit.
	Allowed bool

	// Remaining is the number of units left in the current window/bucket
	// after this check. Always >= 0.
	Remaining int64

	// Limit is the configured maximum for this key/policy. Useful for
	// surfacing X-RateLimit-* headers to clients.
	Limit int64

	// ResetAt is the time at which the limit fully resets (tokens fully
	// refilled / window fully rolled past). Clients may use this for
	// Retry-After.
	ResetAt time.Time

	// RetryAfter is the suggested wait duration before the next attempt
	// when Allowed is false. Zero when Allowed is true.
	RetryAfter time.Duration
}

// Algorithm is the strategy-agnostic contract for a rate limiter.
//
// Implementations are pure with respect to the policy: the policy (limit,
// refill, window) is supplied per-call via the [Policy] argument so that a
// single instance can serve many keys with different limits.
type Algorithm interface {
	// Check evaluates whether one unit may be consumed for the given key
	// under the given policy at time `now`. The store/algorithm is expected
	// to mutate its internal state atomically with respect to concurrent
	// callers for the same key.
	//
	// Implementations must never panic on a bad key; they should return a
	// zero-value Decision with Allowed=false and a wrapped error instead.
	Check(key string, policy Policy, now time.Time) (Decision, error)

	// Name returns a stable lowercase identifier for the algorithm, used in
	// metrics labels and config ("tokenbucket" / "slidingwindow").
	Name() string
}

// Policy describes the limit applied to a key.
//
// Fields are interpreted algorithm-specifically:
//
//   - TokenBucket: Limit is the bucket capacity (burst size); RefillPerSecond
//     is the token refill rate. Burst = Limit.
//   - SlidingWindow: Limit is the max events in any Window-sized sliding
//     window. RefillPerSecond is ignored.
//   - Adaptive: Limit is the steady-state floor (minimum effective limit);
//     Window is the AIMD sampling window. RefillPerSecond is ignored. The
//     effective limit varies in [Limit, Limit*MaxFactor]. See adaptive.go.
//
// All fields must be > 0 for a well-formed policy; Check will reject a
// zero-value Policy with ErrInvalidPolicy.
type Policy struct {
	// Limit is the maximum allowed units (burst capacity / window count).
	Limit int64

	// RefillPerSecond is the token refill rate (token bucket only).
	RefillPerSecond float64

	// Window is the sliding-window duration (sliding window only).
	Window time.Duration

	// Cost is the number of units this check consumes — the request's
	// weight (e.g. rows in a bulk insert, tokens in an LLM call). Zero means
	// 1, so existing callers are unaffected. It must not exceed Limit: such
	// a request could never be admitted. Cost travels with the policy so the
	// Algorithm and Store signatures stay stable; it is supplied per request,
	// never stored in a named policy.
	Cost int64
}

// Units returns the effective cost of a check: Cost, or 1 when unset.
func (p Policy) Units() int64 {
	if p.Cost > 0 {
		return p.Cost
	}
	return 1
}

// Validate returns ErrInvalidPolicy if the policy is not usable for the
// given algorithm. It is called by each Algorithm's Check.
func (p Policy) Validate(algo string) error {
	if p.Limit <= 0 {
		return ErrInvalidPolicy{Algo: algo, Reason: "limit must be > 0"}
	}
	if p.Cost < 0 {
		return ErrInvalidPolicy{Algo: algo, Reason: "cost must not be negative"}
	}
	if p.Cost > p.Limit {
		return ErrInvalidPolicy{Algo: algo, Reason: "cost exceeds the limit, so the request could never be admitted"}
	}
	switch algo {
	case "tokenbucket":
		// NaN compares false against everything, so `<= 0` alone would let a
		// NaN rate through (and +Inf would mean "unlimited"); both are
		// rejected explicitly.
		if p.RefillPerSecond <= 0 || math.IsNaN(p.RefillPerSecond) || math.IsInf(p.RefillPerSecond, 0) {
			return ErrInvalidPolicy{Algo: algo, Reason: "refill_per_second must be a finite number > 0"}
		}
	case "slidingwindow":
		if p.Window <= 0 {
			return ErrInvalidPolicy{Algo: algo, Reason: "window must be > 0"}
		}
	case "adaptive":
		if p.Window <= 0 {
			return ErrInvalidPolicy{Algo: algo, Reason: "window must be > 0"}
		}
	}
	return nil
}

// ErrInvalidPolicy is returned when a [Policy] is malformed for the
// requested algorithm.
type ErrInvalidPolicy struct {
	Algo   string
	Reason string
}

// Error implements error.
func (e ErrInvalidPolicy) Error() string {
	return "rategate: invalid policy for " + e.Algo + ": " + e.Reason
}

// AlgorithmName constants centralize the strings used in config and metrics.
const (
	AlgorithmTokenBucket   = "tokenbucket"
	AlgorithmSlidingWindow = "slidingwindow"
	AlgorithmAdaptive      = "adaptive"
)

// IsKnown reports whether name is one of the algorithms RateGate implements.
// Whether a particular store backend supports it is a separate question
// (see store.AlgorithmSupporter).
func IsKnown(name string) bool {
	switch name {
	case AlgorithmTokenBucket, AlgorithmSlidingWindow, AlgorithmAdaptive:
		return true
	default:
		return false
	}
}
