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

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func TestServer_KeyLengthLimit(t *testing.T) {
	core, _ := newTestServer(t)
	core.cfg.Server.MaxKeyLength = 8
	tb := algorithms.Policy{Limit: 1, RefillPerSecond: 1}
	if _, err := core.Check(context.Background(), CheckRequest{Key: "12345678", Algorithm: "tokenbucket", Policy: tb}, time.Now()); err != nil {
		t.Fatalf("key at the limit rejected: %v", err)
	}
	_, err := core.Check(context.Background(), CheckRequest{Key: "123456789", Algorithm: "tokenbucket", Policy: tb}, time.Now())
	if !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "maximum length") {
		t.Fatalf("over-long key: got %v", err)
	}
}

func TestServer_DefaultKeyLengthLimitApplies(t *testing.T) {
	core, _ := newTestServer(t) // MaxKeyLength unset -> default 1024
	g := NewGRPCServer(core)
	_, err := g.CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: strings.Repeat("k", 1025), Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v want InvalidArgument", status.Code(err))
	}
}

func TestServer_RequireNamedPolicies(t *testing.T) {
	core, rest := newTestServer(t)
	core.cfg.Server.RequireNamedPolicies = true
	engine := rest.Engine()

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}
	if w := post(`{"key":"u","algorithm":"tokenbucket","limit":1000000,"refill_per_second":1000}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "inline policies are disabled") {
		t.Fatalf("inline request: status=%d body=%s", w.Code, w.Body.String())
	}
	if w := post(`{"key":"u","limit_name":"strict"}`); w.Code != http.StatusOK {
		t.Fatalf("named request: status=%d body=%s", w.Code, w.Body.String())
	}
	_, err := NewGRPCServer(core).CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: "u", Algorithm: "tokenbucket", Limit: 5, RefillPerSecond: 1,
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("gRPC inline: code=%v want InvalidArgument", status.Code(err))
	}
}

func TestHTTPServer_BodyLimit(t *testing.T) {
	core, rest := newTestServer(t)
	core.cfg.Server.MaxRequestBytes = 128
	engine := rest.Engine()

	big := `{"key":"` + strings.Repeat("a", 512) + `","algorithm":"tokenbucket","limit":1,"refill_per_second":1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader(big))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversize body: status=%d want 413", w.Code)
	}

	// Chunked (unknown length) bodies are cut off by MaxBytesReader.
	req = httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader(big))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("streamed oversize body: status=%d want 400", w.Code)
	}
}

func TestHTTPServer_ClientIPTrustedProxies(t *testing.T) {
	whoami := func(trusted []string) string {
		core, rest := newTestServer(t)
		core.cfg.Server.TrustedProxies = trusted
		engine := rest.Engine()
		engine.GET("/whoami", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
		req := httptest.NewRequest(http.MethodGet, "/whoami", nil)
		req.RemoteAddr = "198.51.100.9:4444"
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w.Body.String()
	}
	if got := whoami(nil); got != "198.51.100.9" {
		t.Fatalf("default: client ip %q; X-Forwarded-For must be ignored", got)
	}
	if got := whoami([]string{"198.51.100.0/24"}); got != "1.2.3.4" {
		t.Fatalf("trusted proxy: client ip %q want the forwarded address", got)
	}
	if got := whoami([]string{"not-an-ip"}); got != "198.51.100.9" {
		t.Fatalf("invalid proxy list must fall back to trusting none, got %q", got)
	}
}

func TestDurationFromMs(t *testing.T) {
	if got := durationFromMs(1500); got != 1500*time.Millisecond {
		t.Fatalf("1500ms -> %v", got)
	}
	if got := durationFromMs(math.MaxInt64); got != time.Duration(math.MaxInt64) {
		t.Fatalf("overflow must saturate, got %v", got)
	}
	if got := durationFromMs(-5); got >= 0 {
		t.Fatalf("negative must stay negative for validation to reject, got %v", got)
	}
}
