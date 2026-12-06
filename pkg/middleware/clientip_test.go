package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Abolfazlrwm/rategate/pkg/client"
)

type keyRecorder struct {
	keys  []string
	costs []int64
	deny  bool
}

func (k *keyRecorder) Check(_ context.Context, req client.CheckRequest) (*client.CheckResponse, error) {
	k.keys = append(k.keys, req.Key)
	k.costs = append(k.costs, req.Cost)
	return &client.CheckResponse{Allowed: !k.deny, Limit: 1, RetryAfterMs: 1500}, nil
}

func TestClientIPKey(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7:50001":   "203.0.113.7",
		"[2001:db8::1]:443":   "2001:db8::1",
		"unix-socket-no-port": "unix-socket-no-port",
	}
	for remote, want := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		if got := ClientIPKey(r); got != want {
			t.Fatalf("ClientIPKey(%q)=%q want %q", remote, got, want)
		}
	}
}

// TestDefaultKey_StableAcrossConnections is the regression test for limit
// evasion: two connections from one client (different ephemeral ports) must
// map to the same rate-limit key, for both adapters.
func TestDefaultKey_StableAcrossConnections(t *testing.T) {
	std := &keyRecorder{}
	h := StdlibMiddleware(std, Options{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	gin.SetMode(gin.TestMode)
	gn := &keyRecorder{}
	engine := gin.New()
	engine.Use(GinMiddleware(gn, Options{}))
	engine.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, addr := range []string{"203.0.113.7:50001", "203.0.113.7:50002"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		h.ServeHTTP(httptest.NewRecorder(), r)
		engine.ServeHTTP(httptest.NewRecorder(), r)
	}
	for name, rec := range map[string]*keyRecorder{"stdlib": std, "gin": gn} {
		if len(rec.keys) != 2 || rec.keys[0] != "203.0.113.7" || rec.keys[1] != rec.keys[0] {
			t.Fatalf("%s: keys=%q want the client IP twice", name, rec.keys)
		}
	}
}

func TestMiddleware_CostAndCostFunc(t *testing.T) {
	rec := &keyRecorder{}
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	StdlibMiddleware(rec, Options{Cost: 3}, noop).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	StdlibMiddleware(rec, Options{Cost: 3, CostFunc: func(*http.Request) int64 { return 9 }}, noop).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if len(rec.costs) != 2 || rec.costs[0] != 3 || rec.costs[1] != 9 {
		t.Fatalf("costs=%v want [3 9] (CostFunc wins)", rec.costs)
	}
}

func TestStdlibMiddleware_DeniedResponseIsJSON(t *testing.T) {
	h := StdlibMiddleware(&keyRecorder{deny: true}, Options{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("denied request reached the handler")
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d want 429", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content-type=%q", ct)
	}
	if w.Header().Get("Retry-After") != "2" {
		t.Fatalf("Retry-After=%q want 2 (ceil of 1500ms)", w.Header().Get("Retry-After"))
	}
	if w.Body.String() != `{"error":"rate limit exceeded","retry_after_ms":1500}` {
		t.Fatalf("body=%s", w.Body.String())
	}
}
