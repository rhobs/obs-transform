package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"

	"obs-transform/internal/pkg/alertmanager"
	"obs-transform/internal/pkg/extproc"
	"obs-transform/internal/pkg/loki"
	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/internal/pkg/prometheus"
	"obs-transform/internal/pkg/server"
	"obs-transform/pkg/api"
)

func main() {
	slog.SetDefault(observability.NewLogger(os.Stderr, slog.LevelInfo))
	config, err := server.ParseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		slog.Error("invalid flags", "error", err)
		os.Exit(2)
	}
	slog.SetDefault(observability.NewLogger(os.Stderr, config.LogLevel))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, config); err != nil {
		slog.Error("ext_proc server stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, config server.Config) error {
	policy, err := loadPolicy(config.APIConfigPath)
	if err != nil {
		return err
	}
	if config.OTLPEndpoint != "" {
		provider, shutdown, err := observability.NewTracing(ctx, config.OTLPEndpoint)
		if err != nil {
			return fmt.Errorf("configure tracing: %w", err)
		}
		otel.SetTracerProvider(provider)
		defer func() {
			flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := shutdown(flush); err != nil {
				slog.Error("flush traces", "error", err)
			}
		}()
	}
	metrics := observability.NewMetrics()
	service, cleanup, err := newService(metrics, policy)
	if err != nil {
		return err
	}
	defer cleanup()
	return server.Run(ctx, config, metrics, service)
}

func loadPolicy(path string) (*api.API, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open API configuration: %w", err)
	}
	defer func() { _ = file.Close() }()
	parsed, err := api.Decode(file)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func newService(metrics *observability.Metrics, policy *api.API) (*extproc.Service, func(), error) {
	config := extproc.Config{Processors: make(map[string][]processor.Processor)}
	if policy == nil {
		return extproc.NewService(metrics, config), func() {}, nil
	}
	if err := policy.Valid(); err != nil {
		return nil, nil, err
	}
	config.Attributes = policy.DataSources.Attributes
	config.JWT = policy.DataSources.JWT
	cleanup := func() {}
	var backend *alertmanager.Backend
	for _, tenant := range policy.Tenants {
		if tenant.Alertmanager != nil {
			var err error
			backend, err = alertmanager.NewBackend(policy.Alertmanager)
			if err != nil {
				return nil, nil, err
			}
			cleanup = backend.Close
			break
		}
	}
	for _, tenant := range policy.Tenants {
		if tenant.Alertmanager != nil {
			selected, err := backend.NewProcessor(tenant.Alertmanager)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			config.Processors[tenant.Name] = append(config.Processors[tenant.Name], selected)
		}
		if tenant.Prometheus != nil {
			selected, err := prometheus.NewProcessor(tenant.Prometheus)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			config.Processors[tenant.Name] = append(config.Processors[tenant.Name], selected)
		}
		if tenant.Loki != nil {
			selected, err := loki.NewProcessor(tenant.Loki)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			config.Processors[tenant.Name] = append(config.Processors[tenant.Name], selected)
		}
	}
	return extproc.NewService(metrics, config), cleanup, nil
}
