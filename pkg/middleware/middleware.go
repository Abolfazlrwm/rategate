// Package middleware provides HTTP framework integrations that gate requests
// through a RateGate client.
//
// Two adapters ship today:
//
//   - [GinMiddleware] — for github.com/gin-gonic/gin
//   - [StdlibMiddleware] — for net/http (and any router built on it)
//
// The middleware calls Check once per request with a caller-supplied
// KeyFunc (default [ClientIPKey]). On denial it writes 429 with Retry-After; on error it fails open
// (allows the request) and logs, because a rate-limiter outage should not
// take down the protected service. Override with [WithFailClosed].
package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Abolfazlrwm/rategate/pkg/client"
)

// Limiter is the minimal subset of *client.HTTPClient (or GRPCClient) that
// the middleware needs. Both clients satisfy it.
type Limiter interface {
	Check(ctx context.Context, req client.CheckRequest) (*client.CheckResponse, error)
}

// Options configures the middleware.
type Options struct {
	// KeyFunc extracts the rate-limit key from the request (e.g. user ID,
	// tenant ID, IP). Defaults to [ClientIPKey]. Behind a reverse proxy,
	// supply a KeyFunc that reads the client address your proxy sets (and
	// that you trust); RemoteAddr is then the proxy's address.
	KeyFunc func(r *http.Request) string

	// PolicyName references a pre-configured server-side policy. If empty,
	// the inline Algorithm/Limit/Refill/Window are used.
	PolicyName string

	// Inline policy (used when PolicyName is empty).
	Algorithm string
	Limit     int64
	Refill    float64
	Window    time.Duration

	// Cost is the number of units each request consumes (0 means 1).
	Cost int64

	// CostFunc, when set, computes a per-request cost (e.g. from a batch
	// size header) and takes precedence over Cost. Return 0 for 1 unit.
	CostFunc func(r *http.Request) int64

	// FailClosed, when true, denies the request (503) if the Check call
	// errors. Default false (fail open).
	FailClosed bool

	// Logger for fail-open/fail-closed events.
	Logger *slog.Logger
}

// ClientIPKey is the default KeyFunc: the client's IP address taken from
// r.RemoteAddr with the port stripped.
//
// RemoteAddr is "ip:port", and the port is the client's ephemeral source
// port, which changes on every new TCP connection. Keying on the raw value
// gave each connection its own bucket, so a client could evade the limit
// simply by reconnecting.
func ClientIPKey(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// GinMiddleware returns a Gin handler that rate-limits incoming requests.
func GinMiddleware(l Limiter, opts Options) gin.HandlerFunc {
	if opts.KeyFunc == nil {
		opts.KeyFunc = ClientIPKey
	}
	return func(c *gin.Context) {
		resp, err := check(c.Request.Context(), l, opts, c.Request)
		if err != nil {
			handleError(c, opts, err)
			return
		}
		setRateLimitHeaders(c.Writer.Header(), resp)
		if !resp.Allowed {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error":          "rate limit exceeded",
				"retry_after_ms": resp.RetryAfterMs,
			})
			return
		}
		c.Next()
	}
}

// StdlibMiddleware wraps an http.Handler with rate limiting.
func StdlibMiddleware(l Limiter, opts Options, h http.Handler) http.Handler {
	if opts.KeyFunc == nil {
		opts.KeyFunc = ClientIPKey
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := check(r.Context(), l, opts, r)
		if err != nil {
			if opts.FailClosed {
				http.Error(w, "rate limiter unavailable", http.StatusServiceUnavailable)
				return
			}
			if opts.Logger != nil {
				opts.Logger.Warn("rate limiter error, failing open", "error", err)
			}
			h.ServeHTTP(w, r)
			return
		}
		setRateLimitHeaders(w.Header(), resp)
		if !resp.Allowed {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":"rate limit exceeded","retry_after_ms":%d}`, resp.RetryAfterMs)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// check runs one Check and normalizes the outcome. A denial is always
// returned as (resp with Allowed=false, nil) — including when the Limiter
// reports it as an error, as client.HTTPClient does for HTTP 429 — so that
// only genuine limiter failures reach the fail-open/fail-closed path.
func check(ctx context.Context, l Limiter, opts Options, r *http.Request) (*client.CheckResponse, error) {
	req := buildRequest(opts.KeyFunc(r), opts)
	if opts.CostFunc != nil {
		req.Cost = opts.CostFunc(r)
	}
	resp, err := l.Check(ctx, req)
	if err != nil {
		if denied, ok := client.DeniedDecision(err); ok {
			return denied, nil
		}
		return nil, err
	}
	return resp, nil
}

// setRateLimitHeaders writes the X-RateLimit-* headers (and Retry-After on a
// denial) for a decision.
func setRateLimitHeaders(h http.Header, resp *client.CheckResponse) {
	h.Set("X-RateLimit-Limit", fmt.Sprintf("%d", resp.Limit))
	h.Set("X-RateLimit-Remaining", fmt.Sprintf("%d", resp.Remaining))
	if resp.ResetAtUnixMs > 0 {
		h.Set("X-RateLimit-Reset", fmt.Sprintf("%d", resp.ResetAtUnixMs/1000))
	}
	if !resp.Allowed {
		h.Set("Retry-After", fmt.Sprintf("%d", retrySeconds(resp.RetryAfterMs)))
	}
}

// buildRequest constructs a client.CheckRequest from the middleware options.
func buildRequest(key string, opts Options) client.CheckRequest {
	return client.CheckRequest{
		Key:             key,
		LimitName:       opts.PolicyName,
		Algorithm:       opts.Algorithm,
		Limit:           opts.Limit,
		RefillPerSecond: opts.Refill,
		WindowMs:        opts.Window.Milliseconds(),
		Cost:            opts.Cost,
	}
}

// handleError is shared by the Gin middleware for the error path.
func handleError(c *gin.Context, opts Options, err error) {
	if opts.FailClosed {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "rate limiter unavailable"})
		return
	}
	if opts.Logger != nil {
		opts.Logger.Warn("rate limiter error, failing open", "error", err)
	}
	c.Next()
}

// retrySeconds converts a retry-after-ms value to whole seconds (ceil),
// bounded to a minimum of 1 for the HTTP Retry-After header.
func retrySeconds(retryAfterMs int64) int {
	s := retryAfterMs / 1000
	if retryAfterMs%1000 != 0 {
		s++
	}
	if s < 1 {
		s = 1
	}
	return int(s)
}
