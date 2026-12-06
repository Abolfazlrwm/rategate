// Package server
//
// grpc_recovery.go — panic recovery for the gRPC transport.
//
// grpc-go does not recover panics raised by handlers: a single panic in any
// RPC terminates the whole process, taking every in-flight request (on both
// transports) with it. The REST side has had RecoveryMiddleware since Phase 1;
// these interceptors give gRPC the same guarantee ("no request path may panic
// the process", CONTRIBUTING.md Non-Negotiable Standards).
package server

import (
	"context"
	"log/slog"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RecoveryUnaryInterceptor converts a handler panic into codes.Internal and
// logs the stack trace. Install it as the outermost interceptor so it also
// covers panics in the interceptors chained after it.
func RecoveryUnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("grpc panic recovered", "error", r, "method", info.FullMethod, "stack", string(debug.Stack()))
				resp, err = nil, status.Error(codes.Internal, "internal server error")
			}
		}()
		return handler(ctx, req)
	}
}

// RecoveryStreamInterceptor is the streaming counterpart of
// RecoveryUnaryInterceptor (used by the health Watch and reflection streams).
func RecoveryStreamInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("grpc panic recovered", "error", r, "method", info.FullMethod, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal server error")
			}
		}()
		return handler(srv, ss)
	}
}

// ServerOptions returns the interceptor chain every RateGate gRPC server
// should be built with: panic recovery (outermost), then API-key auth. main
// and tests share it so the production wiring is what gets tested.
//
// With tracing enabled a tracing interceptor sits between the two, so that
// rejected (unauthenticated) calls are traced too.
func (s *Server) ServerOptions() []grpc.ServerOption {
	unary := []grpc.UnaryServerInterceptor{RecoveryUnaryInterceptor(s.logger)}
	if s.tracingEnabled() {
		unary = append(unary, TracingUnaryInterceptor())
	}
	unary = append(unary, s.AuthUnaryInterceptor())
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(RecoveryStreamInterceptor(s.logger)),
	}
}
