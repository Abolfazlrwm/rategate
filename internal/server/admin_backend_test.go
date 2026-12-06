package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// newRedisLikeServer builds a server whose store, like the Redis backends,
// cannot evaluate the adaptive algorithm.
func newRedisLikeServer(t *testing.T) (*Server, *HTTPServer) {
	t.Helper()
	core, _ := newTestServer(t)
	core = New(core.cfg, unsupportedStore{store.NewMemoryStore(store.MemoryOptions{})}, core.metrics, core.logger)
	core.MarkReady()
	return core, NewHTTPServer(core, http.NotFoundHandler())
}

func TestAdminREST_RejectsPolicyUnsupportedByStore(t *testing.T) {
	_, rest := newRedisLikeServer(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/policies",
		bytes.NewBufferString(`{"name":"burst","algorithm":"adaptive","limit":10,"window_ms":1000}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "admin-test-key")
	w := httptest.NewRecorder()
	rest.Engine().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400 (body %s)", w.Code, w.Body.String())
	}
}

func TestAdminGRPC_RejectsPolicyUnsupportedByStore(t *testing.T) {
	core, _ := newRedisLikeServer(t)
	_, err := NewGRPCAdminServer(core).CreatePolicy(context.Background(), &pb.CreatePolicyRequest{
		Policy: &pb.Policy{Name: "burst", Algorithm: "adaptive", Limit: 10, WindowMs: 1000},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v want InvalidArgument", status.Code(err))
	}
	// Supported algorithms are still accepted.
	if _, err := NewGRPCAdminServer(core).CreatePolicy(context.Background(), &pb.CreatePolicyRequest{
		Policy: &pb.Policy{Name: "tb", Algorithm: "tokenbucket", Limit: 10, RefillPerSecond: 1},
	}); err != nil {
		t.Fatalf("tokenbucket create: %v", err)
	}
}
