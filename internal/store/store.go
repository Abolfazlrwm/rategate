// Package store defines the persistence contract for rate-limit state and
// provides two implementations:
//
//   - [MemoryStore] — single-node, sharded-mutex, in-process. Used by the
//     in-memory [algorithms.TokenBucket] / [algorithms.SlidingWindow] directly,
//     but also exposed here so the server can treat it uniformly.
//   - [RedisStore] — distributed, backed by atomic Lua scripts so that
//     concurrent Check calls across many server instances are race-free.
//     See ADR-0002 for the rationale behind the Lua-script approach.
//
// A Store is responsible for the *durability and atomicity* of a Check under
// the requested algorithm. The server picks the store based on config; the
// algorithm is picked per-policy.
package store

import (
	"context"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// Store is the strategy-agnostic persistence contract.
//
// Every implementation must be safe for concurrent use and must guarantee
// atomicity of a single Check: no partial state should be observable to a
// concurrent caller for the same key.
type Store interface {
	// Check runs the named algorithm for the given key and policy at time
	// `now`, mutating stored state atomically, and returns the Decision.
	//
	// Implementations should respect ctx for cancellation/timeout where the
	// backing store supports it (Redis: EVAL with ctx). In-memory stores
	// ignore ctx after the algorithm name lookup.
	Check(ctx context.Context, algo string, key string, policy algorithms.Policy, now time.Time) (algorithms.Decision, error)

	// Name returns a stable lowercase identifier ("memory" / "redis") used
	// in metrics labels and logs.
	Name() string

	// Close releases any resources held by the store. It is idempotent.
	Close() error
}

// AlgorithmSupporter is implemented by stores that can report which
// algorithms they implement. The server uses it to reject an unsupported
// algorithm as a client error (400 / InvalidArgument) before touching the
// backend, and config validation uses it to refuse policies a backend could
// never evaluate (e.g. "adaptive" on Redis).
type AlgorithmSupporter interface {
	Supports(algo string) bool
}

// KeyResetter is implemented by stores that can discard the state of a single
// key for one algorithm, so an operator can clear a limit (for example to
// unblock a customer after a mistaken burst) without touching other keys.
type KeyResetter interface {
	// ResetKey deletes the state of key under algo and reports whether any
	// state existed.
	ResetKey(ctx context.Context, algo, key string) (bool, error)
}

// SupportedAlgorithms returns the algorithms the named backend implements, or
// nil for an unknown backend. It lets config validation run before any store
// is constructed.
func SupportedAlgorithms(backend string) []string {
	switch backend {
	case "memory":
		return []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow, algorithms.AlgorithmAdaptive}
	case "redis", "redis-cluster":
		return []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow}
	default:
		return nil
	}
}

// backendSupports reports whether algo is in SupportedAlgorithms(backend).
func backendSupports(backend, algo string) bool {
	for _, a := range SupportedAlgorithms(backend) {
		if a == algo {
			return true
		}
	}
	return false
}

// ErrUnknownAlgorithm is returned when a Store.Check is called with an
// algorithm name the store does not recognize.
type ErrUnknownAlgorithm struct {
	Algo string
}

// Error implements error.
func (e ErrUnknownAlgorithm) Error() string {
	return "rategate: unknown algorithm: " + e.Algo
}
