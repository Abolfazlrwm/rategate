package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/config"
)

const baseConfig = `
server:
  grpc_host: 127.0.0.1
  grpc_port: 0
  rest_host: 127.0.0.1
  rest_port: 0
store:
  backend: memory
policies:
  - {name: alpha, algorithm: tokenbucket, limit: 1, refill_per_second: 0.001}
`

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newApp loads body from a temp file and builds an App on ephemeral ports.
func newApp(t *testing.T, body string) (a *App, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "rategate.yaml")
	writeConfig(t, path, body)
	loader := config.NewLoader(path, nil)
	cfg, err := loader.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if a, err = New(context.Background(), cfg, loader, quietLogger()); err != nil {
		t.Fatalf("new: %v", err)
	}
	return a, path
}

// start runs a in the background and returns a stop func that cancels it and
// returns Run's error.
func start(t *testing.T, a *App) func() error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool { return status(a, "/readyz") == http.StatusOK })
	var stopped bool
	var result error
	stop := func() error {
		if !stopped {
			cancel()
			select {
			case result = <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("Run did not return after cancel")
			}
			stopped = true
		}
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func status(a *App, path string) int {
	resp, err := http.Get("http://" + a.RESTAddr() + path)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func check(t *testing.T, a *App, body string) int {
	t.Helper()
	resp, err := http.Post("http://"+a.RESTAddr()+"/v1/check", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met within 10s")
}

func TestApp_ServesAndShutsDownCleanly(t *testing.T) {
	a, _ := newApp(t, baseConfig)
	stop := start(t, a)

	if got := check(t, a, `{"key":"k","limit_name":"alpha"}`); got != http.StatusOK {
		t.Fatalf("first check: %d", got)
	}
	if got := check(t, a, `{"key":"k","limit_name":"alpha"}`); got != http.StatusTooManyRequests {
		t.Fatalf("second check: %d", got)
	}
	conn, err := net.DialTimeout("tcp", a.GRPCAddr(), time.Second)
	if err != nil {
		t.Fatalf("grpc listener not accepting: %v", err)
	}
	_ = conn.Close()

	if err := stop(); err != nil {
		t.Fatalf("Run returned %v after a requested shutdown", err)
	}
	if status(a, "/healthz") != 0 {
		t.Fatal("REST still serving after shutdown")
	}
}

// TestApp_BusyPortFailsBeforeReady covers the old behavior where the REST
// port was bound in a goroutine after readiness was reported, so a busy port
// surfaced late (and the process then exited with status 0).
func TestApp_BusyPortFailsBeforeReady(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port

	path := filepath.Join(t.TempDir(), "rategate.yaml")
	writeConfig(t, path, strings.Replace(baseConfig, "rest_port: 0", "rest_port: "+strconv.Itoa(port), 1))
	loader := config.NewLoader(path, nil)
	cfg, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(context.Background(), cfg, loader, quietLogger())
	if err == nil || !strings.Contains(err.Error(), "listen rest") {
		t.Fatalf("want a listen error, got %v", err)
	}
}

// TestApp_ListenerFailureIsReturned: a listener dying at runtime must make
// Run return an error (non-zero exit), not nil.
func TestApp_ListenerFailureIsReturned(t *testing.T) {
	a, _ := newApp(t, baseConfig)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool { return status(a, "/readyz") == http.StatusOK })

	_ = a.restLis.Close() // simulate the listener failing
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run returned nil after a listener failure")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after a listener failure")
	}
}

func TestApp_ReportsNotReadyWhileDraining(t *testing.T) {
	a, _ := newApp(t, baseConfig+"\n")
	a.cfg.Server.ShutdownDelay = 400 * time.Millisecond
	stop := start(t, a)

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	// During the delay the server still answers, but readiness is off so a
	// load balancer stops sending new traffic.
	waitFor(t, func() bool { return status(a, "/readyz") == http.StatusServiceUnavailable })
	if status(a, "/healthz") != http.StatusOK {
		t.Fatal("liveness must stay up while draining")
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestApp_ReloadAppliesPolicyChanges(t *testing.T) {
	a, path := newApp(t, baseConfig)
	start(t, a)

	writeConfig(t, path, strings.Replace(baseConfig, "name: alpha", "name: beta", 1))
	if err := a.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := check(t, a, `{"key":"k","limit_name":"beta"}`); got != http.StatusOK {
		t.Fatalf("new policy not served: %d", got)
	}
	if got := check(t, a, `{"key":"k","limit_name":"alpha"}`); got != http.StatusBadRequest {
		t.Fatalf("removed policy still served: %d", got)
	}

	// An invalid file is rejected and the running policies are kept.
	writeConfig(t, path, strings.Replace(baseConfig, "limit: 1", "limit: 0", 1))
	if err := a.Reload(); err == nil {
		t.Fatal("invalid config must be rejected")
	}
	writeConfig(t, path, "server: [this is not a mapping")
	if err := a.Reload(); err == nil {
		t.Fatal("malformed YAML must be rejected")
	}
	if _, ok := a.core.Policies().Get("beta"); !ok {
		t.Fatal("a failed reload must keep the current policies")
	}
}

func TestApp_PollingPicksUpEdits(t *testing.T) {
	a, path := newApp(t, strings.Replace(baseConfig, "store:", "  config_poll_interval: 50ms\nstore:", 1))
	start(t, a)

	edited := strings.Replace(baseConfig, "store:", "  config_poll_interval: 50ms\nstore:", 1)
	edited = strings.Replace(edited, "name: alpha", "name: gamma", 1)
	writeConfig(t, path, edited)
	waitFor(t, func() bool {
		_, ok := a.core.Policies().Get("gamma")
		return ok
	})
}

func TestApp_ReloadWithoutLoader(t *testing.T) {
	a, _ := newApp(t, baseConfig)
	a.loader = nil
	if err := a.Reload(); err == nil {
		t.Fatal("want an error without a loader")
	}
	a.release(context.Background())
}

func TestRestartOnlyChanges(t *testing.T) {
	cur := &config.Config{}
	next := &config.Config{}
	next.Server.RESTPort = 9999
	next.Log.Level = "debug"
	next.Policies = []config.PolicyConfig{{Name: "p"}} // policies are hot-reloadable
	got := restartOnlyChanges(cur, next)
	if strings.Join(got, ",") != "server,log" {
		t.Fatalf("got %v", got)
	}
}

func TestBuildStore(t *testing.T) {
	for _, b := range []string{"memory", "redis", "redis-cluster"} {
		cfg := &config.Config{}
		cfg.Store.Backend = b
		cfg.Cluster.Addrs = []string{"127.0.0.1:1"}
		cfg.Redis.Addr = "127.0.0.1:1"
		s, err := buildStore(cfg)
		if err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		_ = s.Close()
	}
	cfg := &config.Config{}
	cfg.Store.Backend = "etcd"
	if _, err := buildStore(cfg); err == nil {
		t.Fatal("unknown backend must error")
	}
}

func TestApp_UnreachableRedisStillStarts(t *testing.T) {
	var logs bytes.Buffer
	path := filepath.Join(t.TempDir(), "rategate.yaml")
	writeConfig(t, path, strings.Replace(baseConfig, "backend: memory", "backend: redis", 1)+"redis: {addr: \"127.0.0.1:1\"}\n")
	loader := config.NewLoader(path, nil)
	cfg, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(context.Background(), cfg, loader, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("an unreachable Redis must not prevent startup: %v", err)
	}
	defer a.release(context.Background())
	if !strings.Contains(logs.String(), "store not reachable") {
		t.Fatalf("expected a startup warning, logs: %s", logs.String())
	}
}
