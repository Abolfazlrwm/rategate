package policystore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Abolfazlrwm/rategate/internal/admin"
	"github.com/Abolfazlrwm/rategate/internal/config"
)

func newStore(t *testing.T) (*Redis, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewRedis(client, "test"), mr, client
}

var (
	tb = config.PolicyConfig{Name: "api", Algorithm: "tokenbucket", Limit: 10, RefillPerSecond: 2}
	sw = config.PolicyConfig{Name: "sms", Algorithm: "slidingwindow", Limit: 3, Window: time.Minute}
)

func TestRedis_CRUD(t *testing.T) {
	s, _, _ := newStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, tb); err != nil {
		t.Fatal(err)
	}
	var exists admin.ErrPolicyExists
	if err := s.Create(ctx, tb); !errors.As(err, &exists) {
		t.Fatalf("duplicate create: %v", err)
	}
	updated := tb
	updated.Limit = 20
	if err := s.Update(ctx, updated); err != nil {
		t.Fatal(err)
	}
	var missing admin.ErrPolicyNotFound
	if err := s.Update(ctx, sw); !errors.As(err, &missing) {
		t.Fatalf("update of a missing policy: %v", err)
	}
	if err := s.Create(ctx, sw); err != nil {
		t.Fatal(err)
	}

	got, invalid, err := s.Load(ctx)
	if err != nil || len(invalid) != 0 {
		t.Fatalf("load: %v %v", err, invalid)
	}
	if got["api"] != updated || got["sms"] != sw {
		t.Fatalf("round trip lost data: %+v", got)
	}

	if err := s.Delete(ctx, "api"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "api"); !errors.As(err, &missing) {
		t.Fatalf("delete of a missing policy: %v", err)
	}
}

func TestRedis_LoadSkipsBadRecords(t *testing.T) {
	s, mr, _ := newStore(t)
	if err := s.Create(context.Background(), tb); err != nil {
		t.Fatal(err)
	}
	mr.HSet("test:policies", "garbage", "{not json")
	mr.HSet("test:policies", "renamed", `{"name":"other","algorithm":"tokenbucket","limit":1,"refill_per_second":1}`)

	got, invalid, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(invalid) != 2 {
		t.Fatalf("got %d valid, %d invalid; want 1 and 2", len(got), len(invalid))
	}
}

func TestRedis_SeedOnlyOnce(t *testing.T) {
	s, _, _ := newStore(t)
	ctx := context.Background()
	if seeded, err := s.Seed(ctx, nil); err != nil || seeded {
		t.Fatalf("empty seed: %v %v", seeded, err)
	}
	if seeded, err := s.Seed(ctx, []config.PolicyConfig{tb, sw}); err != nil || !seeded {
		t.Fatalf("first seed: %v %v", seeded, err)
	}
	// A later instance with a different file must not overwrite the store,
	// even after the original policies were edited or removed.
	if err := s.Delete(ctx, "api"); err != nil {
		t.Fatal(err)
	}
	other := config.PolicyConfig{Name: "api", Algorithm: "tokenbucket", Limit: 999, RefillPerSecond: 1}
	if seeded, err := s.Seed(ctx, []config.PolicyConfig{other}); err != nil || seeded {
		t.Fatalf("second seed: %v %v", seeded, err)
	}
	got, _, _ := s.Load(ctx)
	if _, ok := got["api"]; ok || len(got) != 1 {
		t.Fatalf("store was re-seeded: %+v", got)
	}
}

func TestRedis_WatchSeesChangesFromOtherInstances(t *testing.T) {
	s, mr, _ := newStore(t)
	other := NewRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "test")

	ctx, cancel := context.WithCancel(context.Background())
	calls := make(chan struct{}, 10)
	done := make(chan error, 1)
	go func() { done <- s.Watch(ctx, func() { calls <- struct{}{} }) }()

	expectCall := func(what string) {
		t.Helper()
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatalf("no notification for %s", what)
		}
	}
	expectCall("the initial catch-up")
	if err := other.Create(context.Background(), tb); err != nil {
		t.Fatal(err)
	}
	expectCall("a create on another instance")
	if err := other.Delete(context.Background(), "api"); err != nil {
		t.Fatal(err)
	}
	expectCall("a delete on another instance")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch returned %v after cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not return after cancel")
	}
}

func TestRedis_BackendErrors(t *testing.T) {
	s, _, client := newStore(t)
	_ = client.Close()
	ctx := context.Background()
	if _, _, err := s.Load(ctx); err == nil {
		t.Fatal("Load on a closed client must fail")
	}
	if err := s.Create(ctx, tb); err == nil {
		t.Fatal("Create on a closed client must fail")
	}
	if err := s.Update(ctx, tb); err == nil {
		t.Fatal("Update on a closed client must fail")
	}
	if err := s.Delete(ctx, "api"); err == nil {
		t.Fatal("Delete on a closed client must fail")
	}
	if _, err := s.Seed(ctx, []config.PolicyConfig{tb}); err == nil {
		t.Fatal("Seed on a closed client must fail")
	}
	if err := s.Watch(ctx, func() {}); err == nil {
		t.Fatal("Watch on a closed client must fail")
	}
}

// A fresh instance cannot distinguish a never-used Redis key from a hash
// removed by Redis after its last field was deleted. Preserve that distinction.
func TestRedis_DeletedLastPolicySurvivesRestart(t *testing.T) {
	s, _, client := newStore(t)
	ctx := t.Context()
	if _, err := s.Seed(ctx, []config.PolicyConfig{tb}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, tb.Name); err != nil {
		t.Fatal(err)
	}
	restarted := NewRedis(client, "test")
	if seeded, err := restarted.Seed(ctx, []config.PolicyConfig{tb}); err != nil || seeded {
		t.Fatalf("restart must not restore a deleted policy: seeded=%v err=%v", seeded, err)
	}
	var missing admin.ErrPolicyNotFound
	if err := restarted.Delete(ctx, ""); !errors.As(err, &missing) {
		t.Fatalf("empty name is not a policy: %v", err)
	}
	got, invalid, err := restarted.Load(ctx)
	if err != nil || len(got) != 0 || len(invalid) != 0 {
		t.Fatalf("want a clean empty set: got=%v invalid=%v err=%v", got, invalid, err)
	}
	if err := restarted.Create(ctx, sw); err != nil {
		t.Fatal(err)
	}
	got, invalid, err = restarted.Load(ctx)
	if err != nil || len(invalid) != 0 || len(got) != 1 || got[sw.Name] != sw {
		t.Fatalf("create after empty: got=%v invalid=%v err=%v", got, invalid, err)
	}
}
