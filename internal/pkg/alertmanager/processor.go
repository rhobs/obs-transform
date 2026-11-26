package alertmanager

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

const maxBodyBytes = 1 << 20

// Processor applies one tenant's Alertmanager policy.
type Processor struct {
	policy *api.AlertmanagerPolicy
	client *SilenceClient
}

func (p *Processor) ProcessHeaders(ctx context.Context, headers processor.Headers, attributes *processor.Inputs) (processor.Request, processor.Result) {
	target, err := url.ParseRequestURI(headers.Path)
	if err != nil || target.IsAbs() || target.Host != "" {
		return nil, processor.Result{}
	}
	operation, apiPath := matchPath(headers.Method, target.Path, p.policy.PathPrefixes)
	if operation == None {
		return nil, processor.Result{}
	}
	labels, err := resolveLabels(p.policy, attributes)
	if err != nil {
		return nil, processor.Reject(http.StatusForbidden, "Invalid processing attributes")
	}
	request := &request{operation: operation, labels: labels, client: p.client}
	switch operation {
	case SilenceResource:
		id := strings.TrimPrefix(apiPath, "/api/v2/silence/")
		return request, request.checkOwnership(ctx, id)
	case Filters:
		_, span := otel.Tracer("obs_ext_proc/internal/pkg/alertmanager").Start(ctx, "alertmanager.enforce_filters")
		defer span.End()
		path, err := FilterPath(target, labels)
		if err != nil {
			span.SetStatus(codes.Error, "invalid filters")
			return request, processor.Reject(http.StatusBadRequest, "Invalid Alertmanager filters")
		}
		span.SetAttributes(attribute.Int("alertmanager.enforced_labels", len(labels)))
		return request, processor.Result{Path: path}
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
	labels    []Label
	client    *SilenceClient
	wroteBody bool
}

func (r *request) ProcessBody(ctx context.Context, body []byte) (result processor.Result) {
	if r.operation != Alerts && r.operation != Silence {
		return processor.Result{}
	}
	name := "alertmanager.enforce_alert_labels"
	if r.operation == Silence {
		name = "alertmanager.enforce_silence_matchers"
	}
	ctx, span := otel.Tracer("obs_ext_proc/internal/pkg/alertmanager").Start(ctx, name,
		trace.WithAttributes(attribute.Int("alertmanager.enforced_labels", len(r.labels))))
	defer func() {
		if result.Rejection != nil {
			span.SetStatus(codes.Error, result.Rejection.Message)
			span.SetAttributes(attribute.Int("http.response.status_code", result.Rejection.StatusCode))
		}
		span.End()
	}()
	if r.wroteBody {
		return processor.Reject(http.StatusBadRequest, "Expected one buffered request body")
	}
	r.wroteBody = true
	if len(body) > maxBodyBytes {
		return processor.Reject(http.StatusRequestEntityTooLarge, "Request body exceeds 1 MiB")
	}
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
	mutated, err := Body(r.operation, body, r.labels)
	if err != nil {
		return processor.Reject(http.StatusBadRequest, "Invalid Alertmanager JSON body")
	}
	if len(mutated) > maxBodyBytes {
		return processor.Reject(http.StatusRequestEntityTooLarge, "Transformed body exceeds 1 MiB")
	}
	return processor.Result{Body: mutated}
}

func (r *request) checkOwnership(ctx context.Context, id string) processor.Result {
	ctx, span := otel.Tracer("obs_ext_proc/internal/pkg/alertmanager").Start(ctx, "alertmanager.check_silence_ownership")
	defer span.End()
	err := r.client.Check(ctx, id, r.labels)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetAttributes(attribute.Bool("alertmanager.ownership_verified", true))
	}
	switch {
	case err == nil:
		return processor.Result{}
	case errors.Is(err, ErrForeignSilence), errors.Is(err, ErrSilenceNotFound):
		return processor.Reject(http.StatusNotFound, "Silence not found")
	case errors.Is(err, ErrInvalidSilenceID):
		return processor.Reject(http.StatusBadRequest, "Invalid silence ID")
	case errors.Is(err, ErrLookupTimeout):
		return processor.Reject(http.StatusGatewayTimeout, "Silence lookup timed out")
	default:
		return processor.Reject(http.StatusBadGateway, "Silence lookup failed")
	}
}

func resolveLabels(policy *api.AlertmanagerPolicy, attributes *processor.Inputs) ([]Label, error) {
	resolved := make([]Label, 0, len(policy.Labels))
	for _, binding := range policy.Labels {
		var value string
		if binding.Value != nil {
			value = *binding.Value
		} else {
			value, _ = attributes.Attribute(binding.FromAttribute)
		}
		if value == "" || !utf8.ValidString(value) {
			return nil, errors.New("label value must be a nonempty UTF-8 string")
		}
		resolved = append(resolved, Label{Name: binding.Name, Value: value})
	}
	return resolved, nil
}
