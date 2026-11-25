package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"obs_ext_proc/internal/pkg/extproc"
	"obs_ext_proc/internal/pkg/observability"
)

func TestReadiness(t *testing.T) {
	metrics := observability.NewMetrics()
	application := newApp(metrics, extproc.NewService(metrics, extproc.Config{}))
	for _, ready := range []bool{false, true, false} {
		application.ready.Store(ready)
		recorder := httptest.NewRecorder()
		application.readiness(recorder, httptest.NewRequest("GET", "/readyz", nil))
		want := http.StatusServiceUnavailable
		if ready {
			want = http.StatusOK
		}
		if recorder.Code != want {
			t.Errorf("ready=%t: status = %d, want %d", ready, recorder.Code, want)
		}
	}
}

func TestServeProcessesRequestsAndDrainsStream(t *testing.T) {
	application, grpcListener, httpListener, cancel, done := startApp(t, extproc.Config{})
	client := &http.Client{Timeout: time.Second}
	t.Cleanup(client.CloseIdleConnections)
	baseURL := "http://" + httpListener.Addr().String()
	for _, path := range []string{"/livez", "/readyz", "/metrics"} {
		response, err := client.Get(baseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d", path, response.StatusCode)
		}
	}
	connection, err := grpc.NewClient(grpcListener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	stream, err := extprocv3.NewExternalProcessorClient(connection).Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request := &extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{}},
	}
	if err := stream.Send(request); err != nil {
		t.Fatal(err)
	}
	if response, err := stream.Recv(); err != nil || response.GetRequestHeaders() == nil {
		t.Fatalf("initial response = %v, error = %v", response, err)
	}
	response, err := client.Get(baseURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, metric := range []string{`ext_proc_messages_total{stage="request_headers"} 1`, "go_goroutines "} {
		if !strings.Contains(string(body), metric) {
			t.Errorf("metrics missing %q", metric)
		}
	}

	cancel()
	await(t, func() bool { return !application.ready.Load() })
	request = &extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: &extprocv3.HttpHeaders{}},
	}
	if err := stream.Send(request); err != nil {
		t.Fatalf("send during drain: %v", err)
	}
	if response, err := stream.Recv(); err != nil || response.GetResponseHeaders() == nil {
		t.Fatalf("drain response = %v, error = %v", response, err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("stream end = %v, want EOF", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop after stream completion")
	}
}

func TestServeStopsWhenListenerFails(t *testing.T) {
	_, grpcListener, _, _, done := startApp(t, extproc.Config{})
	if err := grpcListener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "gRPC server stopped unexpectedly") {
			t.Fatalf("listener failure = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop after listener failure")
	}
}

func TestRunReleasesGRPCListenerWhenHTTPListenFails(t *testing.T) {
	listener := listen(t)
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	metrics := observability.NewMetrics()
	err := Run(t.Context(), Config{GRPCAddr: address, HTTPAddr: "invalid-address"}, metrics, extproc.NewService(metrics, extproc.Config{}))
	if err == nil || !strings.Contains(err.Error(), "listen for HTTP") {
		t.Fatalf("Run() = %v, want HTTP listen failure", err)
	}
	replacement, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("gRPC listener was not released: %v", err)
	}
	_ = replacement.Close()
}

func startApp(t *testing.T, config extproc.Config) (*app, net.Listener, net.Listener, context.CancelFunc, <-chan error) {
	t.Helper()
	grpcListener := listen(t)
	httpListener := listen(t)
	metrics := observability.NewMetrics()
	service := extproc.NewService(metrics, config)
	application := newApp(metrics, service)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		err := application.serve(ctx, grpcListener, httpListener)
		done <- err
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(7 * time.Second):
			t.Error("server did not shut down")
		}
	})
	await(t, application.ready.Load)
	return application, grpcListener, httpListener, cancel, done
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func await(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition was not met")
		}
		time.Sleep(time.Millisecond)
	}
}
