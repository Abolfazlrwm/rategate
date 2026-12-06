// Package store
//
// memory_store.go — single-node in-memory Store.
//
// It wraps an [algorithms.TokenBucket] and [algorithms.SlidingWindow] and
// dispatches Check by algorithm name. Because both wrapped algorithms are
// already safe for concurrent use (sharded mutexes), MemoryStore adds no
// additional locking — it is effectively a zero-overhead dispatcher.
package store

import (
	"context"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// MemoryStore is the in-process, single-node Store implementation.
//
// It is the default store when no Redis is configured. All state lives in
// the process and is lost on restart — suitable for sidecar deployments
// where a single instance fronts each service, or for testing.
type MemoryStore struct {
	tokenBucket   *algorithms.TokenBucket
	slidingWindow *algorithms.SlidingWindow
	adaptive      *algorithms.AdaptiveLimiter
}

// MemoryOptions configures the internal algorithm shards/granularity.
type MemoryOptions struct {
	TBShards      int
	SWShards      int
	SWGranularity int
	SWApproximate bool

	// AdaptiveShards is the shard count for the in-memory adaptive limiter.
	// Zero falls back to 256.
	AdaptiveShards int

	// AdaptiveMaxFactor bounds the adaptive limiter's effective limit above
	// the configured floor: cap = floor * AdaptiveMaxFactor. Zero falls back
	// to 4. See algorithms.AdaptiveOptions.
	AdaptiveMaxFactor float64
}

// NewMemoryStore returns a MemoryStore with the given options.
//
// Zero-value options fall back to the algorithms' own defaults (256 shards,
// granularity 60, exact counting, adaptive max factor 4).
func NewMemoryStore(opts MemoryOptions) *MemoryStore {
	return &MemoryStore{
		tokenBucket:   algorithms.NewTokenBucket(opts.TBShards),
		slidingWindow: algorithms.NewSlidingWindow(algorithms.SlidingWindowOptions{Shards: opts.SWShards, Granularity: opts.SWGranularity, Approximate: opts.SWApproximate}),
		adaptive: algorithms.NewAdaptiveLimiter(algorithms.AdaptiveOptions{
			Shards:    opts.AdaptiveShards,
			MaxFactor: opts.AdaptiveMaxFactor,
		}),
	}
}

// Supports implements [AlgorithmSupporter]: the memory store implements every
// algorithm.
func (m *MemoryStore) Supports(algo string) bool { return backendSupports("memory", algo) }

// Name implements [Store]. Returns "memory".
func (m *MemoryStore) Name() string { return "memory" }

// Check implements [Store]. ctx is accepted for interface symmetry but is
// not consulted (the in-memory algorithms are non-blocking).
func (m *MemoryStore) Check(_ context.Context, algo, key string, policy algorithms.Policy, now time.Time) (algorithms.Decision, error) {
	switch algo {
	case algorithms.AlgorithmTokenBucket:
		return m.tokenBucket.Check(key, policy, now)
	case algorithms.AlgorithmSlidingWindow:
		return m.slidingWindow.Check(key, policy, now)
	case algorithms.AlgorithmAdaptive:
		return m.adaptive.Check(key, policy, now)
	default:
		return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, ErrUnknownAlgorithm{Algo: algo}
	}
}

// ResetKey implements [KeyResetter].
func (m *MemoryStore) ResetKey(_ context.Context, algo, key string) (bool, error) {
	switch algo {
	case algorithms.AlgorithmTokenBucket:
		return m.tokenBucket.Forget(key), nil
	case algorithms.AlgorithmSlidingWindow:
		return m.slidingWindow.Forget(key), nil
	case algorithms.AlgorithmAdaptive:
		return m.adaptive.Forget(key), nil
	default:
		return false, ErrUnknownAlgorithm{Algo: algo}
	}
}

// Sweep evicts state for keys that have seen no traffic for `idle`, bounding
// memory growth against floods of unique identifiers (the in-memory backend
// has no TTL mechanism, so a janitor is the only bound). Returns the number
// of removed entries across all algorithms.
func (m *MemoryStore) Sweep(now time.Time, idle time.Duration) int {
	return m.tokenBucket.Sweep(now, idle) +
		m.slidingWindow.Sweep(now, idle) +
		m.adaptive.Sweep(now, idle)
}

// Close implements [Store]; no-op for the memory store.
func (m *MemoryStore) Close() error { return nil }

// Reset clears all in-memory state. Used by tests and the admin API.
func (m *MemoryStore) Reset() {
	m.tokenBucket.Reset()
	m.slidingWindow.Reset()
	m.adaptive.Reset()
}
