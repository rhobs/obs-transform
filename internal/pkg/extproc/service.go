package extproc

import (
	"errors"
	"io"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"

	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"obs_ext_proc/internal/pkg/observability"
	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

// Service implements Envoy's v3 external processing protocol.
type Service struct {
	extprocv3.UnimplementedExternalProcessorServer
	metrics *observability.Metrics
	config  Config
}

// Config supplies tenant processors and the metadata source used to select them.
type Config struct {
	Attributes api.AttributesSource
	JWT        *api.JWTSource
	Processors map[string][]processor.Processor
}

func NewService(metrics *observability.Metrics, config Config) *Service {
	return &Service{metrics: metrics, config: config}
}

// Process applies tenant policies while preserving per-stream state.
func (s *Service) Process(stream extprocv3.ExternalProcessor_ProcessServer) (result error) {
	defer func() {
		code := status.Code(result).String()
		s.metrics.ObserveStream(code)
		slog.DebugContext(stream.Context(), "processing stream closed", "code", code)
	}()

	var state processing
	for {
		request, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		protocol := request.GetProtocolConfig()
		if protocol.GetRequestBodyMode() == modev3.ProcessingMode_FULL_DUPLEX_STREAMED ||
			protocol.GetResponseBodyMode() == modev3.ProcessingMode_FULL_DUPLEX_STREAMED {
			return status.Error(codes.Unimplemented, "FULL_DUPLEX_STREAMED body mode is not supported")
		}

		response, stage, err := passThrough(request)
		if err != nil {
			return err
		}
		s.metrics.ObserveMessage(stage)
		if request.GetObservabilityMode() {
			continue
		}
		if len(s.config.Processors) != 0 {
			ctx, span := otel.Tracer("obs_ext_proc/internal/pkg/extproc").Start(stream.Context(), "ext_proc."+stage)
			response = state.apply(ctx, request, response, s.config)
			outcome := "pass_through"
			if immediate := response.GetImmediateResponse(); immediate != nil {
				outcome = "rejected"
				span.SetAttributes(attribute.Int("http.response.status_code", int(immediate.GetStatus().GetCode())))
				span.SetStatus(otelcodes.Error, strings.TrimSpace(string(immediate.Body)))
			} else if response.GetRequestHeaders().GetResponse().GetHeaderMutation() != nil {
				outcome = "headers_mutated"
			} else if response.GetRequestBody().GetResponse().GetBodyMutation() != nil {
				outcome = "body_mutated"
			} else if state.request != nil {
				outcome = "matched"
			}
			span.SetAttributes(attribute.String("ext_proc.outcome", outcome))
			span.End()
		}
		if err := stream.Send(response); err != nil {
			return err
		}
		if response.GetImmediateResponse() != nil {
			return nil
		}
	}
}

func passThrough(request *extprocv3.ProcessingRequest) (*extprocv3.ProcessingResponse, string, error) {
	common := &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
	switch {
	case request.GetRequestHeaders() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_RequestHeaders{
				RequestHeaders: &extprocv3.HeadersResponse{Response: common},
			},
		}, "request_headers", nil
	case request.GetResponseHeaders() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_ResponseHeaders{
				ResponseHeaders: &extprocv3.HeadersResponse{Response: common},
			},
		}, "response_headers", nil
	case request.GetRequestBody() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_RequestBody{
				RequestBody: &extprocv3.BodyResponse{Response: common},
			},
		}, "request_body", nil
	case request.GetResponseBody() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_ResponseBody{
				ResponseBody: &extprocv3.BodyResponse{Response: common},
			},
		}, "response_body", nil
	case request.GetRequestTrailers() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_RequestTrailers{
				RequestTrailers: &extprocv3.TrailersResponse{},
			},
		}, "request_trailers", nil
	case request.GetResponseTrailers() != nil:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_ResponseTrailers{
				ResponseTrailers: &extprocv3.TrailersResponse{},
			},
		}, "response_trailers", nil
	default:
		return nil, "", status.Error(codes.InvalidArgument, "processing request must contain a headers, body, or trailers message")
	}
}
