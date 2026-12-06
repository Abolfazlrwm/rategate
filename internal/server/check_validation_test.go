package server

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/algorithms"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// invalidRequests are inputs that must be rejected as the caller's fault.
func invalidRequests() map[string]CheckRequest {
	return map[string]CheckRequest{
		"missing key":       {Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: 1}},
		"zero limit":        {Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 0, RefillPerSecond: 1}},
		"negative limit":    {Key: "k", Algorithm: "slidingwindow", Policy: algorithms.Policy{Limit: -5, Window: time.Second}},
		"zero refill":       {Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1}},
		"NaN refill":        {Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: math.NaN()}},
		"Inf refill":        {Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: math.Inf(1)}},
		"zero window":       {Key: "k", Algorithm: "slidingwindow", Policy: algorithms.Policy{Limit: 1}},
		"unknown algorithm": {Key: "k", Algorithm: "leakybucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: 1}},
		"unknown policy":    {Key: "k", PolicyName: "does-not-exist"},
	}
}

// TestServer_InvalidInputNeverFailsOpen is the regression test for the
// fail-open bypass: before the fix, with store.fail_open=true any client could
// skip rate limiting entirely by sending limit=0 or an unknown algorithm,
// because the resulting validation error was treated like a store outage.
func TestServer_InvalidInputNeverFailsOpen(t *testing.T) {
	for _, failOpen := range []bool{false, true} {
		for name, req := range invalidRequests() {
			t.Run(name, func(t *testing.T) {
				core, _ := newTestServer(t)
				core.cfg.Store.FailOpen = failOpen
				res, err := core.Check(context.Background(), req, time.Now())
				if err == nil {
					t.Fatalf("fail_open=%v: want error, got allowed=%v", failOpen, res.Allowed)
				}
				if !errors.Is(err, ErrInvalidArgument) {
					t.Fatalf("fail_open=%v: error %v must wrap ErrInvalidArgument", failOpen, err)
				}
				if errors.Is(err, ErrStoreFailure) {
					t.Fatalf("validation error must not be classified as a store failure: %v", err)
				}
				if res.Allowed {
					t.Fatalf("fail_open=%v: invalid input must never be admitted", failOpen)
				}
			})
		}
	}
}

// unsupportedStore wraps the memory store but reports that it cannot run the
// adaptive algorithm, standing in for the Redis backends.
type unsupportedStore struct{ *store.MemoryStore }

func (unsupportedStore) Supports(algo string) bool { return algo != algorithms.AlgorithmAdaptive }

func TestServer_AlgorithmUnsupportedByStoreIsInvalidArgument(t *testing.T) {
	core, _ := newTestServer(t)
	core.store = unsupportedStore{store.NewMemoryStore(store.MemoryOptions{})}
	core.cfg.Store.FailOpen = true
	_, err := core.Check(context.Background(), CheckRequest{
		Key: "k", Algorithm: "adaptive", Policy: algorithms.Policy{Limit: 1, Window: time.Second},
	}, time.Now())
	if !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("want InvalidArgument 'not supported', got %v", err)
	}
}

// rejectingStore returns a validation error from the store itself, exercising
// the defense-in-depth classification in Server.Check.
type rejectingStore struct{ errStore }

func (rejectingStore) Check(_ context.Context, algo, _ string, _ algorithms.Policy, now time.Time) (algorithms.Decision, error) {
	return algorithms.Decision{ResetAt: now}, algorithms.ErrInvalidPolicy{Algo: algo, Reason: "store says no"}
}

func TestServer_StoreValidationErrorIsNotFailedOpen(t *testing.T) {
	core, _ := newTestServer(t)
	core.store = rejectingStore{}
	core.cfg.Store.FailOpen = true
	res, err := core.Check(context.Background(), CheckRequest{
		Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: 1},
	}, time.Now())
	if !errors.Is(err, ErrInvalidArgument) || res.Allowed {
		t.Fatalf("store-side validation error must be InvalidArgument and denied; got allowed=%v err=%v", res.Allowed, err)
	}
}

func TestServer_StoreFailureWrapsErrStoreFailure(t *testing.T) {
	core, _ := newTestServer(t)
	core.store = errStore{}
	_, err := core.Check(context.Background(), CheckRequest{
		Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: 1},
	}, time.Now())
	if !errors.Is(err, ErrStoreFailure) {
		t.Fatalf("want ErrStoreFailure, got %v", err)
	}
}

func TestHTTPServer_InvalidInlinePolicyIs400(t *testing.T) {
	_, rest := newTestServer(t)
	engine := rest.Engine()
	for _, body := range []string{
		`{"key":"u1","algorithm":"tokenbucket","limit":0,"refill_per_second":1}`,
		`{"key":"u1","algorithm":"leakybucket","limit":1,"refill_per_second":1}`,
		`{"key":"u1","algorithm":"slidingwindow","limit":3}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status=%d want 400 (resp %s)", body, w.Code, w.Body.String())
		}
	}
}

// TestTransports_StoreErrorDetailsNotLeaked asserts that backend error text
// (which can contain hostnames, ports and driver internals) stays server-side.
func TestTransports_StoreErrorDetailsNotLeaked(t *testing.T) {
	core, rest := newTestServer(t)
	core.store = errStore{} // error text: "store unavailable"

	req := httptest.NewRequest(http.MethodPost, "/v1/check",
		bytes.NewBufferString(`{"key":"u1","algorithm":"tokenbucket","limit":1,"refill_per_second":1}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	rest.Engine().ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "store unavailable") {
		t.Fatalf("REST response leaked backend error detail: %s", w.Body.String())
	}

	g := NewGRPCServer(core)
	_, err := g.CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: "u1", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1,
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("code=%v want Internal", status.Code(err))
	}
	if strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("gRPC status leaked backend error detail: %v", err)
	}
}

func TestGRPCServer_InvalidInlinePolicyIsInvalidArgument(t *testing.T) {
	core, _ := newTestServer(t)
	core.cfg.Store.FailOpen = true
	g := NewGRPCServer(core)
	_, err := g.CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: "u1", Algorithm: "tokenbucket", Limit: 0, RefillPerSecond: 1,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v want InvalidArgument", status.Code(err))
	}
	_, err = g.CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: "u1", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: math.NaN(),
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("NaN refill: code=%v want InvalidArgument", status.Code(err))
	}
}
