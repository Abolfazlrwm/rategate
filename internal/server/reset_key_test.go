package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func adminPost(t *testing.T, rest *HTTPServer, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	w := httptest.NewRecorder()
	rest.Engine().ServeHTTP(w, req)
	return w
}

func TestAdminREST_ResetKeyUnblocksClient(t *testing.T) {
	core, rest := newTestServer(t)
	for i := 0; i < 3; i++ { // "strict" allows 2
		_, _ = core.Check(context.Background(), CheckRequest{Key: "tenant/acme:api", PolicyName: "strict"}, time.Now())
	}
	if r, _ := core.Check(context.Background(), CheckRequest{Key: "tenant/acme:api", PolicyName: "strict"}, time.Now()); r.Allowed {
		t.Fatal("precondition: key should be limited")
	}

	if w := adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"tenant/acme:api"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no admin key: status=%d want 401", w.Code)
	}
	w := adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"tenant/acme:api","algorithm":"tokenbucket"}`, "admin-test-key")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"existed":true`) {
		t.Fatalf("reset: status=%d body=%s", w.Code, w.Body.String())
	}
	if r, _ := core.Check(context.Background(), CheckRequest{Key: "tenant/acme:api", PolicyName: "strict"}, time.Now()); !r.Allowed {
		t.Fatal("key still limited after reset")
	}
	// Idempotent: resetting again (all algorithms) reports existed=false.
	_ = adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"tenant/acme:api"}`, "admin-test-key")
	w = adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"tenant/acme:api"}`, "admin-test-key")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"existed":false`) {
		t.Fatalf("second reset: status=%d body=%s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{}`, `{"key":"k","algorithm":"leakybucket"}`} {
		if w := adminPost(t, rest, "/v1/admin/keys/reset", body, "admin-test-key"); w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status=%d want 400", body, w.Code)
		}
	}
}

func TestAdminREST_ResetKeyDisabledWithoutCredentials(t *testing.T) {
	core, rest := newTestServer(t)
	core.cfg.Server.AdminAPIKey = ""
	if w := adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"k"}`, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503 (admin API disabled)", w.Code)
	}
}

// resetFailStore fails resets, and storeWithoutReset cannot reset at all.
type resetFailStore struct{ errStore }

func (resetFailStore) ResetKey(context.Context, string, string) (bool, error) {
	return false, errors.New("backend down")
}

func TestServer_ResetKeyErrors(t *testing.T) {
	core, rest := newTestServer(t)
	core.store = errStore{} // implements neither KeyResetter nor AlgorithmSupporter
	if _, err := core.ResetKey(context.Background(), "k", ""); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("want ErrNotSupported, got %v", err)
	}
	if w := adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"k"}`, "admin-test-key"); w.Code != http.StatusNotImplemented {
		t.Fatalf("status=%d want 501", w.Code)
	}
	core.store = resetFailStore{}
	if _, err := core.ResetKey(context.Background(), "k", "tokenbucket"); !errors.Is(err, ErrStoreFailure) {
		t.Fatalf("want ErrStoreFailure, got %v", err)
	}
	w := adminPost(t, rest, "/v1/admin/keys/reset", `{"key":"k"}`, "admin-test-key")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "backend down") {
		t.Fatalf("status=%d body=%s (want generic 500)", w.Code, w.Body.String())
	}
	if _, err := core.ResetKey(context.Background(), strings.Repeat("k", 2000), ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("over-long key: %v", err)
	}
	core.store = unsupportedStoreWithReset{}
	if _, err := core.ResetKey(context.Background(), "k", "adaptive"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("unsupported algorithm: %v", err)
	}
}

type unsupportedStoreWithReset struct{ resetFailStore }

func (unsupportedStoreWithReset) Supports(a string) bool { return a != algorithms.AlgorithmAdaptive }

func TestAdminGRPC_ResetKey(t *testing.T) {
	core, _ := newTestServer(t)
	a := NewGRPCAdminServer(core)
	_, _ = core.Check(context.Background(), CheckRequest{Key: "g", PolicyName: "strict"}, time.Now())
	resp, err := a.ResetKey(context.Background(), &pb.ResetKeyRequest{Key: "g"})
	if err != nil || !resp.GetExisted() {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if _, err := a.ResetKey(context.Background(), &pb.ResetKeyRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty key: code=%v", status.Code(err))
	}
	core.store = errStore{}
	if _, err := a.ResetKey(context.Background(), &pb.ResetKeyRequest{Key: "g"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("no resetter: code=%v", status.Code(err))
	}
	core.store = resetFailStore{}
	if _, err := a.ResetKey(context.Background(), &pb.ResetKeyRequest{Key: "g"}); status.Code(err) != codes.Internal {
		t.Fatalf("failing resetter: code=%v", status.Code(err))
	}
}
