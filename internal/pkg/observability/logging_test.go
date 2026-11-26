package observability

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestLoggerLevelsAndCorrelation(t *testing.T) {
	var output bytes.Buffer
	logger := NewLogger(&output, slog.LevelInfo)
	logger.DebugContext(t.Context(), "routine processing")
	if output.Len() != 0 {
		t.Fatal("debug processing logged at info level")
	}
	span := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})
	ctx := trace.ContextWithSpanContext(WithRequest(t.Context(), nil, "prod-west"), span)
	logger.With("component", "processor").WithGroup("operation").ErrorContext(ctx, "processing failed", "outcome", "evaluation_error")
	for _, want := range []string{"level=ERROR", "component=processor", "outcome=evaluation_error", "tenant=prod-west", "trace_id=" + span.TraceID().String(), "span_id=" + span.SpanID().String()} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("log missing %q", want)
		}
	}
}
