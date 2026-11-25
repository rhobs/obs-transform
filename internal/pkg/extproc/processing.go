package extproc

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

type processing struct {
	started bool
	request processor.Request
	tenant  string
}

func (p *processing) apply(ctx context.Context, request *extprocv3.ProcessingRequest, response *extprocv3.ProcessingResponse, config Config) *extprocv3.ProcessingResponse {
	if headers := request.GetRequestHeaders(); headers != nil {
		if p.started {
			return immediate(http.StatusBadRequest, "Repeated request headers")
		}
		p.started = true
		tenant, attributes := resolveTenant(config.Attributes, request.GetMetadataContext())
		if _, configured := config.Processors[tenant]; configured {
			p.tenant = tenant
			trace.SpanFromContext(ctx).SetAttributes(attribute.String("tenant.name", tenant))
		}
		input := processor.Headers{
			Method: header(headers, ":method"), Path: header(headers, ":path"),
			ContentType: header(headers, "content-type"), ContentEncoding: header(headers, "content-encoding"),
			Buffered:    request.GetProtocolConfig().GetRequestBodyMode() == modev3.ProcessingMode_BUFFERED,
			EndOfStream: headers.EndOfStream,
		}
		for _, selected := range config.Processors[tenant] {
			var result processor.Result
			p.request, result = selected.ProcessHeaders(ctx, input, attributes)
			if p.request != nil || result.Rejection != nil {
				return mapResult(response, result)
			}
		}
	}
	if body := request.GetRequestBody(); body != nil {
		if p.tenant != "" {
			trace.SpanFromContext(ctx).SetAttributes(attribute.String("tenant.name", p.tenant))
		}
		if !p.started {
			return immediate(http.StatusBadRequest, "Request headers are required")
		}
		if p.request != nil {
			return mapResult(response, p.request.ProcessBody(ctx, body.Body))
		}
	}
	return response
}

func mapResult(response *extprocv3.ProcessingResponse, result processor.Result) *extprocv3.ProcessingResponse {
	if rejected := result.Rejection; rejected != nil {
		return immediate(rejected.StatusCode, rejected.Message)
	}
	if headers := response.GetRequestHeaders(); headers != nil && result.Path != "" {
		headers.Response.HeaderMutation = setHeader(":path", result.Path)
	}
	if body := response.GetRequestBody(); body != nil && result.Body != nil {
		body.Response.BodyMutation = &extprocv3.BodyMutation{Mutation: &extprocv3.BodyMutation_Body{Body: result.Body}}
		body.Response.HeaderMutation = setHeader("content-length", strconv.Itoa(len(result.Body)))
	}
	return response
}

func resolveTenant(source api.AttributesSource, metadata *corev3.Metadata) (string, map[string]string) {
	attributes := metadata.GetFilterMetadata()[source.Namespace]
	for _, field := range source.Key {
		attributes = attributes.GetFields()[field].GetStructValue()
	}
	values := make(map[string]string)
	for key, value := range attributes.GetFields() {
		if raw, ok := value.GetKind().(*structpb.Value_StringValue); ok {
			values[key] = raw.StringValue
		}
	}
	return values[source.Tenant], values
}

func header(headers *extprocv3.HttpHeaders, name string) string {
	for _, entry := range headers.GetHeaders().GetHeaders() {
		if strings.EqualFold(entry.Key, name) {
			if entry.RawValue != nil {
				return string(entry.RawValue)
			}
			return entry.Value
		}
	}
	return ""
}

func setHeader(name, value string) *extprocv3.HeaderMutation {
	return &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{{
		Header:       &corev3.HeaderValue{Key: name, RawValue: []byte(value)},
		AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
	}}}
}

func immediate(code int, message string) *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{
		ImmediateResponse: &extprocv3.ImmediateResponse{
			Status: &typev3.HttpStatus{Code: typev3.StatusCode(code)},
			Body:   []byte(message + "\n"), Details: "obs_ext_proc_rejected",
		},
	}}
}
