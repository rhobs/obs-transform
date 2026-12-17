package extproc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/protobuf/types/known/structpb"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/internal/pkg/prometheus"
	"obs-transform/pkg/api"
)

func TestProcessorSelectionAndMapping(t *testing.T) {
	var skipped, selected atomic.Int32
	declined := &stubProcessor{headers: func(context.Context, processor.Headers, *processor.Inputs) (processor.Request, processor.Result) {
		skipped.Add(1)
		return nil, processor.Result{}
	}}
	unexpected := &stubProcessor{headers: func(context.Context, processor.Headers, *processor.Inputs) (processor.Request, processor.Result) {
		t.Error("selected an unrelated processor")
		return nil, processor.Result{}
	}}
	chosen := &stubProcessor{}
	chosen.headers = func(_ context.Context, headers processor.Headers, attributes *processor.Inputs) (processor.Request, processor.Result) {
		selected.Add(1)
		want := processor.Headers{Method: "POST", Path: "/custom/request", ContentType: "application/custom", ContentEncoding: "identity", Buffered: true}
		if headers != want {
			t.Errorf("headers = %+v, want %+v", headers, want)
		}
		if !reflect.DeepEqual(attributes.Attributes, map[string]any{"requested_tenant": "prod-west", "scope": "payments", "ignored_number": float64(42)}) {
			t.Errorf("attributes = %v", attributes)
		}
		return chosen, processor.Result{Path: "/rewritten/request"}
	}
	chosen.body = func(_ context.Context, body []byte) processor.Result {
		if string(body) != "opaque body" {
			t.Errorf("body = %q", body)
		}
		return processor.Result{Body: []byte("rewritten body")}
	}
	config := processorConfig(declined, chosen, unexpected)
	config.Processors["other"] = []processor.Processor{unexpected}
	stream := processingStream(t, config)
	headers := requestHeaders(t)
	headers.GetRequestHeaders().Headers.Headers = append(headers.GetRequestHeaders().Headers.Headers,
		&corev3.HeaderValue{Key: "Content-Encoding", Value: "identity"})
	attributes(headers).Fields["ignored_number"] = structpb.NewNumberValue(42)
	response := exchange(t, stream, headers)
	mutations := response.GetRequestHeaders().GetResponse().GetHeaderMutation().GetSetHeaders()
	if len(mutations) != 1 || mutations[0].Header.Key != ":path" || string(mutations[0].Header.RawValue) != "/rewritten/request" {
		t.Fatalf("header mutations = %v", mutations)
	}
	for range 2 {
		response = exchange(t, stream, bodyRequest("opaque body"))
		common := response.GetRequestBody().GetResponse()
		if string(common.GetBodyMutation().GetBody()) != "rewritten body" {
			t.Fatalf("body response = %v", response)
		}
		length := common.GetHeaderMutation().GetSetHeaders()
		if len(length) != 1 || length[0].Header.Key != "content-length" || string(length[0].Header.RawValue) != strconv.Itoa(len("rewritten body")) {
			t.Fatalf("content length mutation = %v", length)
		}
	}
	if skipped.Load() != 1 || selected.Load() != 1 {
		t.Fatalf("processor calls: declined %d, selected %d", skipped.Load(), selected.Load())
	}
}

func TestProcessorHeaderMapping(t *testing.T) {
	for _, mode := range []modev3.ProcessingMode_BodySendMode{
		modev3.ProcessingMode_NONE, modev3.ProcessingMode_BUFFERED,
		modev3.ProcessingMode_BUFFERED_PARTIAL, modev3.ProcessingMode_STREAMED,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			selected := &stubProcessor{}
			selected.headers = func(_ context.Context, headers processor.Headers, _ *processor.Inputs) (processor.Request, processor.Result) {
				if headers.Buffered != (mode == modev3.ProcessingMode_BUFFERED) || !headers.EndOfStream {
					t.Errorf("headers = %+v", headers)
				}
				return selected, processor.Result{}
			}
			stream := processingStream(t, processorConfig(selected))
			request := requestHeaders(t)
			request.ProtocolConfig.RequestBodyMode = mode
			request.GetRequestHeaders().EndOfStream = true
			if response := exchange(t, stream, request); response.GetRequestHeaders() == nil {
				t.Fatal(response)
			}
		})
	}
}

func TestProcessorRejectionMapping(t *testing.T) {
	for _, stage := range []string{"headers", "body"} {
		t.Run(stage, func(t *testing.T) {
			selected := &stubProcessor{}
			selected.headers = func(context.Context, processor.Headers, *processor.Inputs) (processor.Request, processor.Result) {
				if stage == "headers" {
					return nil, processor.Reject(418, "processor rejected request")
				}
				return selected, processor.Result{}
			}
			selected.body = func(context.Context, []byte) processor.Result {
				return processor.Reject(418, "processor rejected request")
			}
			stream := processingStream(t, processorConfig(selected))
			response := exchange(t, stream, requestHeaders(t))
			if stage == "body" {
				if response.GetRequestHeaders() == nil {
					t.Fatal(response)
				}
				response = exchange(t, stream, bodyRequest("opaque"))
			}
			rejected := response.GetImmediateResponse()
			if rejected.GetStatus().GetCode() != 418 || string(rejected.GetBody()) != "processor rejected request\n" {
				t.Fatalf("rejection = %v", response)
			}
			if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
				t.Fatalf("rejected stream end = %v", err)
			}
		})
	}
}

func TestUnmatchedRequestsPassThrough(t *testing.T) {
	for _, scenario := range []string{"unknown tenant", "missing metadata", "non-string tenant", "unmatched processor"} {
		t.Run(scenario, func(t *testing.T) {
			var called atomic.Int32
			selected := &stubProcessor{headers: func(context.Context, processor.Headers, *processor.Inputs) (processor.Request, processor.Result) {
				called.Add(1)
				return nil, processor.Result{}
			}}
			stream := processingStream(t, processorConfig(selected))
			request := requestHeaders(t)
			switch scenario {
			case "unknown tenant":
				attributes(request).Fields["requested_tenant"] = structpb.NewStringValue("unknown")
			case "missing metadata":
				request.MetadataContext = nil
			case "non-string tenant":
				attributes(request).Fields["requested_tenant"] = structpb.NewNumberValue(1)
			}
			response := exchange(t, stream, request)
			if response.GetRequestHeaders() == nil || response.GetRequestHeaders().GetResponse().GetHeaderMutation() != nil {
				t.Fatal(response)
			}
			response = exchange(t, stream, bodyRequest("opaque body"))
			if response.GetRequestBody() == nil || response.GetRequestBody().GetResponse().GetBodyMutation() != nil {
				t.Fatal(response)
			}
			want := int32(0)
			if scenario == "unmatched processor" {
				want = 1
			}
			if called.Load() != want {
				t.Errorf("processor calls = %d, want %d", called.Load(), want)
			}
		})
	}
}

func TestProcessingObservability(t *testing.T) {
	for _, test := range []struct {
		name, method, match, source, outcome string
		status                               int
	}{
		{"GET", "GET", "true", "requested_tenant", "applied", 0},
		{"POST", "POST", "true", "requested_tenant", "applied", 0},
		{"nonmatch", "GET", "false", "requested_tenant", "not_matched", 0},
		{"missing attribute", "GET", "true", "absent", "attribute_error", 403},
		{"evaluation error", "GET", `attributes.absent == "all"`, "requested_tenant", "evaluation_error", 500},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(observability.NewLogger(&logs, slog.LevelInfo))
			t.Cleanup(func() { slog.SetDefault(logger) })
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(t.Context()) })
			selected, err := prometheus.NewProcessor(&api.PrometheusPolicy{Policies: []api.QueryPolicy{{Name: "scope", Match: test.match, Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=", FromAttribute: test.source}}}}})
			if err != nil {
				t.Fatal(err)
			}
			client, metrics := startService(t, processorConfig(selected))
			stream, err := client.Process(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			headers := requestHeaders(t)
			path := "/api/v1/query?query=private_metric"
			if test.method == "POST" {
				path = "/api/v1/query"
			}
			entries := headers.GetRequestHeaders().Headers.Headers
			entries[0].RawValue = []byte(test.method)
			entries[1].RawValue = []byte(path)
			entries[2].RawValue = []byte("application/x-www-form-urlencoded")
			response := exchange(t, stream, headers)
			if test.method == "POST" {
				response = exchange(t, stream, bodyRequest("query=private_metric"))
			}
			if got := int(response.GetImmediateResponse().GetStatus().GetCode()); got != test.status {
				t.Fatalf("HTTP status = %d, want %d", got, test.status)
			}
			if test.status == 0 {
				if err := stream.CloseSend(); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
				t.Fatalf("stream end = %v", err)
			}
			if test.status < 500 {
				if logs.Len() != 0 {
					t.Fatal("routine processing or a client rejection logged at info level")
				}
			} else {
				for _, want := range []string{"level=ERROR", "trace_id=", "tenant=prod-west", "status_code=500"} {
					if !strings.Contains(logs.String(), want) {
						t.Errorf("server error log missing %s", want)
					}
				}
			}
			if strings.Contains(logs.String(), "private_metric") {
				t.Fatal("query text reached logs")
			}
			assertMetrics(t, metrics, `ext_proc_policy_evaluations_total{outcome="`+test.outcome+`",policy="scope",tenant="prod-west"} 1`)
			var policySpan sdktrace.ReadOnlySpan
			for _, span := range recorder.Ended() {
				if span.Name() == "prometheus.policy.scope" {
					policySpan = span
				}
			}
			if policySpan == nil {
				t.Fatal("policy span is missing from the gRPC request trace")
			}
			traceID := policySpan.SpanContext().TraceID()
			for _, span := range recorder.Ended() {
				if span.SpanContext().TraceID() != traceID {
					t.Fatal("request stages or policies became disconnected traces")
				}
			}
			if test.outcome == "applied" {
				var after string
				for _, attr := range policySpan.Attributes() {
					if attr.Key == "promql.after" {
						after = attr.Value.AsString()
					}
				}
				if after != `private_metric{tenant="prod-west"}` {
					t.Fatal("policy trace omitted the rewritten query")
				}
			}
		})
	}
}

type stubProcessor struct {
	headers func(context.Context, processor.Headers, *processor.Inputs) (processor.Request, processor.Result)
	body    func(context.Context, []byte) processor.Result
}

func (s *stubProcessor) ProcessHeaders(ctx context.Context, headers processor.Headers, attributes *processor.Inputs) (processor.Request, processor.Result) {
	return s.headers(ctx, headers, attributes)
}

func (s *stubProcessor) ProcessBody(ctx context.Context, body []byte) processor.Result {
	return s.body(ctx, body)
}

func processorConfig(processors ...processor.Processor) Config {
	return Config{
		Attributes: api.AttributesSource{Namespace: "test.identity", Key: api.KeyPath{"context", "attributes"}, Tenant: "requested_tenant"},
		Processors: map[string][]processor.Processor{"prod-west": processors},
	}
}

func processingStream(t *testing.T, config Config) extprocv3.ExternalProcessor_ProcessClient {
	t.Helper()
	client, _ := startService(t, config)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	stream, err := client.Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func requestHeaders(t *testing.T) *extprocv3.ProcessingRequest {
	t.Helper()
	metadata, err := structpb.NewStruct(map[string]any{"context": map[string]any{"attributes": map[string]any{"requested_tenant": "prod-west", "scope": "payments"}}})
	if err != nil {
		t.Fatal(err)
	}
	return &extprocv3.ProcessingRequest{
		MetadataContext: &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"test.identity": metadata}},
		ProtocolConfig:  &extprocv3.ProtocolConfiguration{RequestBodyMode: modev3.ProcessingMode_BUFFERED},
		Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{
			{Key: ":method", RawValue: []byte("POST")}, {Key: ":path", RawValue: []byte("/custom/request")}, {Key: "content-type", RawValue: []byte("application/custom")},
		}}}},
	}
}

func bodyRequest(body string) *extprocv3.ProcessingRequest {
	return &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{Body: []byte(body), EndOfStream: true}}}
}

func attributes(request *extprocv3.ProcessingRequest) *structpb.Struct {
	return request.MetadataContext.FilterMetadata["test.identity"].Fields["context"].GetStructValue().Fields["attributes"].GetStructValue()
}

func exchange(t *testing.T, stream extprocv3.ExternalProcessor_ProcessClient, request *extprocv3.ProcessingRequest) *extprocv3.ProcessingResponse {
	t.Helper()
	if err := stream.Send(request); err != nil {
		t.Fatal(err)
	}
	response, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return response
}
