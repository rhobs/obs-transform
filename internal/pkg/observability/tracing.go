package observability

import (
	"context"
	"crypto/tls"
	"errors"
	"net/url"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// NewTracing exports spans to an explicitly configured OTLP/gRPC endpoint.
func NewTracing(ctx context.Context, endpoint string) (*sdktrace.TracerProvider, func(context.Context) error, error) {
	target, err := url.Parse(endpoint)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" ||
		target.User != nil || target.Path != "" || target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
		return nil, nil, errors.New("OTLP endpoint must be an HTTP(S) origin without credentials, path, query, or fragment")
	}
	var transport credentials.TransportCredentials = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if target.Scheme == "http" {
		transport = insecure.NewCredentials()
	}
	connection, err := grpc.NewClient(target.Host, grpc.WithTransportCredentials(transport), grpc.WithNoProxy())
	if err != nil {
		return nil, nil, err
	}
	exporter, err := otlptracegrpc.New(ctx, otlptracegrpc.WithGRPCConn(connection), otlptracegrpc.WithHeaders(map[string]string{}))
	if err != nil {
		_ = connection.Close()
		return nil, nil, err
	}
	service := resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceName("obs-transform"))
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
		sdktrace.WithResource(service),
	)
	return provider, func(ctx context.Context) error {
		return errors.Join(provider.Shutdown(ctx), connection.Close())
	}, nil
}
