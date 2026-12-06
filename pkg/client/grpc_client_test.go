package client

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/server"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// startAuthedGRPC runs a real RateGate gRPC server requiring api_key "k3y".
func startAuthedGRPC(t *testing.T) *bufconn.Listener {
	t.Helper()
	cfg := &config.Config{}
	cfg.Store.Backend = "memory"
	cfg.Store.DefaultAlgorithm = "tokenbucket"
	cfg.Server.APIKey = "k3y"
	metrics, _ := observability.NewMetrics()
	core := server.New(cfg, store.NewMemoryStore(store.MemoryOptions{}), metrics, slog.New(slog.NewTextHandler(io.Discard, nil)))
	core.MarkReady()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(core.ServerOptions()...)
	server.NewGRPCServer(core).RegisterServer(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis
}

func dialer(lis *bufconn.Listener) grpc.DialOption {
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })
}

func TestGRPCClient_APIKey(t *testing.T) {
	lis := startAuthedGRPC(t)
	req := CheckRequest{Key: "u", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1}

	anon, err := NewGRPCClient("passthrough:///bufnet", WithGRPCDialOptions(dialer(lis)))
	if err != nil {
		t.Fatal(err)
	}
	defer anon.Close()
	if _, err := anon.Check(context.Background(), req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("without key: code=%v want Unauthenticated", status.Code(err))
	}

	authed, err := NewGRPCClient("passthrough:///bufnet",
		WithGRPCDialOptions(dialer(lis)), WithGRPCAPIKey("k3y"), WithGRPCTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer authed.Close()
	resp, err := authed.Check(context.Background(), req)
	if err != nil || !resp.Allowed || resp.Algorithm != "tokenbucket" {
		t.Fatalf("with key: resp=%+v err=%v", resp, err)
	}
	// Second call exceeds limit=1: a denial is a normal response over gRPC.
	resp, err = authed.Check(context.Background(), req)
	if err != nil || resp.Allowed || resp.RetryAfterMs <= 0 {
		t.Fatalf("denial: resp=%+v err=%v", resp, err)
	}
	if st, err := authed.Health(context.Background()); err != nil || st != "SERVING" {
		t.Fatalf("health=%q err=%v", st, err)
	}
}

func TestGRPCClient_TimeoutAppliesWithoutDeadline(t *testing.T) {
	c := &GRPCClient{timeout: time.Second}
	ctx, cancel := c.callContext(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("default timeout not applied")
	}
	parent, pcancel := context.WithTimeout(context.Background(), time.Hour)
	defer pcancel()
	ctx2, cancel2 := c.callContext(parent)
	defer cancel2()
	if d, _ := ctx2.Deadline(); time.Until(d) < 30*time.Minute {
		t.Fatal("caller deadline must take precedence over the default timeout")
	}
}

func TestHTTPClient_TrailingSlashBaseURL(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"allowed":true}`))
	}))
	defer srv.Close()
	if _, err := NewHTTPClient(srv.URL+"/").Check(context.Background(), CheckRequest{Key: "k"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/check" {
		t.Fatalf("path=%q want /v1/check", path)
	}
}
