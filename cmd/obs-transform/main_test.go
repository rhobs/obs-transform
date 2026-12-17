package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/server"
	"obs-transform/pkg/api"
)

func TestRunValidatesPolicyBeforeListening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.yaml")
	config := server.Config{APIConfigPath: path, GRPCAddr: "invalid", HTTPAddr: "invalid"}
	if err := run(t.Context(), config); err == nil || !strings.Contains(err.Error(), "open API configuration") {
		t.Fatalf("missing config: %v", err)
	}
	if err := os.WriteFile(path, []byte("unknown: value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), config); err == nil || !strings.Contains(err.Error(), "field unknown") {
		t.Fatalf("invalid config: %v", err)
	}
}

func TestServiceWiring(t *testing.T) {
	policy, err := api.Decode(strings.NewReader(`
data_sources:
  attributes:
    namespace: test.identity
    key: attributes
    tenant: tenant_id
alertmanager:
  upstream: http://alertmanager.invalid
tenants:
  - name: prod
    loki:
      policies:
        - name: tenant
          match: 'true'
          mode: replace
          matchers:
            - {name: tenant, operator: "=", from_attribute: tenant_id}
            - {name: environment, operator: "=", value: production}
    alertmanager:
      policies:
        - name: tenant-scope
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              from_attribute: tenant_id
            - name: environment
              operator: "="
              value: production
  - name: staging
    loki:
      policies:
        - name: tenant
          match: 'true'
          mode: replace
          matchers:
            - {name: tenant, operator: "=", from_attribute: tenant_id}
            - {name: environment, operator: "=", value: staging}
    alertmanager:
      policies:
        - name: tenant-scope
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              from_attribute: tenant_id
            - name: environment
              operator: "="
              value: staging
`))
	if err != nil {
		t.Fatal(err)
	}
	service, cleanup, err := newService(observability.NewMetrics(), &policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	listener := bufconn.Listen(1024 * 1024)
	t.Cleanup(func() { _ = listener.Close() })
	grpcServer := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(grpcServer, service)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)
	connection, err := grpc.NewClient("passthrough:///ext-proc", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, test := range []struct{ tenant, environment, path string }{
		{"prod", "production", "/api/v2/alerts"}, {"staging", "staging", "/api/v2/alerts"},
		{"prod", "production", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D"},
		{"staging", "staging", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D"},
	} {
		t.Run(test.tenant+test.path, func(t *testing.T) {
			stream, err := extprocv3.NewExternalProcessorClient(connection).Process(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stream.CloseSend() }()
			metadata, err := structpb.NewStruct(map[string]any{"attributes": map[string]any{"tenant_id": test.tenant}})
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Send(&extprocv3.ProcessingRequest{
				MetadataContext: &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"test.identity": metadata}},
				Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{
					{Key: ":method", RawValue: []byte("GET")}, {Key: ":path", RawValue: []byte(test.path)},
				}}}},
			}); err != nil {
				t.Fatal(err)
			}
			response, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			mutations := response.GetRequestHeaders().GetResponse().GetHeaderMutation().GetSetHeaders()
			if len(mutations) != 1 || mutations[0].Header.Key != ":path" {
				t.Fatalf("configured processor was not invoked: %v", response)
			}
			path := string(mutations[0].Header.RawValue)
			if !strings.Contains(path, "tenant%3D%22"+test.tenant+"%22") || !strings.Contains(path, "environment%3D%22"+test.environment+"%22") {
				t.Fatalf("wrong tenant policy applied: %s", path)
			}
		})
	}
}
