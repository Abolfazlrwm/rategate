// Package algorithms
//
// tokenbucket.go — classic token-bucket rate limiter for in-memory use.
//
// The implementation is safe for concurrent use and uses a per-key mutex
// sharded by FNV-1a hash of the key to avoid a single global lock. Token
// refill is computed lazily on each Check (no background goroutine), which
// keeps the hot path allocation-free and deterministic with respect to a
// caller-supplied clock.
package algorithms

import (
	"hash/fnv"
	"sync"
	"time"
)

// TokenBucket is an in-memory token-bucket rate limiter.
//
// One TokenBucket instance can serve an arbitrary number of keys; each key
// gets its own bucket state, sharded across `shards` mutexes to reduce
// contention. For distributed deployments use the Redis-backed store which
// runs an equivalent algorithm inside a Lua script (see ADR-0002).
type TokenBucket struct {
	shards []*tbShard
}

type tbShard struct {
	mu      sync.Mutex
	buckets map[string]*tbState
}

type tbState struct {
	tokens   float64 // current token count, fractional because of refill
	lastFill time.Time
}

// NewTokenBucket returns a TokenBucket with `shards` internal shards.
//
// A good default is 256 shards for up to ~1M active keys. More shards reduce
// contention at the cost of slightly more memory.
func NewTokenBucket(shards int) *TokenBucket {
	if shards <= 0 {
		shards = 256
	}
	tb := &TokenBucket{shards: make([]*tbShard, shards)}
	for i := range tb.shards {
		tb.shards[i] = &tbShard{buckets: make(map[string]*tbState)}
	}
	return tb
}

// Name implements [Algorithm]. Returns "tokenbucket".
func (t *TokenBucket) Name() string { return AlgorithmTokenBucket }

// Check implements [Algorithm].
//
// The policy's Limit is the bucket capacity (burst size); RefillPerSecond
// is the steady-state refill rate. A Check consumes policy.Units() tokens
// (1 unless a cost is given) if that many are available, else none.
//
// The clock is `now`, supplied by the caller so tests can be deterministic.
// In production the server injects time.Now().
func (t *TokenBucket) Check(key string, policy Policy, now time.Time) (Decision, error) {
	if err := policy.Validate(AlgorithmTokenBucket); err != nil {
		return Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, err
	}

	shard := t.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()

	b, ok := shard.buckets[key]
	if !ok {
		// New bucket starts full so a fresh client can burst up to `Limit`.
		b = &tbState{tokens: float64(policy.Limit), lastFill: now}
		shard.buckets[key] = b
	}

	// Lazy refill: add tokens proportional to elapsed time since lastFill.
	// Use sub-second precision.
	elapsed := now.Sub(b.lastFill).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * policy.RefillPerSecond
		b.lastFill = now
	}
	// Cap at capacity unconditionally, not only after a refill: when an
	// operator lowers a policy's limit, a bucket checked again within the
	// same instant must not keep (and spend) tokens above the new capacity.
	// (A plain comparison rather than math.Min: this runs on every check and
	// NaN/signed-zero handling is unnecessary — inputs are validated finite.)
	if limit := float64(policy.Limit); b.tokens > limit {
		b.tokens = limit
	}

	cost := float64(policy.Units())
	allowed := b.tokens >= cost
	if allowed {
		b.tokens -= cost
	}
	// When denied, do not move lastFill forward; the partial refill above
	// already happened and the caller should wait until a full token is
	// available.

	remaining := int64(b.tokens)
	// ResetAt: when the bucket would be full again from the current state.
	// b.tokens is always <= policy.Limit (capped by math.Min on refill), so
	// tokensNeeded >= 0 and secondsToFull >= 0 — no clamp needed.
	tokensNeeded := float64(policy.Limit) - b.tokens
	secondsToFull := tokensNeeded / policy.RefillPerSecond
	resetAt := now.Add(time.Duration(secondsToFull * float64(time.Second)))

	d := Decision{
		Allowed:   allowed,
		Remaining: remaining,
		Limit:     policy.Limit,
		ResetAt:   resetAt,
	}
	if !allowed {
		// Time until `cost` tokens are available. When denied
		// b.tokens < cost, so (cost - b.tokens) > 0 and secs > 0.
		secs := (cost - b.tokens) / policy.RefillPerSecond
		d.RetryAfter = time.Duration(secs * float64(time.Second))
	}
	return d, nil
}

// shardFor returns the shard index for a key using FNV-1a. We use the
// 32-bit variant because shard counts are small.
func (t *TokenBucket) shardFor(key string) *tbShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return t.shards[h.Sum32()%uint32(len(t.shards))]
}

// Reset clears all bucket state. Useful in tests; not exposed in the public
// API of the server.
func (t *TokenBucket) Reset() {
	for _, s := range t.shards {
		s.mu.Lock()
		s.buckets = make(map[string]*tbState)
		s.mu.Unlock()
	}
}

// Forget drops the state for one key and reports whether any existed. The
// next Check for the key starts fresh (a full bucket / empty window / the
// policy floor). Used by the admin "reset key" operation.
func (t *TokenBucket) Forget(key string) bool {
	shard := t.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	_, ok := shard.buckets[key]
	delete(shard.buckets, key)
	return ok
}

// Sweep evicts bucket state for keys idle longer than `idle` (measured from
// the last refill/Check) and returns the number of entries removed.
//
// The memory backend has no per-key TTL, so without a janitor the bucket map
// grows once for every unique identifier ever seen — an unbounded-memory DoS
// vector. Sweep is called periodically by the server janitor; a Check for an
// evicted key simply starts a fresh full bucket.
func (t *TokenBucket) Sweep(now time.Time, idle time.Duration) int {
	removed := 0
	for _, s := range t.shards {
		s.mu.Lock()
		for key, st := range s.buckets {
			if now.Sub(st.lastFill) > idle {
				delete(s.buckets, key)
				removed++
			}
		}
		s.mu.Unlock()
	}
	return removed
}

// ApproxSize returns the approximate total number of tracked keys across
// all shards. It locks each shard briefly; do not call on the hot path.
func (t *TokenBucket) ApproxSize() int {
	n := 0
	for _, s := range t.shards {
		s.mu.Lock()
		n += len(s.buckets)
		s.mu.Unlock()
	}
	return n
}
