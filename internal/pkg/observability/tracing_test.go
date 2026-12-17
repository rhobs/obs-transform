package observability

import (
	"context"
	"net"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

type traceReceiver struct {
	tracepb.UnimplementedTraceServiceServer
	requests chan *tracepb.ExportTraceServiceRequest
}

func (r *traceReceiver) Export(_ context.Context, request *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	r.requests <- request
	return &tracepb.ExportTraceServiceResponse{}, nil
}

func TestTracingFlushesAndHonorsParentSampling(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	receiver := &traceReceiver{requests: make(chan *tracepb.ExportTraceServiceRequest, 1)}
	server := grpc.NewServer()
	tracepb.RegisterTraceServiceServer(server, receiver)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	provider, shutdown, err := NewTracing(t.Context(), "http://"+listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	tracer := provider.Tracer("test")
	_, span := tracer.Start(t.Context(), "root")
	span.End()
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, Remote: true,
	})
	_, ignored := tracer.Start(trace.ContextWithRemoteSpanContext(t.Context(), parent), "unsampled")
	ignored.End()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case request := <-receiver.requests:
		if len(request.ResourceSpans) != 1 {
			t.Fatal("expected one exported resource")
		}
		resource := request.ResourceSpans[0]
		if len(resource.ScopeSpans) != 1 || len(resource.ScopeSpans[0].Spans) != 1 || resource.ScopeSpans[0].Spans[0].Name != "root" {
			t.Fatal("shutdown did not flush the sampled span or exported an unsampled span")
		}
		if attributes := resource.Resource.Attributes; len(attributes) != 1 || attributes[0].Key != "service.name" || attributes[0].Value.GetStringValue() != "obs-transform" {
			t.Error("unexpected tracing resource attributes")
		}
	default:
		t.Fatal("shutdown returned before spans reached the collector")
	}
}

func TestTracingRejectsInvalidEndpoints(t *testing.T) {
	for _, endpoint := range []string{"", "collector:4317", "ftp://collector:4317", "http://dummy:dummy@collector:4317", "http://collector:4317/path", "http://collector:4317?query", "http://collector:4317#fragment"} {
		if _, _, err := NewTracing(t.Context(), endpoint); err == nil {
			t.Errorf("accepted invalid OTLP endpoint %q", endpoint)
		}
	}
}
