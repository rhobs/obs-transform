package extproc

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"obs-transform/internal/pkg/observability"
)

func recordMessage(ctx context.Context, span trace.Span, stage string, response *extprocv3.ProcessingResponse, matched bool, elapsed time.Duration) {
	outcome := messageOutcome(response, matched)
	span.SetAttributes(attribute.String("ext_proc.outcome", outcome))
	if tenant := observability.Tenant(ctx); tenant != "" {
		span.SetAttributes(attribute.String("tenant.name", tenant))
	}
	logger := slog.With(
		"stage", stage,
		"outcome", outcome,
		"duration", elapsed,
	)
	level := slog.LevelDebug
	if rejected := response.GetImmediateResponse(); rejected != nil {
		code := int(rejected.GetStatus().GetCode())
		reason := strings.TrimSpace(string(rejected.Body))
		span.SetAttributes(
			semconv.HTTPResponseStatusCode(code),
			semconv.ErrorTypeKey.String(strconv.Itoa(code)),
		)
		span.SetStatus(codes.Error, reason)
		logger = logger.With("status_code", code, "reason", reason)
		if code >= 500 {
			level = slog.LevelError
		}
	}
	logger.Log(ctx, level, "processing message completed")
}

func messageOutcome(response *extprocv3.ProcessingResponse, matched bool) string {
	switch {
	case response.GetImmediateResponse() != nil:
		return "rejected"
	case response.GetRequestHeaders().GetResponse().GetHeaderMutation() != nil:
		return "headers_mutated"
	case response.GetRequestBody().GetResponse().GetBodyMutation() != nil:
		return "body_mutated"
	case response.GetRequestBody().GetResponse().GetHeaderMutation() != nil:
		return "headers_mutated"
	case matched:
		return "matched"
	default:
		return "pass_through"
	}
}

func logStream(ctx context.Context, err error) {
	level := slog.LevelDebug
	if err != nil && status.Code(err) != grpccodes.Canceled {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "processing stream closed", "code", status.Code(err).String())
}
