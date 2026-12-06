package server

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func TestRecoveryUnaryInterceptor_ConvertsPanicToInternal(t *testing.T) {
	core, _ := newTestServer(t)
	intercept := RecoveryUnaryInterceptor(core.logger)
	resp, err := intercept(context.Background(), nil,
		&grpc.UnaryServerInfo{FullMethod: "/rategate.v1.RateGateService/CheckRateLimit"},
		func(context.Context, any) (any, error) { panic("boom") })
	if resp != nil {
		t.Fatalf("resp=%v want nil", resp)
	}
	if status.Code(err) != codes.Internal {
		t.Fatalf("code=%v want Internal", status.Code(err))
	}
}

func TestRecoveryUnaryInterceptor_PassesThrough(t *testing.T) {
	core, _ := newTestServer(t)
	resp, err := RecoveryUnaryInterceptor(core.logger)(context.Background(), nil,
		&grpc.UnaryServerInfo{FullMethod: "/x/y"},
		func(context.Context, any) (any, error) { return "ok", nil })
	if err != nil || resp != "ok" {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
}

func TestRecoveryStreamInterceptor_ConvertsPanicToInternal(t *testing.T) {
	core, _ := newTestServer(t)
	err := RecoveryStreamInterceptor(core.logger)(nil, nil,
		&grpc.StreamServerInfo{FullMethod: "/grpc.health.v1.Health/Watch"},
		func(any, grpc.ServerStream) error { panic("boom") })
	if status.Code(err) != codes.Internal {
		t.Fatalf("code=%v want Internal", status.Code(err))
	}
	if err := RecoveryStreamInterceptor(core.logger)(nil, nil,
		&grpc.StreamServerInfo{FullMethod: "/x/y"},
		func(any, grpc.ServerStream) error { return nil }); err != nil {
		t.Fatalf("pass-through stream returned %v", err)
	}
}

// panicOnCheck makes every Check panic, standing in for any latent bug in a
// request path.
type panicOnCheck struct{ errStore }

func (panicOnCheck) Check(context.Context, string, string, algorithms.Policy, time.Time) (algorithms.Decision, error) {
	panic("simulated bug in the store")
}

// TestGRPCServer_PanicDoesNotKillProcess runs a real gRPC server built with
// ServerOptions (the production chain) over bufconn and drives a request whose
// handler panics. Before the recovery interceptor existed this crashed the
// test binary; now the client sees codes.Internal and the server keeps serving.
func TestGRPCServer_PanicDoesNotKillProcess(t *testing.T) {
	core, _ := newTestServer(t)
	core.cfg.Server.APIKey = "client-secret"
	core.store = panicOnCheck{}

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(core.ServerOptions()...)
	NewGRPCServer(core).RegisterServer(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := pb.NewRateGateServiceClient(conn)
	req := &pb.CheckRateLimitRequest{Key: "k", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1}

	// Auth still runs inside the chain: no key -> Unauthenticated.
	if _, err := client.CheckRateLimit(context.Background(), req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no key: code=%v want Unauthenticated", status.Code(err))
	}
	authed := metadata.AppendToOutgoingContext(context.Background(), "x-api-key", "client-secret")
	for i := 0; i < 2; i++ { // twice: the server must survive the first panic
		if _, err := client.CheckRateLimit(authed, req); status.Code(err) != codes.Internal {
			t.Fatalf("call %d: code=%v want Internal", i, status.Code(err))
		}
	}
	if _, err := client.HealthCheck(context.Background(), &pb.HealthCheckRequest{}); err != nil {
		t.Fatalf("server stopped serving after a panic: %v", err)
	}
}

func TestAPIKeyMatches(t *testing.T) {
	cases := []struct {
		got, want string
		ok        bool
	}{
		{"secret", "secret", true},
		{"", "secret", false},
		{"secre", "secret", false},
		{"secret2", "secret", false},
		{"Secret", "secret", false},
		{"secret", "", false}, // an empty configured key never matches
	}
	for _, c := range cases {
		if apiKeyMatches(c.got, c.want) != c.ok {
			t.Fatalf("apiKeyMatches(%q,%q) != %v", c.got, c.want, c.ok)
		}
	}
}
