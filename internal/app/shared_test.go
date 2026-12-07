package app

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/Abolfazlrwm/rategate/internal/config"
)

func sharedConfig(redisAddr string) string {
	return strings.Replace(baseConfig, "backend: memory", "backend: redis", 1) +
		"redis: {addr: \"" + redisAddr + "\", prefix: \"shared\"}\n" +
		"policy_store: {backend: redis, resync_interval: 1h}\n"
}

func adminCreate(t *testing.T, a *App, body string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://"+a.RESTAddr()+"/v1/admin/policies", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// TestApp_SharedPoliciesPropagate runs two complete instances against one
// Redis. A policy created through the admin API of the first must be served
// by the second via the change notification (resync_interval is 1h, so the
// periodic resync cannot be what delivers it).
func TestApp_SharedPoliciesPropagate(t *testing.T) {
	mr := miniredis.RunT(t)
	body := strings.Replace(sharedConfig(mr.Addr()), "server:\n", "server:\n  admin_api_key: admin\n", 1)

	a, _ := newApp(t, body)
	b, _ := newApp(t, body)
	start(t, a)
	start(t, b)

	// Both instances start with the seeded file policy.
	for _, inst := range []*App{a, b} {
		if got := check(t, inst, `{"key":"seed","limit_name":"alpha"}`); got != http.StatusOK && got != http.StatusTooManyRequests {
			t.Fatalf("seeded policy not served: %d", got)
		}
	}

	if got := adminCreate(t, a, `{"name":"burst","algorithm":"tokenbucket","limit":5,"refill_per_second":1}`); got != http.StatusCreated {
		t.Fatalf("create: %d", got)
	}
	waitFor(t, func() bool { return check(t, b, `{"key":"k","limit_name":"burst"}`) == http.StatusOK })
}

func TestApp_SharedModeIgnoresFilePolicyReloads(t *testing.T) {
	mr := miniredis.RunT(t)
	a, path := newApp(t, sharedConfig(mr.Addr()))
	start(t, a)

	writeConfig(t, path, strings.Replace(sharedConfig(mr.Addr()), "name: alpha", "name: beta", 1))
	if err := a.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := a.core.Policies().Get("alpha"); !ok {
		t.Fatal("a file reload replaced the shared policies")
	}
	if _, ok := a.core.Policies().Get("beta"); ok {
		t.Fatal("file policies must only seed an empty shared store")
	}
}

func TestApp_SharedStoreUnreachableAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rategate.yaml")
	writeConfig(t, path, sharedConfig("127.0.0.1:1"))
	loader := config.NewLoader(path, nil)
	cfg, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(context.Background(), cfg, loader, quietLogger())
	if err != nil {
		t.Fatalf("an unreachable shared store must not prevent startup: %v", err)
	}
	defer a.release(context.Background())
	if _, ok := a.core.Policies().Get("alpha"); !ok {
		t.Fatal("must fall back to the file policies")
	}
}

func TestApp_SeedsOnceAfterStartupOutage(t *testing.T) {
	mr := miniredis.RunT(t)
	body := strings.Replace(sharedConfig(mr.Addr()), "resync_interval: 1h", "resync_interval: 25ms", 1)
	mr.Close()
	a, _ := newApp(t, body)
	if _, ok := a.core.Policies().Get("alpha"); !ok {
		t.Fatal("expected the file policy while Redis was unavailable")
	}
	if err := mr.Restart(); err != nil {
		t.Fatal(err)
	}
	start(t, a)
	waitFor(t, func() bool { return mr.HGet("shared:policies", "alpha") != "" })
	if got := check(t, a, `{"key":"recovered","limit_name":"alpha"}`); got != http.StatusOK {
		t.Fatalf("file policy not usable after recovery: HTTP %d", got)
	}
}
