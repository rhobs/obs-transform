package extproc

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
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
