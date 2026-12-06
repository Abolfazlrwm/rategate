package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/policystore"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// sharedServer builds a server on a Redis store with the shared policy store
// attached, against the given miniredis.
func sharedServer(t *testing.T, mr *miniredis.Miniredis) (*Server, *HTTPServer, *redis.Client) {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cfg := &config.Config{}
	cfg.Store.Backend = "redis"
	cfg.Store.DefaultAlgorithm = "tokenbucket"
	cfg.Server.AdminAPIKey = "admin-test-key"
	cfg.PolicyStore.Backend = config.PolicyStoreRedis
	metrics, _ := observability.NewMetrics()
	core := New(cfg, store.NewRedisStoreWithClient(client, "t"), metrics, slog.New(slog.NewTextHandler(io.Discard, nil)))
	core.UseSharedPolicies(policystore.NewRedis(client, "t"))
	core.MarkReady()
	return core, NewHTTPServer(core, http.NotFoundHandler()), client
}

func TestSharedPolicies_ChangesReachOtherInstances(t *testing.T) {
	mr := miniredis.RunT(t)
	a, restA, _ := sharedServer(t, mr)
	b, _, _ := sharedServer(t, mr)
	ctx := context.Background()

	w := adminPost(t, restA, "/v1/admin/policies", `{"name":"burst","algorithm":"tokenbucket","limit":1,"refill_per_second":0.001}`, "admin-test-key")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	// The writer serves the policy immediately.
	if r, err := a.Check(ctx, CheckRequest{Key: "k", PolicyName: "burst"}, time.Now()); err != nil || !r.Allowed {
		t.Fatalf("writer: %+v %v", r, err)
	}
	// Another instance serves it after a sync (normally triggered by the
	// change notification; called directly here).
	if err := b.SyncPolicies(ctx); err != nil {
		t.Fatal(err)
	}
	if r, err := b.Check(ctx, CheckRequest{Key: "k", PolicyName: "burst"}, time.Now()); err != nil || r.Allowed {
		t.Fatalf("other instance must share the policy and the key state: %+v %v", r, err)
	}

	if w := adminPost(t, restA, "/v1/admin/policies", `{"name":"burst","algorithm":"tokenbucket","limit":1,"refill_per_second":1}`, "admin-test-key"); w.Code != http.StatusConflict {
		t.Fatalf("duplicate create: %d", w.Code)
	}
	if err := a.UpdatePolicy(ctx, config.PolicyConfig{Name: "nope", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1}); err == nil {
		t.Fatal("update of a missing policy must fail")
	}
	if err := a.DeletePolicy(ctx, "burst"); err != nil {
		t.Fatal(err)
	}
	_ = b.SyncPolicies(ctx)
	if _, err := b.Check(ctx, CheckRequest{Key: "k", PolicyName: "burst"}, time.Now()); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("deleted policy still served on the other instance: %v", err)
	}
}

func TestSharedPolicies_ValidationAndUnsupportedAlgorithms(t *testing.T) {
	mr := miniredis.RunT(t)
	_, restA, _ := sharedServer(t, mr)
	for _, body := range []string{
		`{"name":"zero","algorithm":"tokenbucket","limit":0,"refill_per_second":1}`,
		`{"name":"aimd","algorithm":"adaptive","limit":10,"window_ms":1000}`, // the Redis store lacks adaptive
	} {
		if w := adminPost(t, restA, "/v1/admin/policies", body, "admin-test-key"); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", body, w.Code)
		}
	}
	if got, _, _ := policystore.NewRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "t").Load(context.Background()); len(got) != 0 {
		t.Fatalf("invalid policies reached the shared store: %+v", got)
	}
}

func TestSharedPolicies_InvalidStoredEntriesAreSkipped(t *testing.T) {
	mr := miniredis.RunT(t)
	a, _, _ := sharedServer(t, mr)
	ctx := context.Background()
	if err := a.CreatePolicy(ctx, config.PolicyConfig{Name: "ok", Algorithm: "tokenbucket", Limit: 5, RefillPerSecond: 1}); err != nil {
		t.Fatal(err)
	}
	// Written by hand or by a newer version: must not take "ok" down.
	mr.HSet("t:policies", "aimd", `{"name":"aimd","algorithm":"adaptive","limit":10,"window_ms":1000}`)
	mr.HSet("t:policies", "broken", "{")
	if err := a.SyncPolicies(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Policies().Get("ok"); !ok {
		t.Fatal("valid policy dropped because of invalid neighbours")
	}
	if _, ok := a.Policies().Get("aimd"); ok {
		t.Fatal("unsupported policy loaded")
	}
	if got := testutil.ToFloat64(a.metrics.PolicySyncs.WithLabelValues("partial")); got < 1 {
		t.Fatalf("partial sync not counted: %v", got)
	}
}

func TestSharedPolicies_StoreDown(t *testing.T) {
	mr := miniredis.RunT(t)
	a, restA, client := sharedServer(t, mr)
	_ = client.Close()

	w := adminPost(t, restA, "/v1/admin/policies", `{"name":"x","algorithm":"tokenbucket","limit":1,"refill_per_second":1}`, "admin-test-key")
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "closed") {
		t.Fatalf("create with the store down: %d %s (want 503, generic message)", w.Code, w.Body.String())
	}
	_, err := NewGRPCAdminServer(a).CreatePolicy(context.Background(), &pb.CreatePolicyRequest{
		Policy: &pb.Policy{Name: "x", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1},
	})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("gRPC create with the store down: %v", status.Code(err))
	}
	if err := a.SyncPolicies(context.Background()); !errors.Is(err, ErrStoreFailure) {
		t.Fatalf("sync with the store down: %v", err)
	}
}

func TestSharedPolicies_LocalModeUnaffected(t *testing.T) {
	core, _ := newTestServer(t)
	if core.SharedPoliciesEnabled() {
		t.Fatal("local mode reported as shared")
	}
	if err := core.SyncPolicies(context.Background()); err != nil {
		t.Fatalf("SyncPolicies must be a no-op in local mode: %v", err)
	}
}
