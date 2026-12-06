package server

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
)

const (
	parentTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	traceparent   = "00-" + parentTraceID + "-00f067aa0ba902b7-01"
)

// withSpanRecorder installs an always-sample provider + W3C propagator for the
// duration of the test and returns the recorder.
func withSpanRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
		_ = tp.Shutdown(context.Background())
	})
	return rec
}

func spanByName(t *testing.T, rec *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range rec.Ended() {
		if s.Name() == name {
			return s
		}
	}
	var names []string
	for _, s := range rec.Ended() {
		names = append(names, s.Name())
	}
	t.Fatalf("span %q not recorded; have %v", name, names)
	return nil
}

func TestTracing_RESTContinuesCallerTrace(t *testing.T) {
	rec := withSpanRecorder(t)
	core, rest := newTestServer(t)
	core.cfg.Observability.TracingEnabled = true

	req := httptest.NewRequest(http.MethodPost, "/v1/check",
		bytes.NewBufferString(`{"key":"user:secret-id","limit_name":"strict"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("traceparent", traceparent)
	w := httptest.NewRecorder()
	rest.Engine().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}

	srv := spanByName(t, rec, "POST /v1/check")
	if srv.SpanContext().TraceID().String() != parentTraceID {
		t.Fatalf("server span trace=%s want caller's %s", srv.SpanContext().TraceID(), parentTraceID)
	}
	chk := spanByName(t, rec, "rategate.Check")
	if chk.Parent().SpanID() != srv.SpanContext().SpanID() {
		t.Fatal("rategate.Check must be a child of the server span")
	}
	attrs := map[string]string{}
	for _, kv := range chk.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
		if kv.Value.String() == "user:secret-id" {
			t.Fatalf("rate-limit key leaked into span attribute %s", kv.Key)
		}
	}
	if attrs["rategate.policy"] != "strict" || attrs["rategate.allowed"] != "true" || attrs["rategate.algorithm"] != "tokenbucket" {
		t.Fatalf("unexpected attributes %v", attrs)
	}
}

func TestTracing_GRPCContinuesCallerTrace(t *testing.T) {
	rec := withSpanRecorder(t)
	core, _ := newTestServer(t)
	core.cfg.Observability.TracingEnabled = true

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(core.ServerOptions()...)
	NewGRPCServer(core).RegisterServer(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := metadata.AppendToOutgoingContext(context.Background(), "traceparent", traceparent)
	if _, err := pb.NewRateGateServiceClient(conn).CheckRateLimit(ctx,
		&pb.CheckRateLimitRequest{Key: "k", LimitName: "strict"}); err != nil {
		t.Fatal(err)
	}
	s := spanByName(t, rec, "/rategate.v1.RateGateService/CheckRateLimit")
	if s.SpanContext().TraceID().String() != parentTraceID {
		t.Fatalf("gRPC span trace=%s want %s", s.SpanContext().TraceID(), parentTraceID)
	}
	if spanByName(t, rec, "rategate.Check").Parent().SpanID() != s.SpanContext().SpanID() {
		t.Fatal("rategate.Check must be a child of the RPC span")
	}
}

func TestTracing_ErrorsMarkSpans(t *testing.T) {
	rec := withSpanRecorder(t)
	core, _ := newTestServer(t)
	core.cfg.Observability.TracingEnabled = true
	core.store = errStore{}
	_, _ = core.Check(context.Background(), CheckRequest{Key: "k", PolicyName: "strict"}, timeNow())
	if spanByName(t, rec, "rategate.Check").Status().Code.String() != "Error" {
		t.Fatal("failed check must set span status to Error")
	}
	_, _ = TracingUnaryInterceptor()(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x/Fail"},
		func(context.Context, any) (any, error) { return nil, errFake })
	if spanByName(t, rec, "/x/Fail").Status().Code.String() != "Error" {
		t.Fatal("failed RPC must set span status to Error")
	}
}

func TestTracing_DisabledRecordsNothing(t *testing.T) {
	rec := withSpanRecorder(t)
	_, rest := newTestServer(t) // TracingEnabled defaults to false
	req := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewBufferString(`{"key":"k","limit_name":"strict"}`))
	req.Header.Set("Content-Type", "application/json")
	rest.Engine().ServeHTTP(httptest.NewRecorder(), req)
	if n := len(rec.Ended()); n != 0 {
		t.Fatalf("tracing disabled but %d spans recorded", n)
	}
}

func TestTracing_UnmatchedRouteAndServerError(t *testing.T) {
	rec := withSpanRecorder(t)
	core, rest := newTestServer(t)
	core.cfg.Observability.TracingEnabled = true
	core.store = errStore{}
	engine := rest.Engine()
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nope", nil))
	spanByName(t, rec, "GET unmatched")
	req := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewBufferString(`{"key":"k","limit_name":"strict"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(httptest.NewRecorder(), req)
	if spanByName(t, rec, "POST /v1/check").Status().Code.String() != "Error" {
		t.Fatal("500 response must mark the server span as Error")
	}
}

func TestMetadataCarrier(t *testing.T) {
	c := metadataCarrier(metadata.MD{})
	c.Set("traceparent", "v")
	if c.Get("traceparent") != "v" || c.Get("missing") != "" || len(c.Keys()) != 1 {
		t.Fatalf("carrier misbehaves: %v", c)
	}
}

func TestHTTPServer_MetricsRouteDisabled(t *testing.T) {
	core, _ := newTestServer(t)
	engine := NewHTTPServer(core, nil).Engine()
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("metrics disabled: /metrics status=%d want 404", w.Code)
	}
}
