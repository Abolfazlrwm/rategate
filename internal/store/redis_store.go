// Package store
//
// redis_store.go — distributed Store backed by Redis.
//
// Atomicity across many server instances is achieved by running the entire
// "read state -> mutate -> write state" sequence inside a single Lua script
// via EVAL. Redis executes Lua atomically (single-threaded), so two
// concurrent EVALs for the same key are serialized — no token-bucket race,
// no sliding-window lost-update. See ADR-0002.
//
// State layout (per key, namespaced under "{prefix}:{algo}:{key}"):
//   - tokenbucket: a HASH with `tokens` (float-string) and `last` (unix-ms).
//   - slidingwindow: a SORTED SET with one member per consumed unit, scored
//     by timestamp.
//
// Every key carries a TTL, so idle keys expire without a janitor. The
// approximate sliding window and the adaptive limiter are memory-only.
package store

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// tokenBucketScript implements an atomic token-bucket check in Lua.
//
// KEYS[1] = the bucket hash key
// ARGV    = [capacity, refill_per_second (as string), now_ms, cost]
//
// Returns: {allowed (0/1), tokens (number-string, fractional), retry_after_ms}
//
// The fractional token count (rather than a floored "remaining") lets the Go
// side compute an exact ResetAt, the same way the in-memory bucket does.
// Numbers are returned as strings and parsed with strconv.ParseFloat because
// Lua's tostring switches to exponent notation for large values ("1e+15").
//
// The script is atomic because Redis executes EVAL single-threaded.
var tokenBucketScript = redis.NewScript(`
-- Note: redis.loglevel and redis.log are available for debugging.
local key       = KEYS[1]
local capacity  = tonumber(ARGV[1])
local refill    = tonumber(ARGV[2])
local now_ms    = tonumber(ARGV[3])
local cost      = tonumber(ARGV[4])

local state = redis.call('HMGET', key, 'tokens', 'last')
local tokens = tonumber(state[1])
local last   = tonumber(state[2])

if tokens == nil then
  tokens = capacity
  last   = now_ms
end

-- Refill: elapsed in seconds.
local elapsed_ms = now_ms - last
if elapsed_ms > 0 then
  local elapsed_sec = elapsed_ms / 1000.0
  tokens = tokens + elapsed_sec * refill
  last = now_ms
end
-- Cap at capacity unconditionally: this also clamps a bucket whose policy
-- limit was lowered since the state was written (even with no time elapsed).
if tokens > capacity then tokens = capacity end

local allowed = 0
local retry_after_ms = 0
if tokens >= cost then
  tokens = tokens - cost
  allowed = 1
else
  -- time until 'cost' tokens are available, in ms
  local need = cost - tokens
  retry_after_ms = math.ceil((need / refill) * 1000.0)
end

-- Persist. We set a TTL of (capacity/refill + 60) seconds so idle keys
-- expire; a bucket that has been empty for longer than its full refill
-- window is effectively reset anyway.
redis.call('HMSET', key, 'tokens', tostring(tokens), 'last', tostring(last))
local ttl_sec = math.ceil(capacity / refill) + 60
redis.call('EXPIRE', key, ttl_sec)

return {allowed, tostring(tokens), tostring(retry_after_ms)}
`)

// slidingWindowScript implements an atomic exact sliding-window check in Lua.
//
// KEYS[1] = the sorted-set key
// ARGV    = [limit, window_ms, now_ms, member_id (unique per request), cost]
//
// A request of cost N adds N members (member_id:1..N), so the window holds one
// member per consumed unit and ZCARD stays the unit count.
//
// Returns: {allowed (0/1), remaining (int), retry_after_ms (int)}
var slidingWindowScript = redis.NewScript(`
local key       = KEYS[1]
local limit     = tonumber(ARGV[1])
local window_ms = tonumber(ARGV[2])
local now_ms    = tonumber(ARGV[3])
local member    = ARGV[4]
local cost      = tonumber(ARGV[5])

-- Drop expired members.
local cutoff = now_ms - window_ms
redis.call('ZREMRANGEBYSCORE', key, '-inf', '(' .. cutoff)

local count = redis.call('ZCARD', key)
local allowed = 0
local retry_after_ms = 0

if count + cost <= limit then
  -- Add one member per unit, batched to stay well under Lua's unpack limit.
  local args = {}
  for i = 1, cost do
    args[#args + 1] = now_ms
    args[#args + 1] = member .. ':' .. i
    if #args >= 1000 then
      redis.call('ZADD', key, unpack(args))
      args = {}
    end
  end
  if #args > 0 then redis.call('ZADD', key, unpack(args)) end
  count = count + cost
  allowed = 1
else
  -- 'need' of the oldest units must age out before this request fits
  -- (1 <= need <= count because cost <= limit). The need-th oldest member's
  -- score is when that happens.
  local need = count + cost - limit
  local nth = redis.call('ZRANGE', key, need - 1, need - 1, 'WITHSCORES')
  if nth[2] ~= nil then
    local expire_ms = tonumber(nth[2]) + window_ms
    retry_after_ms = expire_ms - now_ms
    if retry_after_ms < 0 then retry_after_ms = 0 end
  end
end

-- TTL so idle keys are reaped.
redis.call('PEXPIRE', key, window_ms + 1000)

return {allowed, tostring(limit - count), tostring(retry_after_ms)}
`)

// RedisStore is the distributed, Redis-backed Store implementation.
type RedisStore struct {
	rdb       redis.Cmdable
	tb        *redis.Script
	sw        *redis.Script
	keyPrefix string
	seq       uint64 // atomic, monotonically increasing per-request counter
	closeOnce sync.Once
	closeErr  error
}

// RedisOptions configures the RedisStore.
type RedisOptions struct {
	// Addr is the Redis host:port. Required.
	Addr string
	// Password for AUTH. Optional.
	Password string
	// DB index. Default 0.
	DB int
	// PoolSize is the connection pool size per CPU. Default 10 * runtime.GOMAXPROCS.
	PoolSize int
	// KeyPrefix namespaces all keys. Default "rategate".
	KeyPrefix string
}

// NewRedisStore returns a RedisStore backed by a new redis.Client.
func NewRedisStore(opts RedisOptions) *RedisStore {
	rdb := redis.NewClient(&redis.Options{
		Addr:     opts.Addr,
		Password: opts.Password,
		DB:       opts.DB,
		PoolSize: opts.PoolSize,
	})
	return &RedisStore{
		rdb:       rdb,
		tb:        tokenBucketScript,
		sw:        slidingWindowScript,
		keyPrefix: opts.KeyPrefix,
	}
}

// NewRedisStoreWithClient returns a RedisStore backed by the supplied
// redis.Cmdable (useful for testing with miniredis or for Redis Cluster).
func NewRedisStoreWithClient(rdb redis.Cmdable, keyPrefix string) *RedisStore {
	if keyPrefix == "" {
		keyPrefix = "rategate"
	}
	return &RedisStore{rdb: rdb, tb: tokenBucketScript, sw: slidingWindowScript, keyPrefix: keyPrefix}
}

// Supports implements [AlgorithmSupporter]. The Redis scripts implement token
// bucket and sliding window; the adaptive limiter is memory-only (ADR-0004).
// ClusterStore inherits this via embedding.
func (r *RedisStore) Supports(algo string) bool { return backendSupports("redis", algo) }

// Name implements [Store]. Returns "redis".
func (r *RedisStore) Name() string { return "redis" }

// Check implements [Store].
//
// now is used as the authoritative clock for refill/window computations so
// that the server can keep a single monotonic clock source; this is
// important because different server instances may have slightly skewed
// clocks, and the server normalizes via NTP. Redis only stores relative
// state, so clock skew affects only the boundary, not correctness.
func (r *RedisStore) Check(ctx context.Context, algo, key string, policy algorithms.Policy, now time.Time) (algorithms.Decision, error) {
	if err := policy.Validate(algo); err != nil {
		return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, err
	}

	nowMs := now.UnixMilli()

	switch algo {
	case algorithms.AlgorithmTokenBucket:
		redisKey := r.prefixed("tokenbucket", key)
		res, err := r.tb.Run(ctx, r.rdb, []string{redisKey},
			policy.Limit,
			fmt.Sprintf("%g", policy.RefillPerSecond),
			nowMs,
			policy.Units(),
		).Result()
		if err != nil {
			return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, fmt.Errorf("redis tokenbucket eval: %w", err)
		}
		return parseTokenBucketResult(res, policy, now)

	case algorithms.AlgorithmSlidingWindow:
		redisKey := r.prefixed("slidingwindow", key)
		// The ZSET member must be unique per request; otherwise two checks
		// at the same instant would collapse into one ZADD update and the
		// count would undercount. We combine the nanosecond timestamp with
		// a per-process atomic counter so even identical `now` values
		// produce distinct members.
		seq := atomic.AddUint64(&r.seq, 1)
		member := fmt.Sprintf("%d:%d:%d", nowMs, now.Nanosecond(), seq)
		res, err := r.sw.Run(ctx, r.rdb, []string{redisKey},
			policy.Limit,
			policy.Window.Milliseconds(),
			nowMs,
			member,
			policy.Units(),
		).Result()
		if err != nil {
			return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, fmt.Errorf("redis slidingwindow eval: %w", err)
		}
		return parseSlidingWindowResult(res, policy, now)

	default:
		return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, ErrUnknownAlgorithm{Algo: algo}
	}
}

// luaNumber parses one element of a Lua reply. Redis converts Lua integers
// to int64 and strings stay strings; we return numbers as strings from the
// scripts so fractional and large values survive intact.
func luaNumber(v any) (float64, error) {
	switch x := v.(type) {
	case int64:
		return float64(x), nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return 0, fmt.Errorf("bad numeric reply %q: %w", x, err)
		}
		return f, nil
	default:
		return 0, fmt.Errorf("unexpected reply element type %T", v)
	}
}

// parseLuaReply decodes the {allowed, value, retry_after_ms} triple both
// scripts return.
func parseLuaReply(res any, script string) (allowed bool, value float64, retry time.Duration, err error) {
	arr, ok := res.([]any)
	if !ok || len(arr) < 3 {
		return false, 0, 0, fmt.Errorf("redis %s: malformed result", script)
	}
	nums := [3]float64{}
	for i := range nums {
		if nums[i], err = luaNumber(arr[i]); err != nil {
			return false, 0, 0, fmt.Errorf("redis %s: %w", script, err)
		}
	}
	return nums[0] == 1, nums[1], time.Duration(nums[2] * float64(time.Millisecond)), nil
}

// parseTokenBucketResult converts the Lua return array into a Decision.
func parseTokenBucketResult(res any, policy algorithms.Policy, now time.Time) (algorithms.Decision, error) {
	allowed, tokens, retry, err := parseLuaReply(res, "tokenbucket")
	if err != nil {
		return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, err
	}
	tokens = math.Max(0, math.Min(tokens, float64(policy.Limit)))
	// ResetAt: when the bucket is full again from its current level, exactly
	// as the in-memory TokenBucket computes it.
	secondsToFull := (float64(policy.Limit) - tokens) / policy.RefillPerSecond
	d := algorithms.Decision{
		Allowed:   allowed,
		Remaining: int64(math.Floor(tokens)),
		Limit:     policy.Limit,
		ResetAt:   now.Add(time.Duration(secondsToFull * float64(time.Second))),
	}
	if !allowed && retry > 0 {
		d.RetryAfter = retry
	}
	return d, nil
}

// parseSlidingWindowResult converts the Lua return array into a Decision.
func parseSlidingWindowResult(res any, policy algorithms.Policy, now time.Time) (algorithms.Decision, error) {
	allowed, remaining, retry, err := parseLuaReply(res, "slidingwindow")
	if err != nil {
		return algorithms.Decision{Allowed: false, Limit: policy.Limit, ResetAt: now}, err
	}
	d := algorithms.Decision{
		Allowed: allowed,
		// remaining can be negative when the limit was lowered below the
		// number of events already in the window.
		Remaining: int64(math.Max(0, remaining)),
		Limit:     policy.Limit,
		ResetAt:   now.Add(policy.Window),
	}
	if !allowed && retry > 0 {
		d.RetryAfter = retry
	}
	return d, nil
}

// ResetKey implements [KeyResetter] with a single-key DEL, so it is
// cluster-safe (ClusterStore inherits it).
func (r *RedisStore) ResetKey(ctx context.Context, algo, key string) (bool, error) {
	if !r.Supports(algo) {
		return false, ErrUnknownAlgorithm{Algo: algo}
	}
	n, err := r.rdb.Del(ctx, r.prefixed(algo, key)).Result()
	if err != nil {
		return false, fmt.Errorf("redis reset %s: %w", algo, err)
	}
	return n > 0, nil
}

// SharedClient returns the underlying client when it supports Pub/Sub
// (*redis.Client and *redis.ClusterClient do), so that other shared state —
// the policy store — can live next to the limiter state. ClusterStore
// inherits it.
func (r *RedisStore) SharedClient() (redis.UniversalClient, bool) {
	c, ok := r.rdb.(redis.UniversalClient)
	return c, ok
}

// KeyPrefix returns the namespace prepended to every key.
func (r *RedisStore) KeyPrefix() string {
	if r.keyPrefix == "" {
		return "rategate"
	}
	return r.keyPrefix
}

// prefixed builds the full Redis key for an algorithm+key pair.
func (r *RedisStore) prefixed(algo, key string) string {
	return r.KeyPrefix() + ":" + algo + ":" + key
}

// Close implements [Store], closing the underlying Redis client. It is
// idempotent: subsequent calls are no-ops and return the error (if any)
// from the first close.
func (r *RedisStore) Close() error {
	r.closeOnce.Do(func() {
		if c, ok := r.rdb.(*redis.Client); ok {
			r.closeErr = c.Close()
		}
	})
	return r.closeErr
}

// Ping probes the Redis backend with a PING command. Implements the
// server.Pinger interface so Health() can liveness-check the store.
//
// go-redis's Ping always returns a non-nil *StatusCmd (the error, if any,
// is carried inside it), so no nil-check is needed.
func (r *RedisStore) Ping(ctx context.Context) error {
	return r.rdb.Ping(ctx).Err()
}
