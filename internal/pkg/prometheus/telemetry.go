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
)

const tracerName = "obs-transform/internal/pkg/prometheus"

func recordPolicy(ctx context.Context, span trace.Span, name string, result policyResult, err error, elapsed time.Duration) {
	span.SetAttributes(
		attribute.String("policy.outcome", result.outcome),
		attribute.Bool("policy.evaluated", result.outcome != "jwt_error"),
		attribute.Int("prometheus.enforced_labels", result.matcherCount),
	)
	switch result.outcome {
	case "applied", "attribute_error", "matcher_error":
		span.SetAttributes(attribute.Bool("policy.matched", true))
	case "not_matched":
		span.SetAttributes(attribute.Bool("policy.matched", false))
	}
	if err != nil {
		span.SetAttributes(semconv.ErrorTypeKey.String(result.outcome))
		span.SetStatus(codes.Error, "policy execution failed")
	}
	observability.ObservePolicy(ctx, name, result.outcome, elapsed)
	level := slog.LevelDebug
	if result.outcome == "jwt_error" {
		level = slog.LevelWarn
	}
	slog.LogAttrs(ctx, level, "Prometheus policy completed",
		slog.String("policy", name),
		slog.String("outcome", result.outcome),
		slog.Int("enforced_labels", result.matcherCount),
		slog.Duration("duration", elapsed),
	)
}
