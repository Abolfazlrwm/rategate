//go:build integration

package app

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestIntegration_ServerOnRealRedis runs the whole server against a real
// Redis: config loading, store wiring, readiness (which pings Redis) and the
// REST check path.
func TestIntegration_ServerOnRealRedis(t *testing.T) {
	addr := os.Getenv("RATEGATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("RATEGATE_TEST_REDIS_ADDR not set")
	}
	body := strings.Replace(baseConfig, "backend: memory", "backend: redis", 1) +
		"redis: {addr: \"" + addr + "\", prefix: \"rategate-it-app-" + t.Name() + "\"}\n"
	a, _ := newApp(t, body)
	start(t, a)

	key := `{"key":"user-` + t.Name() + `","limit_name":"alpha"}`
	if got := check(t, a, key); got != http.StatusOK {
		t.Fatalf("first check: %d", got)
	}
	if got := check(t, a, key); got != http.StatusTooManyRequests {
		t.Fatalf("second check: %d", got)
	}
}
