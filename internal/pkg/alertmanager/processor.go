package alertmanager

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/prometheus/model/labels"
	"go.opentelemetry.io/otel"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
)

// Processor applies one tenant's Alertmanager policy.
type Processor struct {
	prefixes []string
	policies []processor.Policy
	client   *SilenceClient
}

func (p *Processor) ProcessHeaders(ctx context.Context, headers processor.Headers, attributes *processor.Inputs) (processor.Request, processor.Result) {
	target, err := url.ParseRequestURI(headers.Path)
	if err != nil || target.IsAbs() || target.Host != "" {
		return nil, processor.Result{}
	}
	operation, apiPath := matchPath(headers.Method, target.Path, p.prefixes)
	if operation == None {
		return nil, processor.Result{}
	}
	request := &request{operation: operation, client: p.client}
	for _, policy := range p.policies {
		started := time.Now()
		result, err := policy.Evaluate(ctx, attributes)
		observability.ObservePolicy(ctx, policy.Name, result.Outcome, time.Since(started))
		switch {
		case errors.Is(err, processor.ErrAttributes), errors.Is(err, processor.ErrJWT):
			return request, processor.Reject(http.StatusForbidden, "Invalid processing attributes")
		case err != nil:
			return request, processor.Reject(http.StatusInternalServerError, "Request policy processing failed")
		}
		if result.Outcome == "applied" {
			request.policies = append(request.policies, transformation{policy.Mode, result.Matchers})
		}
	}
	if len(request.policies) == 0 {
		return request, processor.Result{}
	}
	request.scope = applyPolicies(nil, request.policies)
	switch operation {
	case SilenceResource:
		id := strings.TrimPrefix(apiPath, "/api/v2/silence/")
		return request, request.checkOwnership(ctx, id)
	case Filters:
		return request, request.processFilters(ctx, target)
	default:
		if !headers.Buffered {
			return request, processor.Reject(http.StatusInternalServerError, "Alertmanager writes require BUFFERED request bodies")
		}
		contentType, _, err := mime.ParseMediaType(headers.ContentType)
		if err != nil || contentType != "application/json" {
			return request, processor.Reject(http.StatusUnsupportedMediaType, "Expected application/json")
		}
		if encoding := headers.ContentEncoding; encoding != "" && !strings.EqualFold(encoding, "identity") {
			return request, processor.Reject(http.StatusUnsupportedMediaType, "Encoded request bodies are not supported")
		}
		if headers.EndOfStream {
			return request, processor.Reject(http.StatusBadRequest, "Expected a JSON request body")
		}
		return request, processor.Result{}
	}
}

type request struct {
	operation Operation
	policies  []transformation
	scope     []*labels.Matcher
	client    *SilenceClient
	wroteBody bool
}

func (r *request) processFilters(ctx context.Context, target *url.URL) processor.Result {
	const operation = "alertmanager.enforce_filters"
	ctx, span := otel.Tracer(tracerName).Start(ctx, operation)
	defer span.End()

	path, err := FilterPath(target, r.policies)
	result := processor.Result{Path: path}
	if err != nil {
		result = processor.Reject(http.StatusBadRequest, "Invalid Alertmanager filters")
	}
	recordMutation(ctx, span, operation, result, len(r.scope))
	return result
}

func (r *request) ProcessBody(ctx context.Context, body []byte) processor.Result {
	if len(r.policies) == 0 {
		return processor.Result{}
	}
	var operation string
	switch r.operation {
	case Alerts:
		operation = "alertmanager.enforce_alert_labels"
	case Silence:
		operation = "alertmanager.enforce_silence_matchers"
	default:
		return processor.Result{}
	}
	ctx, span := otel.Tracer(tracerName).Start(ctx, operation)
	defer span.End()

	result := r.processBody(ctx, body)
	recordMutation(ctx, span, operation, result, len(r.scope))
	return result
}

func (r *request) processBody(ctx context.Context, body []byte) processor.Result {
	if r.wroteBody {
		return processor.Reject(http.StatusBadRequest, "Expected one buffered request body")
	}
	r.wroteBody = true
	if !utf8.Valid(body) {
		return processor.Reject(http.StatusBadRequest, "Invalid JSON request body")
	}
	if r.operation == Silence {
		id, err := SilenceID(body)
		if err != nil {
			return processor.Reject(http.StatusBadRequest, "Invalid Alertmanager silence")
		}
		if id != "" {
			if result := r.checkOwnership(ctx, id); result.Rejection != nil {
				return result
			}
		}
	}
	mutated, err := Body(r.operation, body, r.policies)
	if errors.Is(err, errAlertMatchers) {
		return processor.Reject(http.StatusBadRequest, err.Error())
	}
	if err != nil {
		return processor.Reject(http.StatusBadRequest, "Invalid Alertmanager JSON body")
	}
	return processor.Result{Body: mutated}
}

func (r *request) checkOwnership(ctx context.Context, id string) processor.Result {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "alertmanager.check_silence_ownership")
	defer span.End()

	started := time.Now()
	err := r.client.Check(ctx, id, r.scope)
	elapsed := time.Since(started)
	outcome, result := ownershipResult(err)

	recordLookup(ctx, span, outcome, result, len(r.scope), elapsed)
	return result
}

func ownershipResult(err error) (string, processor.Result) {
	switch {
	case err == nil:
		return "owned", processor.Result{}
	case errors.Is(err, ErrForeignSilence):
		return "foreign", processor.Reject(http.StatusNotFound, "Silence not found")
	case errors.Is(err, ErrSilenceNotFound):
		return "not_found", processor.Reject(http.StatusNotFound, "Silence not found")
	case errors.Is(err, ErrInvalidSilenceID):
		return "invalid_id", processor.Reject(http.StatusBadRequest, "Invalid silence ID")
	case errors.Is(err, ErrLookupTimeout):
		return "timeout", processor.Reject(http.StatusGatewayTimeout, "Silence lookup timed out")
	default:
		return "error", processor.Reject(http.StatusBadGateway, "Silence lookup failed")
	}
}
