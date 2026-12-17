package alertmanager

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
)

const tracerName = "obs-transform/internal/pkg/alertmanager"

func recordMutation(ctx context.Context, span trace.Span, operation string, result processor.Result, labels int) {
	span.SetAttributes(attribute.Int("alertmanager.enforced_labels", labels))
	if rejected := result.Rejection; rejected != nil {
		span.SetAttributes(
			semconv.HTTPResponseStatusCode(rejected.StatusCode),
			semconv.ErrorTypeKey.String("request_rejected"),
		)
		span.SetStatus(codes.Error, rejected.Message)
	}
	slog.DebugContext(ctx, "Alertmanager transformation completed",
		"operation", operation,
		"enforced_labels", labels,
		"rejected", result.Rejection != nil,
	)
}

func recordLookup(ctx context.Context, span trace.Span, outcome string, result processor.Result, labels int, elapsed time.Duration) {
	span.SetAttributes(
		attribute.String("alertmanager.lookup.outcome", outcome),
		attribute.Int("alertmanager.enforced_labels", labels),
		attribute.Bool("alertmanager.ownership_verified", outcome == "owned"),
	)
	if rejected := result.Rejection; rejected != nil {
		span.SetAttributes(semconv.ErrorTypeKey.String(outcome))
		span.SetStatus(codes.Error, rejected.Message)
	}
	observability.ObserveLookup(ctx, outcome, elapsed)
	slog.DebugContext(ctx, "Alertmanager ownership lookup completed",
		"outcome", outcome,
		"duration", elapsed,
	)
}
