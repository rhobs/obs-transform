package extproc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"obs_ext_proc/internal/pkg/observability"
)

func TestProcessPassThrough(t *testing.T) {
	client, metrics := startService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := client.Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	headers := &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{
		Headers: []*corev3.HeaderValue{{Key: "x-test", RawValue: []byte("unchanged")}},
	}}
	body := &extprocv3.HttpBody{Body: []byte("unchanged body")}
	trailers := &extprocv3.HttpTrailers{Trailers: headers.Headers}
	common := &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
	tests := []struct {
		stage    string
		request  *extprocv3.ProcessingRequest
		response *extprocv3.ProcessingResponse
	}{
		{
			stage:    "request_headers",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: headers}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{RequestHeaders: &extprocv3.HeadersResponse{Response: common}}},
		},
		{
			stage:    "request_body",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: body}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{Response: common}}},
		},
		{
			stage:    "request_body",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{Body: []byte("next chunk")}}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{Response: common}}},
		},
		{
			stage:    "request_trailers",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestTrailers{RequestTrailers: trailers}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestTrailers{RequestTrailers: &extprocv3.TrailersResponse{}}},
		},
		{
			stage:    "response_headers",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: headers}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseHeaders{ResponseHeaders: &extprocv3.HeadersResponse{Response: common}}},
		},
		{
			stage:    "response_body",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseBody{ResponseBody: body}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseBody{ResponseBody: &extprocv3.BodyResponse{Response: common}}},
		},
		{
			stage:    "response_trailers",
			request:  &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseTrailers{ResponseTrailers: trailers}},
			response: &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseTrailers{ResponseTrailers: &extprocv3.TrailersResponse{}}},
		},
	}
	for _, test := range tests {
		if err := stream.Send(test.request); err != nil {
			t.Fatalf("%s: send: %v", test.stage, err)
		}
		response, err := stream.Recv()
		if err != nil {
			t.Fatalf("%s: receive: %v", test.stage, err)
		}
		if !proto.Equal(response, test.response) {
			t.Errorf("%s: response = %v, want %v", test.stage, response, test.response)
		}
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("stream end = %v, want EOF", err)
	}
	assertMetrics(t, metrics,
		`ext_proc_streams_total{code="OK"} 1`,
		`ext_proc_messages_total{stage="request_body"} 2`,
		`ext_proc_messages_total{stage="response_trailers"} 1`,
	)
}

func TestProcessObservabilityMode(t *testing.T) {
	client, metrics := startService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := client.Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := stream.Send(&extprocv3.ProcessingRequest{
			ObservabilityMode: true,
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if response, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("observability response = %v, error = %v, want EOF", response, err)
	}
	assertMetrics(t, metrics, `ext_proc_messages_total{stage="request_headers"} 3`)
}

func TestProcessRejectsUnsupportedRequests(t *testing.T) {
	tests := []struct {
		name    string
		request *extprocv3.ProcessingRequest
		code    codes.Code
	}{
		{name: "missing stage", request: &extprocv3.ProcessingRequest{}, code: codes.InvalidArgument},
		{
			name: "full duplex request body",
			request: &extprocv3.ProcessingRequest{
				Request:        &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{}},
				ProtocolConfig: &extprocv3.ProtocolConfiguration{RequestBodyMode: modev3.ProcessingMode_FULL_DUPLEX_STREAMED},
			},
			code: codes.Unimplemented,
		},
		{
			name: "full duplex response body",
			request: &extprocv3.ProcessingRequest{
				Request:        &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{}},
				ProtocolConfig: &extprocv3.ProtocolConfiguration{ResponseBodyMode: modev3.ProcessingMode_FULL_DUPLEX_STREAMED},
			},
			code: codes.Unimplemented,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, metrics := startService(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, err := client.Process(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Send(test.request); err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Recv(); status.Code(err) != test.code {
				t.Fatalf("stream status = %v, want %v", err, test.code)
			}
			assertMetrics(t, metrics, `ext_proc_streams_total{code="`+test.code.String()+`"} 1`)
		})
	}
}

func startService(t *testing.T, configs ...Config) (extprocv3.ExternalProcessorClient, *observability.Metrics) {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	metrics := observability.NewMetrics()
	server := grpc.NewServer()
	var config Config
	if len(configs) != 0 {
		config = configs[0]
	}
	service := NewService(metrics, config)
	extprocv3.RegisterExternalProcessorServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	t.Cleanup(func() { _ = listener.Close() })
	connection, err := grpc.NewClient("passthrough:///ext-proc",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return extprocv3.NewExternalProcessorClient(connection), metrics
}

func assertMetrics(t *testing.T, metrics *observability.Metrics, lines ...string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range lines {
		if !strings.Contains(recorder.Body.String(), line+"\n") {
			t.Errorf("metrics missing %q", line)
		}
	}
}
