package store

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

// TestRedisStore_TokenBucketResetAtMatchesMemory is the regression test for
// the ResetAt computation: it used to be
// time.Duration(limit/refill) * time.Second, which truncated sub-second
// refill times to zero (capacity 1 at 4/s reported "reset now") and always
// assumed an empty bucket. Redis and memory must now agree.
func TestRedisStore_TokenBucketResetAtMatchesMemory(t *testing.T) {
	s, _ := newMiniRedis(t)
	m := NewMemoryStore(MemoryOptions{})
	now := time.UnixMilli(1_700_000_000_000)
	for _, p := range []algorithms.Policy{
		{Limit: 1, RefillPerSecond: 4},  // empty bucket refills in 250ms
		{Limit: 10, RefillPerSecond: 3}, // one token spent: full again in 333ms
	} {
		key := "reset-" + time.Duration(p.Limit).String()
		dr, err := s.Check(context.Background(), algorithms.AlgorithmTokenBucket, key, p, now)
		if err != nil {
			t.Fatal(err)
		}
		dm, _ := m.Check(context.Background(), algorithms.AlgorithmTokenBucket, key, p, now)
		gotR, gotM := dr.ResetAt.Sub(now), dm.ResetAt.Sub(now)
		if gotR <= 0 || (gotR-gotM).Abs() > time.Millisecond {
			t.Fatalf("policy %+v: redis reset in %v, memory reset in %v", p, gotR, gotM)
		}
		if dr.Remaining != dm.Remaining {
			t.Fatalf("policy %+v: remaining redis=%d memory=%d", p, dr.Remaining, dm.Remaining)
		}
	}
}

// TestStores_TokenBucketLimitDecreaseClampsImmediately: lowering a policy's
// limit must take effect even for a bucket checked again in the same instant
// (previously the cap only applied after a refill with elapsed time > 0).
func TestStores_TokenBucketLimitDecreaseClampsImmediately(t *testing.T) {
	s, _ := newMiniRedis(t)
	stores := map[string]Store{"redis": s, "memory": NewMemoryStore(MemoryOptions{})}
	now := time.UnixMilli(1_700_000_000_000)
	for name, st := range stores {
		if _, err := st.Check(context.Background(), algorithms.AlgorithmTokenBucket, "dec",
			algorithms.Policy{Limit: 100, RefillPerSecond: 1}, now); err != nil {
			t.Fatal(err)
		}
		lowered := algorithms.Policy{Limit: 2, RefillPerSecond: 1}
		admitted := 0
		for i := 0; i < 10; i++ {
			d, err := st.Check(context.Background(), algorithms.AlgorithmTokenBucket, "dec", lowered, now)
			if err != nil {
				t.Fatal(err)
			}
			if d.Allowed {
				admitted++
			}
			if d.Remaining > lowered.Limit {
				t.Fatalf("%s: remaining %d exceeds the lowered limit", name, d.Remaining)
			}
		}
		if admitted != 2 {
			t.Fatalf("%s: admitted %d after lowering the limit to 2", name, admitted)
		}
	}
}

func TestParseLuaReply_LargeAndFractionalNumbers(t *testing.T) {
	// Lua's tostring renders large numbers in exponent form; Sscanf("%d")
	// used to read "1e+15" as 1.
	d, err := parseSlidingWindowResult([]any{int64(1), "1e+15", "0"},
		algorithms.Policy{Limit: 2e15, Window: time.Second}, time.Now())
	if err != nil || d.Remaining != 1e15 {
		t.Fatalf("remaining=%d err=%v want 1e15", d.Remaining, err)
	}
	d, err = parseTokenBucketResult([]any{int64(1), "2.75", "0"},
		algorithms.Policy{Limit: 5, RefillPerSecond: 1}, time.Unix(0, 0))
	if err != nil || d.Remaining != 2 {
		t.Fatalf("remaining=%d err=%v want floor(2.75)=2", d.Remaining, err)
	}
	if want := time.Unix(0, 0).Add(2250 * time.Millisecond); !d.ResetAt.Equal(want) {
		t.Fatalf("resetAt=%v want %v", d.ResetAt, want)
	}
	// Out-of-range token values are clamped into [0, limit].
	d, _ = parseTokenBucketResult([]any{int64(0), "-0.5", "10"},
		algorithms.Policy{Limit: 5, RefillPerSecond: 1}, time.Now())
	if d.Remaining != 0 || d.RetryAfter != 10*time.Millisecond {
		t.Fatalf("clamp/retry: %+v", d)
	}
}

func TestParseLuaReply_RejectsBadElements(t *testing.T) {
	p := algorithms.Policy{Limit: 1, RefillPerSecond: 1, Window: time.Second}
	for _, res := range []any{
		[]any{int64(1), "not-a-number", "0"},
		[]any{int64(1), "1", math.Pi}, // float64 is never produced by go-redis
		[]any{true, "1", "0"},
	} {
		if _, err := parseTokenBucketResult(res, p, time.Now()); err == nil {
			t.Fatalf("tokenbucket: want error for %v", res)
		}
		if _, err := parseSlidingWindowResult(res, p, time.Now()); err == nil {
			t.Fatalf("slidingwindow: want error for %v", res)
		}
	}
	if _, err := parseSlidingWindowResult([]any{"1"}, p, time.Now()); err == nil {
		t.Fatal("short reply must error")
	}
}
