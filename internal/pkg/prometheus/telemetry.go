package prometheus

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

const tracerName = "obs-transform/internal/pkg/prometheus"

func recordPolicy(ctx context.Context, span trace.Span, name string, result processor.Evaluation, err error, elapsed time.Duration) {
	span.SetAttributes(
		attribute.String("policy.outcome", result.Outcome),
		attribute.Bool("policy.evaluated", result.Outcome != "jwt_error"),
		attribute.Int("prometheus.enforced_labels", len(result.Matchers)),
	)
	switch result.Outcome {
	case "applied", "attribute_error", "matcher_error":
		span.SetAttributes(attribute.Bool("policy.matched", true))
	case "not_matched":
		span.SetAttributes(attribute.Bool("policy.matched", false))
	}
	if err != nil {
		span.SetAttributes(semconv.ErrorTypeKey.String(result.Outcome))
		span.SetStatus(codes.Error, "policy execution failed")
	}
	observability.ObservePolicy(ctx, name, result.Outcome, elapsed)
	level := slog.LevelDebug
	if result.Outcome == "jwt_error" {
		level = slog.LevelWarn
	}
	slog.LogAttrs(ctx, level, "Prometheus policy completed",
		slog.String("policy", name),
		slog.String("outcome", result.Outcome),
		slog.Int("enforced_labels", len(result.Matchers)),
		slog.Duration("duration", elapsed),
	)
}
