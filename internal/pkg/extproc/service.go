package extproc

import (
	"context"
	"errors"
	"io"
	"time"

	modev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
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
func (s *Service) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	var state processing
	err := s.processStream(stream, &state)
	ctx := observability.WithRequest(stream.Context(), s.metrics, state.tenant)
	logStream(ctx, err)
	return err
}

func (s *Service) processStream(stream extprocv3.ExternalProcessor_ProcessServer, state *processing) error {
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
		if request.GetObservabilityMode() {
			continue
		}
		response = s.processMessage(stream.Context(), stage, request, response, state)
		if err := stream.Send(response); err != nil {
			return err
		}
		if response.GetImmediateResponse() != nil {
			return nil
		}
	}
}

func (s *Service) processMessage(ctx context.Context, stage string, request *extprocv3.ProcessingRequest, response *extprocv3.ProcessingResponse, state *processing) *extprocv3.ProcessingResponse {
	ctx, span := otel.Tracer("obs-transform/internal/pkg/extproc").Start(ctx, "ext_proc."+stage)
	defer span.End()

	started := time.Now()
	if len(s.config.Processors) != 0 {
		response = state.apply(ctx, request, response, s.config, s.metrics)
	}
	elapsed := time.Since(started)
	ctx = observability.WithRequest(ctx, s.metrics, state.tenant)
	recordMessage(ctx, span, stage, response, state.request != nil, elapsed)
	return response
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
