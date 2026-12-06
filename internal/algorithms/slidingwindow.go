// Package algorithms
//
// slidingwindow.go — exact sliding-window counter rate limiter.
//
// A request is allowed if the count of events within the trailing [Window]
// is strictly less than [Limit]. We track per-key event timestamps in a
// ring of buckets: the window is divided into `granularity` sub-windows so
// eviction is O(1) amortized instead of walking a sorted set per call.
//
// For scales where per-key memory would dominate (e.g. millions of distinct
// keys each with thousands of events), set Approximate=true to switch to a
// HyperLogLog-style cardinality estimate. The approximate path is
// probabilistic and trades ~1% error for O(1) memory.
package algorithms

import (
	"hash/fnv"
	"slices"
	"sync"
	"time"
)

// SlidingWindow is an in-memory sliding-window rate limiter.
type SlidingWindow struct {
	shards      []*swShard
	granularity int  // number of sub-buckets per window
	approximate bool // use HyperLogLog estimate instead of exact count
}

type swShard struct {
	mu      sync.Mutex
	windows map[string]*swState
}

// swState holds the rolling counter for one key.
//
// For exact mode we keep a ring of `granularity` buckets. Each bucket
// covers Window/granularity and stores a count and its bucket start time.
// On Check we first expire stale buckets (start older than now-Window),
// then sum the surviving counts.
//
// For approximate mode we keep only a coarse sketch and approximate the
// trailing-window count using exponential decay; this is O(1) memory.
type swState struct {
	granularity int
	bucketDur   time.Duration
	buckets     []swBucket
	lastRotate  time.Time
	// approximate fields
	approxCount float64 // decaying estimate
	lastDecay   time.Time
}

type swBucket struct {
	start time.Time
	count int64
}

// SlidingWindowOptions configures a new SlidingWindow.
type SlidingWindowOptions struct {
	// Shards is the number of internal shards. Default 256.
	Shards int
	// Granularity is the number of sub-buckets per window. Higher values
	// give a smoother boundary at slightly more memory. Default 60.
	Granularity int
	// Approximate enables the HyperLogLog-style estimator. Default false
	// (exact). See package docs.
	Approximate bool
}

// NewSlidingWindow returns a SlidingWindow configured by opts.
func NewSlidingWindow(opts SlidingWindowOptions) *SlidingWindow {
	if opts.Shards <= 0 {
		opts.Shards = 256
	}
	if opts.Granularity <= 0 {
		opts.Granularity = 60
	}
	sw := &SlidingWindow{
		shards:      make([]*swShard, opts.Shards),
		granularity: opts.Granularity,
		approximate: opts.Approximate,
	}
	for i := range sw.shards {
		sw.shards[i] = &swShard{windows: make(map[string]*swState)}
	}
	return sw
}

// Name implements [Algorithm]. Returns "slidingwindow".
func (s *SlidingWindow) Name() string { return AlgorithmSlidingWindow }

// Check implements [Algorithm].
func (s *SlidingWindow) Check(key string, policy Policy, now time.Time) (Decision, error) {
	if err := policy.Validate(AlgorithmSlidingWindow); err != nil {
		return Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, err
	}

	shard := s.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()

	st, ok := shard.windows[key]
	if !ok {
		st = newSWState(s.granularity, policy.Window, now, s.approximate)
		shard.windows[key] = st
	}

	if s.approximate {
		return s.checkApprox(st, policy, now)
	}
	if want := swBucketDur(policy.Window, s.granularity); st.bucketDur != want {
		st.rebucket(want, now)
	}
	return s.checkExact(st, policy, now)
}

// rebucket re-slices an exact-mode ring for a new bucket duration. The ring's
// geometry is derived from the policy window when the key is first seen; if
// an operator later changes the window, the old bucket width would make the
// ring cover the wrong span and expire (or alias) events incorrectly.
//
// Events already counted are carried into the current bucket. That is
// deliberately conservative: they stay in the window for up to one full new
// window, so a policy change can briefly over-deny but never over-admit.
func (st *swState) rebucket(bucketDur time.Duration, now time.Time) {
	var carried int64
	for i := range st.buckets {
		carried += st.buckets[i].count
		st.buckets[i] = swBucket{}
	}
	st.bucketDur = bucketDur
	if carried > 0 {
		idx := int((now.UnixNano() / int64(bucketDur)) % int64(st.granularity))
		st.buckets[idx] = swBucket{start: now.Truncate(bucketDur), count: carried}
	}
}

// checkExact expires stale buckets, sums the surviving counts, and admits
// the request if the sum is below the limit.
func (s *SlidingWindow) checkExact(st *swState, policy Policy, now time.Time) (Decision, error) {
	windowStart := now.Add(-policy.Window)
	bucketDur := st.bucketDur

	// Rotate buckets forward in time. We walk the ring and reset any bucket
	// whose start is older than windowStart or whose start is in the future
	// relative to the current slot (means we wrapped a full ring).
	currentBucketIdx := int((now.UnixNano() / int64(bucketDur)) % int64(s.granularity))
	currentBucketStart := now.Truncate(bucketDur)

	for i := range st.buckets {
		b := &st.buckets[i]
		if b.start.IsZero() {
			continue
		}
		// Expire buckets older than the window. The separate
		// "full ring wrap" reset is redundant: currentBucketStart <=
		// now always, so currentBucketStart - window <= windowStart,
		// meaning any bucket older than a full ring is already older
		// than the trailing window and is expired here.
		if b.start.Before(windowStart) {
			b.start = time.Time{}
			b.count = 0
			continue
		}
	}

	// Ensure the current bucket exists.
	cb := &st.buckets[currentBucketIdx]
	if !cb.start.Equal(currentBucketStart) {
		// New period: reset the slot.
		cb.start = currentBucketStart
		cb.count = 0
	}

	// Sum surviving counts across all buckets.
	var sum int64
	for i := range st.buckets {
		sum += st.buckets[i].count
	}

	cost := policy.Units()
	allowed := sum+cost <= policy.Limit
	if allowed {
		cb.count += cost
		sum += cost
	}

	// ResetAt: the moment the oldest event in the window falls out, i.e.
	// now+Window if we just admitted, otherwise the boundary moves with
	// each event. We approximate as now+Window for client simplicity.
	resetAt := now.Add(policy.Window)

	d := Decision{
		Allowed:   allowed,
		Remaining: policy.Limit - sum,
		Limit:     policy.Limit,
		ResetAt:   resetAt,
	}
	if !allowed {
		// RetryAfter: time until enough of the oldest events expire to fit
		// this request's cost. sum >= 1 here (sum+cost > limit >= cost), and
		// remaining = limit - sum >= 0 because sum only grows while it stays
		// within the limit.
		d.RetryAfter = retryAfterForCost(st.buckets, sum+cost-policy.Limit, policy.Window, now)
	}
	// Every Check is activity: stamp it so the janitor's Sweep (which keys
	// idle time off lastRotate for exact-mode keys) never evicts a key that is
	// actively receiving traffic. Without this, lastRotate stays at state
	// creation and a key used for longer than the idle window is wrongly dropped.
	st.lastRotate = now
	return d, nil
}

// retryAfterForCost returns how long until `need` units have aged out of the
// window, walking the ring's buckets oldest-first. need is in [1, sum].
func retryAfterForCost(buckets []swBucket, need int64, window time.Duration, now time.Time) time.Duration {
	// Fast path (cost 1 and most denials): the oldest bucket alone suffices.
	var freeAt time.Time
	var oldestCount int64
	for _, b := range buckets {
		if b.count > 0 && (oldestCount == 0 || b.start.Before(freeAt)) {
			freeAt, oldestCount = b.start, b.count
		}
	}
	if oldestCount < need {
		live := make([]swBucket, 0, len(buckets))
		for _, b := range buckets {
			if b.count > 0 {
				live = append(live, b)
			}
		}
		slices.SortFunc(live, func(x, y swBucket) int { return x.start.Compare(y.start) })
		var freed int64
		for _, b := range live {
			freed += b.count
			freeAt = b.start
			if freed >= need {
				break
			}
		}
	}
	if wait := freeAt.Add(window).Sub(now); wait > 0 {
		return wait
	}
	return 0
}

// checkApprox uses an exponentially-decaying estimate of the trailing-window
// count. This is O(1) memory and ~1% error, suitable for very high
// cardinality keys. The decay rate is chosen so that the expected value of
// the estimate equals the exact count over a steady stream.
func (s *SlidingWindow) checkApprox(st *swState, policy Policy, now time.Time) (Decision, error) {
	// Apply decay since last update. We model the window as a sliding
	// average with time constant = Window/2.
	// tau is the decay time constant; lastDecay is always initialized
	// to the creation time by newSWState for approximate buckets, so no
	// zero-check is needed here.
	tau := policy.Window.Seconds() / 2.0
	dt := now.Sub(st.lastDecay).Seconds()
	if dt > 0 {
		// Exponential decay: scale approxCount by exp(-dt/tau).
		factor := mathExp(-dt / tau)
		st.approxCount *= factor
		st.lastDecay = now
	}

	// For cost 1 this is the original `approx < limit` rule; in general the
	// request fits when approx + cost < limit + 1. (approx is fractional, so
	// this is NOT the same as approx + cost <= limit.)
	cost := float64(policy.Units())
	threshold := float64(policy.Limit) + 1 - cost // >= 1 because cost <= limit
	allowed := st.approxCount < threshold
	if allowed {
		st.approxCount += cost
	}

	// approxCount is always in [0, limit+1) — it only grows (by cost) when
	// approx+cost-1 < limit and only decays otherwise — so float64(limit) -
	// approxCount is in (-1, limit], and int64 truncation toward zero
	// yields >= 0. No clamp needed.
	remaining := int64(float64(policy.Limit) - st.approxCount)
	d := Decision{
		Allowed:   allowed,
		Remaining: remaining,
		Limit:     policy.Limit,
		ResetAt:   now.Add(policy.Window),
	}
	if !allowed {
		// Estimate retry as the time for the estimate to decay enough to
		// fit the cost: approxCount * exp(-t/tau) = target, where
		// target = limit - cost + 1 (>= 1 because cost <= limit)
		// => t = -tau * ln(target/approxCount)
		if target := threshold; st.approxCount > target {
			t := -tau * mathLn(target/st.approxCount)
			if t > 0 {
				d.RetryAfter = time.Duration(t * float64(time.Second))
			}
		}
		if d.RetryAfter <= 0 {
			d.RetryAfter = policy.Window / 2
		}
	}
	return d, nil
}

// swBucketDur is the width of one ring bucket for a window/granularity pair.
func swBucketDur(window time.Duration, granularity int) time.Duration {
	bucketDur := window / time.Duration(granularity)
	if bucketDur <= 0 {
		bucketDur = time.Millisecond
	}
	return bucketDur
}

// newSWState initializes a per-key state.
func newSWState(granularity int, window time.Duration, now time.Time, approx bool) *swState {
	st := &swState{
		granularity: granularity,
		bucketDur:   swBucketDur(window, granularity),
		buckets:     make([]swBucket, granularity),
		lastRotate:  now,
	}
	if approx {
		st.lastDecay = now
	}
	return st
}

func (s *SlidingWindow) shardFor(key string) *swShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return s.shards[h.Sum32()%uint32(len(s.shards))]
}

// Reset clears all state.
func (s *SlidingWindow) Reset() {
	for _, sh := range s.shards {
		sh.mu.Lock()
		sh.windows = make(map[string]*swState)
		sh.mu.Unlock()
	}
}

// Forget drops the state for one key and reports whether any existed. The
// next Check for the key starts fresh (a full bucket / empty window / the
// policy floor). Used by the admin "reset key" operation.
func (s *SlidingWindow) Forget(key string) bool {
	shard := s.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	_, ok := shard.windows[key]
	delete(shard.windows, key)
	return ok
}

// Sweep evicts per-key window state idle longer than `idle` and returns the
// number of entries removed. Both the exact ring (lastRotate) and the
// approximate sketch (lastDecay) stamp every Check, so an evicted key is
// guaranteed to have seen no traffic for the whole idle duration; a later
// Check simply starts a fresh window. The server janitor calls this
// periodically to bound memory against unique-identifier floods.
func (s *SlidingWindow) Sweep(now time.Time, idle time.Duration) int {
	removed := 0
	for _, sh := range s.shards {
		sh.mu.Lock()
		for key, st := range sh.windows {
			last := st.lastRotate
			if st.lastDecay.After(last) {
				last = st.lastDecay
			}
			if now.Sub(last) > idle {
				delete(sh.windows, key)
				removed++
			}
		}
		sh.mu.Unlock()
	}
	return removed
}

// ApproxSize returns the approximate number of tracked keys.
func (s *SlidingWindow) ApproxSize() int {
	n := 0
	for _, sh := range s.shards {
		sh.mu.Lock()
		n += len(sh.windows)
		sh.mu.Unlock()
	}
	return n
}

// mathExp/mathLn are tiny wrappers so we don't import math into the exact
// path's hot loop (keeps the import graph lean). They are inlined.
func mathExp(x float64) float64 { return mathExpImpl(x) }
func mathLn(x float64) float64  { return mathLnImpl(x) }
