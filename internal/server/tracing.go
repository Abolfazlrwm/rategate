// Package server
//
// tracing.go — OpenTelemetry spans and W3C trace-context propagation.
//
// Tracing is opt-in (observability.tracing_enabled). When it is off none of
// this code runs on the hot path. When it is on:
//
//   - the REST and gRPC transports extract an incoming W3C traceparent and
//     start a server span, so RateGate appears inside the caller's trace;
//   - Server.Check records an internal "rategate.Check" span carrying the
//     algorithm, store, policy name and decision.
//
// The rate-limit key is deliberately NOT recorded: keys are usually user IDs,
// API keys or IP addresses, which do not belong in a tracing backend.
package server

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const tracerName = "github.com/Abolfazlrwm/rategate/internal/server"

func (s *Server) tracingEnabled() bool { return s.cfg.Observability.TracingEnabled }

// Check resolves the policy for a request and delegates to the store; see
// [Server.check] for the semantics. When tracing is enabled the evaluation is
// wrapped in a "rategate.Check" span.
func (s *Server) Check(ctx context.Context, req CheckRequest, now time.Time) (CheckResult, error) {
	if !s.tracingEnabled() {
		return s.check(ctx, req, now)
	}
	ctx, span := otel.Tracer(tracerName).Start(ctx, "rategate.Check")
	defer span.End()
	res, err := s.check(ctx, req, now)
	span.SetAttributes(
		attribute.String("rategate.store", s.store.Name()),
		attribute.String("rategate.algorithm", res.Algorithm),
		attribute.String("rategate.policy", req.PolicyName),
		attribute.Bool("rategate.allowed", res.Allowed),
		attribute.Int64("rategate.limit", res.Limit),
		attribute.Int64("rategate.remaining", res.Remaining),
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
	}
	return res, err
}

// TracingMiddleware starts a server span per REST request, continuing any
// trace the caller propagated via the traceparent header.
func TracingMiddleware() gin.HandlerFunc {
	tracer := otel.Tracer(tracerName)
	return func(c *gin.Context) {
		ctx := otel.GetTextMapPropagator().Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		ctx, span := tracer.Start(ctx, c.Request.Method+" "+route,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", c.Request.Method),
				attribute.String("http.route", route),
			))
		defer span.End()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		code := c.Writer.Status()
		span.SetAttributes(attribute.Int("http.response.status_code", code))
		if code >= 500 {
			span.SetStatus(otelcodes.Error, "server error")
		}
	}
}

// metadataCarrier adapts incoming gRPC metadata to the OTel TextMapCarrier.
type metadataCarrier metadata.MD

func (m metadataCarrier) Get(key string) string {
	if v := metadata.MD(m).Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (m metadataCarrier) Set(key, value string) { metadata.MD(m).Set(key, value) }

func (m metadataCarrier) Keys() []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// TracingUnaryInterceptor starts a server span per unary RPC, continuing any
// trace propagated in the request metadata.
func TracingUnaryInterceptor() grpc.UnaryServerInterceptor {
	tracer := otel.Tracer(tracerName)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			ctx = otel.GetTextMapPropagator().Extract(ctx, metadataCarrier(md))
		}
		ctx, span := tracer.Start(ctx, info.FullMethod,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("rpc.system", "grpc"), attribute.String("rpc.method", info.FullMethod)))
		defer span.End()
		resp, err := handler(ctx, req)
		st := status.Convert(err)
		span.SetAttributes(attribute.String("rpc.grpc.status_code", st.Code().String()))
		if err != nil {
			span.SetStatus(otelcodes.Error, st.Message())
		}
		return resp, err
	}
}
