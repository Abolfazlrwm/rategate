// Package policystore keeps rate-limit policies in Redis so that every
// RateGate instance serves the same set and admin API changes reach all of
// them.
//
// Layout: a single hash, {prefix}:policies, mapping policy name to a JSON
// record. Every mutation is followed by a PUBLISH on
// {prefix}:policies:changed. Instances re-read the hash when notified and on
// a fixed interval, so a lost notification delays convergence but cannot
// leave an instance permanently stale. Policy sets are small (tens to
// thousands of entries), so a full re-read is cheap and avoids ordering
// problems between partial updates.
package policystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Abolfazlrwm/rategate/internal/admin"
	"github.com/Abolfazlrwm/rategate/internal/config"
)

// Redis is a policy store backed by Redis or Redis Cluster.
type Redis struct {
	rdb     redis.UniversalClient
	key     string
	channel string
}

// NewRedis returns a store that keeps its data under prefix.
func NewRedis(rdb redis.UniversalClient, prefix string) *Redis {
	return &Redis{rdb: rdb, key: prefix + ":policies", channel: prefix + ":policies:changed"}
}

// record is the stored form of a policy. Durations are milliseconds, as in
// the REST and gRPC APIs.
type record struct {
	Name            string  `json:"name"`
	Algorithm       string  `json:"algorithm"`
	Limit           int64   `json:"limit"`
	RefillPerSecond float64 `json:"refill_per_second,omitempty"`
	WindowMs        int64   `json:"window_ms,omitempty"`
}

func encode(p config.PolicyConfig) (string, error) {
	if p.Name == "" {
		return "", errors.New("policy name is required")
	}
	b, err := json.Marshal(record{
		Name:            p.Name,
		Algorithm:       p.Algorithm,
		Limit:           p.Limit,
		RefillPerSecond: p.RefillPerSecond,
		WindowMs:        p.Window.Milliseconds(),
	})
	return string(b), err
}

func decode(field, raw string) (config.PolicyConfig, error) {
	var r record
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return config.PolicyConfig{}, fmt.Errorf("decode policy %q: %w", field, err)
	}
	if r.Name != field {
		return config.PolicyConfig{}, fmt.Errorf("policy stored under %q is named %q", field, r.Name)
	}
	return config.PolicyConfig{
		Name:            r.Name,
		Algorithm:       r.Algorithm,
		Limit:           r.Limit,
		RefillPerSecond: r.RefillPerSecond,
		Window:          time.Duration(r.WindowMs) * time.Millisecond,
	}, nil
}

// Load returns every stored policy. Entries that cannot be decoded are
// reported in invalid rather than failing the whole load, so one bad record
// does not take the other policies down with it.
func (s *Redis) Load(ctx context.Context) (policies map[string]config.PolicyConfig, invalid map[string]error, err error) {
	all, err := s.rdb.HGetAll(ctx, s.key).Result()
	if err != nil {
		return nil, nil, fmt.Errorf("load policies: %w", err)
	}
	policies = make(map[string]config.PolicyConfig, len(all))
	invalid = map[string]error{}
	for field, raw := range all {
		if field == "" { // initialization marker, not a policy
			continue
		}
		p, err := decode(field, raw)
		if err != nil {
			invalid[field] = err
			continue
		}
		policies[field] = p
	}
	return policies, invalid, nil
}

// Create stores p, failing with admin.ErrPolicyExists if the name is taken.
func (s *Redis) Create(ctx context.Context, p config.PolicyConfig) error {
	v, err := encode(p)
	if err != nil {
		return err
	}
	created, err := s.rdb.HSetNX(ctx, s.key, p.Name, v).Result()
	if err != nil {
		return fmt.Errorf("create policy: %w", err)
	}
	if !created {
		return admin.ErrPolicyExists{Name: p.Name}
	}
	s.notify(ctx)
	return nil
}

// updateScript overwrites a field only if it already exists, atomically.
var updateScript = redis.NewScript(`
if redis.call('HEXISTS', KEYS[1], ARGV[1]) == 0 then return 0 end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])
return 1
`)

// Update overwrites an existing policy, failing with admin.ErrPolicyNotFound
// if there is none.
func (s *Redis) Update(ctx context.Context, p config.PolicyConfig) error {
	v, err := encode(p)
	if err != nil {
		return err
	}
	updated, err := updateScript.Run(ctx, s.rdb, []string{s.key}, p.Name, v).Int()
	if err != nil {
		return fmt.Errorf("update policy: %w", err)
	}
	if updated == 0 {
		return admin.ErrPolicyNotFound{Name: p.Name}
	}
	s.notify(ctx)
	return nil
}

// Redis removes a hash when its last field is deleted. Retain a marker in
// that case so Seed can distinguish an intentionally empty set from first
// startup. The empty field name cannot collide with a valid policy name.
// The marker and deletion use one key and are atomic on Redis Cluster too.
var deleteScript = redis.NewScript(`
if ARGV[1] == '' then return 0 end
local deleted = redis.call('HDEL', KEYS[1], ARGV[1])
if deleted == 1 and redis.call('EXISTS', KEYS[1]) == 0 then
  redis.call('HSET', KEYS[1], '', '1')
end
return deleted
`)

// Delete removes a policy, failing with admin.ErrPolicyNotFound if there is
// none.
func (s *Redis) Delete(ctx context.Context, name string) error {
	n, err := deleteScript.Run(ctx, s.rdb, []string{s.key}, name).Int()
	if err != nil {
		return fmt.Errorf("delete policy: %w", err)
	}
	if n == 0 {
		return admin.ErrPolicyNotFound{Name: name}
	}
	s.notify(ctx)
	return nil
}

// seedScript writes the given fields only if the hash does not exist yet.
var seedScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then return 0 end
for i = 1, #ARGV, 2 do
  redis.call('HSET', KEYS[1], ARGV[i], ARGV[i + 1])
end
return 1
`)

// Seed stores policies only if the store has never been written to, and
// reports whether it did. It runs on every startup; only the first instance
// to start against an empty Redis seeds it, so later edits made through the
// admin API are not overwritten by a restart.
func (s *Redis) Seed(ctx context.Context, policies []config.PolicyConfig) (bool, error) {
	if len(policies) == 0 {
		return false, nil
	}
	args := make([]any, 0, 2*len(policies))
	for _, p := range policies {
		v, err := encode(p)
		if err != nil {
			return false, err
		}
		args = append(args, p.Name, v)
	}
	seeded, err := seedScript.Run(ctx, s.rdb, []string{s.key}, args...).Int()
	if err != nil {
		return false, fmt.Errorf("seed policies: %w", err)
	}
	if seeded == 1 {
		s.notify(ctx)
	}
	return seeded == 1, nil
}

// notify tells other instances to re-read the store. A failed PUBLISH is not
// an error for the caller: the write itself succeeded, and the periodic
// resync picks it up.
func (s *Redis) notify(ctx context.Context) {
	_ = s.rdb.Publish(ctx, s.channel, "changed").Err()
}

// Watch calls onChange for every change notification until ctx is done. It
// returns nil when ctx is canceled and an error if the subscription fails;
// callers retry.
func (s *Redis) Watch(ctx context.Context, onChange func()) error {
	sub := s.rdb.Subscribe(ctx, s.channel)
	defer sub.Close()
	// Wait for the subscription to be confirmed so no notification sent
	// after Watch returns from here is missed.
	if _, err := sub.Receive(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("subscribe %s: %w", s.channel, err)
	}
	onChange() // catch up on anything that changed before we subscribed
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-ch:
			if !ok {
				return errors.New("policy notifications closed")
			}
			onChange()
		}
	}
}
