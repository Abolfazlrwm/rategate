package middleware

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/server"
	"github.com/Abolfazlrwm/rategate/internal/store"
	"github.com/Abolfazlrwm/rategate/pkg/client"
)

// startRateGate runs a real rategate REST server (memory store) on a local
// httptest listener and returns its base URL.
func startRateGate(t *testing.T) string {
	t.Helper()
	cfg := &config.Config{}
	cfg.Store.Backend = "memory"
	cfg.Store.DefaultAlgorithm = "tokenbucket"
	metrics, reg := observability.NewMetrics()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	core := server.New(cfg, store.NewMemoryStore(store.MemoryOptions{}), metrics, logger)
	core.MarkReady()
	rest := server.NewHTTPServer(core, promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	ts := httptest.NewServer(rest.Engine())
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestE2E_MiddlewareWithHTTPClientDenies wires the documented integration —
// GinMiddleware / StdlibMiddleware over client.HTTPClient against a real
// server — and asserts that requests beyond the limit are actually rejected.
//
// Regression: HTTPClient reports a denial as an *HTTPError (status 429), and
// the middleware treated every error as a limiter outage and failed open, so
// with the HTTP client the middleware admitted everything.
func TestE2E_MiddlewareWithHTTPClientDenies(t *testing.T) {
	base := startRateGate(t)
	limiter := client.NewHTTPClient(base, client.WithHTTPTimeout(2*time.Second))
	opts := Options{
		KeyFunc:   func(*http.Request) string { return "e2e-user" },
		Algorithm: "tokenbucket",
		Limit:     2,
		Refill:    0.001, // effectively no refill during the test
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	ginOpts := opts
	ginOpts.KeyFunc = func(*http.Request) string { return "e2e-gin" }
	engine.Use(GinMiddleware(limiter, ginOpts))
	engine.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	std := StdlibMiddleware(limiter, opts, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for name, h := range map[string]http.Handler{"gin": engine, "stdlib": std} {
		var codes []int
		var lastRetryAfter string
		for i := 0; i < 4; i++ {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
			codes = append(codes, w.Code)
			lastRetryAfter = w.Header().Get("Retry-After")
		}
		want := []int{200, 200, 429, 429}
		for i := range want {
			if codes[i] != want[i] {
				t.Fatalf("%s: status sequence %v, want %v", name, codes, want)
			}
		}
		if lastRetryAfter == "" {
			t.Fatalf("%s: denied response missing Retry-After", name)
		}
	}
}
