// Package client
//
// grpc_client.go — gRPC client wrapper for RateGateService.
package client

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
)

// GRPCClient wraps the generated RateGateServiceClient.
type GRPCClient struct {
	conn    *grpc.ClientConn
	client  pb.RateGateServiceClient
	apiKey  string
	timeout time.Duration
}

// GRPCOption configures a new GRPCClient.
type GRPCOption func(*grpcSettings)

type grpcSettings struct {
	apiKey   string
	timeout  time.Duration
	creds    credentials.TransportCredentials
	dialOpts []grpc.DialOption
}

// WithGRPCAPIKey sends `x-api-key: key` metadata on every call, matching the
// server's api_key setting.
func WithGRPCAPIKey(key string) GRPCOption {
	return func(s *grpcSettings) { s.apiKey = key }
}

// WithGRPCTransportCredentials sets the transport security, e.g.
// credentials.NewTLS(&tls.Config{...}). The default is insecure (plaintext),
// suitable only for loopback or a trusted network/mesh.
func WithGRPCTransportCredentials(c credentials.TransportCredentials) GRPCOption {
	return func(s *grpcSettings) { s.creds = c }
}

// WithGRPCTimeout bounds each call whose context has no deadline. Zero (the
// default) leaves calls bounded only by the caller's context.
func WithGRPCTimeout(d time.Duration) GRPCOption {
	return func(s *grpcSettings) { s.timeout = d }
}

// WithGRPCDialOptions appends raw grpc.DialOptions (custom dialers,
// interceptors, keepalive, ...). Applied after the options derived from the
// other settings.
func WithGRPCDialOptions(opts ...grpc.DialOption) GRPCOption {
	return func(s *grpcSettings) { s.dialOpts = append(s.dialOpts, opts...) }
}

// NewGRPCClient creates a GRPCClient for target. With no options it uses
// plaintext transport and no API key, exactly as before; see the With*
// options for TLS, authentication and timeouts.
func NewGRPCClient(target string, opts ...GRPCOption) (*GRPCClient, error) {
	s := grpcSettings{creds: insecure.NewCredentials()}
	for _, o := range opts {
		o(&s)
	}
	dial := append([]grpc.DialOption{grpc.WithTransportCredentials(s.creds)}, s.dialOpts...)
	conn, err := grpc.NewClient(target, dial...)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", target, err)
	}
	return &GRPCClient{
		conn:    conn,
		client:  pb.NewRateGateServiceClient(conn),
		apiKey:  s.apiKey,
		timeout: s.timeout,
	}, nil
}

// Close closes the underlying gRPC connection.
func (c *GRPCClient) Close() error { return c.conn.Close() }

// callContext attaches the API key and the default timeout to ctx.
func (c *GRPCClient) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.apiKey != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-api-key", c.apiKey)
	}
	if _, has := ctx.Deadline(); !has && c.timeout > 0 {
		return context.WithTimeout(ctx, c.timeout)
	}
	return ctx, func() {}
}

// Check performs a rate-limit check over gRPC.
//
// req mirrors the REST CheckRequest; algorithm/limit/refill/window are
// inlined when LimitName is empty. Unlike HTTPClient, a denial is a normal
// response with Allowed=false, not an error.
func (c *GRPCClient) Check(ctx context.Context, req CheckRequest) (*CheckResponse, error) {
	ctx, cancel := c.callContext(ctx)
	defer cancel()
	resp, err := c.client.CheckRateLimit(ctx, &pb.CheckRateLimitRequest{
		Key:             req.Key,
		LimitName:       req.LimitName,
		Algorithm:       req.Algorithm,
		Limit:           req.Limit,
		RefillPerSecond: req.RefillPerSecond,
		WindowMs:        req.WindowMs,
		Cost:            req.Cost,
	})
	if err != nil {
		return nil, err
	}
	return &CheckResponse{
		Allowed:       resp.GetAllowed(),
		Remaining:     resp.GetRemaining(),
		Limit:         resp.GetLimit(),
		ResetAtUnixMs: resp.GetResetAtUnixMs(),
		RetryAfterMs:  resp.GetRetryAfterMs(),
		Algorithm:     resp.GetAlgorithm(),
	}, nil
}

// Health performs a gRPC HealthCheck.
func (c *GRPCClient) Health(ctx context.Context) (string, error) {
	ctx, cancel := c.callContext(ctx)
	defer cancel()
	resp, err := c.client.HealthCheck(ctx, &pb.HealthCheckRequest{})
	if err != nil {
		return "", err
	}
	return resp.GetStatus().String(), nil
}
