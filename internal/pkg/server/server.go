package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"

	"obs-transform/internal/pkg/observability"
)

const shutdownTimeout = 5 * time.Second

type app struct {
	grpcServer *grpc.Server
	httpServer *http.Server
	ready      atomic.Bool
}

type serveResult struct {
	component string
	err       error
}

func Run(ctx context.Context, config Config, metrics *observability.Metrics, service extprocv3.ExternalProcessorServer) error {
	if err := config.valid(); err != nil {
		return err
	}
	grpcListener, err := net.Listen("tcp", config.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen for gRPC processing: %w", err)
	}
	defer func() { _ = grpcListener.Close() }()

	httpListener, err := net.Listen("tcp", config.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen for HTTP probes and metrics: %w", err)
	}
	defer func() { _ = httpListener.Close() }()

	application := newApp(metrics, service)
	return application.serve(ctx, grpcListener, httpListener)
}

func newApp(metrics *observability.Metrics, service extprocv3.ExternalProcessorServer) *app {
	handler := otelgrpc.NewServerHandler(
		otelgrpc.WithPropagators(propagation.TraceContext{}),
	)
	application := &app{grpcServer: grpc.NewServer(grpc.StatsHandler(handler))}
	extprocv3.RegisterExternalProcessorServer(application.grpcServer, service)

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics.Handler())
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", application.readiness)
	application.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
	}
	return application
}

func (a *app) readiness(w http.ResponseWriter, _ *http.Request) {
	if !a.ready.Load() {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *app) serve(ctx context.Context, grpcListener, httpListener net.Listener) error {
	results := make(chan serveResult, 2)
	go func() {
		results <- serveResult{component: "gRPC", err: a.grpcServer.Serve(grpcListener)}
	}()
	go func() {
		results <- serveResult{component: "HTTP", err: a.httpServer.Serve(httpListener)}
	}()
	a.ready.Store(true)
	slog.InfoContext(ctx, "ext_proc server listening",
		"grpc", grpcListener.Addr(),
		"http", httpListener.Addr(),
	)

	var first *serveResult
	select {
	case <-ctx.Done():
	case result := <-results:
		first = &result
	}
	a.ready.Store(false)
	slog.InfoContext(ctx, "stopping ext_proc server")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	grpcStopped := make(chan struct{})
	go func() {
		a.grpcServer.GracefulStop()
		close(grpcStopped)
	}()
	httpStopped := make(chan error, 1)
	go func() { httpStopped <- a.httpServer.Shutdown(shutdownCtx) }()
	select {
	case <-grpcStopped:
	case <-shutdownCtx.Done():
		slog.WarnContext(shutdownCtx, "forcing gRPC shutdown", "timeout", shutdownTimeout)
		a.grpcServer.Stop()
		<-grpcStopped
	}
	httpErr := <-httpStopped
	if httpErr != nil {
		_ = a.httpServer.Close()
	}

	var serveErr error
	remaining := 2
	if first != nil {
		serveErr = fmt.Errorf("%s server stopped unexpectedly: %v", first.component, first.err)
		remaining--
	}
	for range remaining {
		result := <-results
		if result.err != nil && !errors.Is(result.err, grpc.ErrServerStopped) && !errors.Is(result.err, http.ErrServerClosed) {
			serveErr = errors.Join(serveErr, fmt.Errorf("%s server stopped: %w", result.component, result.err))
		}
	}
	if httpErr != nil {
		serveErr = errors.Join(serveErr, fmt.Errorf("shut down HTTP server: %w", httpErr))
	}
	return serveErr
}
