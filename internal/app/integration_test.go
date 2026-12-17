//go:build integration

package app

import (
	"crypto/rand"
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

// TestIntegration_SharedPoliciesOnRealRedis: two instances share policies
// through a real Redis and, separately, a real Redis Cluster (where Pub/Sub
// messages are broadcast across nodes).
func TestIntegration_SharedPoliciesOnRealRedis(t *testing.T) {
	// This scenario mutates a whole policy set. Isolate it even when several
	// test runs share the same Redis or Cluster.
	prefix := "rategate-it-shared-" + rand.Text()
	cases := map[string]string{}
	if addr := os.Getenv("RATEGATE_TEST_REDIS_ADDR"); addr != "" {
		cases["redis"] = "redis: {addr: \"" + addr + "\", prefix: \"" + prefix + "\"}\n"
	}
	if addrs := os.Getenv("RATEGATE_TEST_REDIS_CLUSTER_ADDRS"); addrs != "" {
		cases["redis-cluster"] = "cluster: {addrs: [\"" + strings.ReplaceAll(addrs, ",", "\",\"") + "\"], prefix: \"" + prefix + "\"}\n"
	}
	if len(cases) == 0 {
		t.Skip("no real Redis configured")
	}
	for backend, conn := range cases {
		t.Run(backend, func(t *testing.T) {
			body := strings.Replace(baseConfig, "backend: memory", "backend: "+backend, 1)
			body = strings.Replace(body, "server:\n", "server:\n  admin_api_key: admin\n", 1)
			body += conn + "policy_store: {backend: redis, resync_interval: 1h}\n"

			a, _ := newApp(t, body)
			b, _ := newApp(t, body)
			start(t, a)
			start(t, b)

			name := "it-" + backend
			if got := adminCreate(t, a, `{"name":"`+name+`","algorithm":"tokenbucket","limit":5,"refill_per_second":1}`); got != http.StatusCreated {
				t.Fatalf("create: %d", got)
			}
			waitFor(t, func() bool { return check(t, b, `{"key":"k","limit_name":"`+name+`"}`) == http.StatusOK })

			for _, policy := range []string{name, "alpha"} {
				if err := a.core.DeletePolicy(t.Context(), policy); err != nil {
					t.Fatal(err)
				}
			}
			fresh, _ := newApp(t, body)
			start(t, fresh)
			if got := check(t, fresh, `{"key":"k","limit_name":"alpha"}`); got != http.StatusBadRequest {
				t.Fatalf("new replica should not restore the deleted file policy: status %d", got)
			}
		})
	}
}
