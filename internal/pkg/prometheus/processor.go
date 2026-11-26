package prometheus

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"obs_ext_proc/internal/pkg/expression"
	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

const maxBodyBytes = 1 << 20

type Processor struct {
	prefixes []string
	policies []policy
}

func NewProcessor(config *api.PrometheusPolicy) (*Processor, error) {
	if config == nil {
		return nil, errors.New("prometheus policy is required")
	}
	if err := config.Valid(); err != nil {
		return nil, err
	}
	p := &Processor{prefixes: append([]string(nil), config.PathPrefixes...)}
	for _, step := range config.Policies {
		program, err := expression.Compile(step.Match)
		if err != nil {
			return nil, err
		}
		mode := step.Mode
		if mode == "" {
			mode = "append"
		}
		p.policies = append(p.policies, policy{step.Name, mode, program, append([]api.MatcherBinding(nil), step.Matchers...)})
	}
	return p, nil
}

func (p *Processor) matches(method, path string) bool {
	if method != "GET" && method != "POST" {
		return false
	}
	prefixes := p.prefixes
	if prefixes == nil {
		prefixes = []string{""}
	}
	for _, prefix := range prefixes {
		if candidate, ok := strings.CutPrefix(path, prefix); ok && (candidate == "/api/v1/query" || candidate == "/api/v1/query_range") {
			return true
		}
	}
	return false
}

func (p *Processor) ProcessHeaders(ctx context.Context, headers processor.Headers, inputs *processor.Inputs) (processor.Request, processor.Result) {
	target, err := url.ParseRequestURI(headers.Path)
	if err != nil || target.IsAbs() || target.Host != "" || !p.matches(headers.Method, target.Path) {
		return nil, processor.Result{}
	}
	r := &request{processor: p, target: target, inputs: inputs}
	parameters, err := url.ParseQuery(target.RawQuery)
	if err != nil || len(parameters["query"]) > 1 {
		return r, processor.Reject(http.StatusBadRequest, "Invalid query parameters")
	}
	if headers.Method == "GET" {
		return r, r.transform(ctx, parameters, nil)
	}
	if !headers.Buffered {
		return r, processor.Reject(http.StatusInternalServerError, "Prometheus POST requests require BUFFERED request bodies")
	}
	if encoding := headers.ContentEncoding; encoding != "" && !strings.EqualFold(encoding, "identity") {
		return r, processor.Reject(http.StatusUnsupportedMediaType, "Encoded request bodies are not supported")
	}
	if headers.ContentType != "" {
		mediaType, _, err := mime.ParseMediaType(headers.ContentType)
		if err != nil || mediaType != "application/x-www-form-urlencoded" {
			return r, processor.Reject(http.StatusUnsupportedMediaType, "Expected application/x-www-form-urlencoded")
		}
	} else if !headers.EndOfStream {
		return r, processor.Reject(http.StatusUnsupportedMediaType, "Expected application/x-www-form-urlencoded")
	}
	if headers.EndOfStream {
		return r, r.transform(ctx, parameters, nil)
	}
	r.urlParameters = parameters
	return r, processor.Result{}
}

type request struct {
	processor     *Processor
	target        *url.URL
	inputs        *processor.Inputs
	urlParameters url.Values
	wroteBody     bool
	rawBody       string
}

func (r *request) ProcessBody(ctx context.Context, body []byte) processor.Result {
	if r.urlParameters == nil {
		return processor.Result{}
	}
	if r.wroteBody {
		return processor.Reject(http.StatusBadRequest, "Expected one buffered request body")
	}
	r.wroteBody = true
	if len(body) > maxBodyBytes {
		return processor.Reject(http.StatusRequestEntityTooLarge, "Request body exceeds 1 MiB")
	}
	if !utf8.Valid(body) {
		return processor.Reject(http.StatusBadRequest, "Invalid form body")
	}
	parameters, err := url.ParseQuery(string(body))
	if err != nil {
		return processor.Reject(http.StatusBadRequest, "Invalid form body")
	}
	r.rawBody = string(body)
	return r.transform(ctx, r.urlParameters, parameters)
}

func (r *request) transform(ctx context.Context, query, form url.Values) processor.Result {
	if len(query["query"])+len(form["query"]) != 1 {
		return processor.Reject(http.StatusBadRequest, "Expected exactly one nonempty query parameter")
	}
	parameters := query
	if len(form["query"]) != 0 {
		parameters = form
	}
	original := parameters.Get("query")
	if strings.TrimSpace(original) == "" {
		return processor.Reject(http.StatusBadRequest, "Expected exactly one nonempty query parameter")
	}
	updated, err := r.processor.rewrite(ctx, original, r.inputs)
	switch {
	case errors.Is(err, errQuery):
		return processor.Reject(http.StatusBadRequest, "Invalid Prometheus query")
	case errors.Is(err, errAttributes), errors.Is(err, errJWT):
		return processor.Reject(http.StatusForbidden, "Invalid processing attributes")
	case err != nil:
		return processor.Reject(http.StatusInternalServerError, "Query policy processing failed")
	}
	if original == updated {
		return processor.Result{}
	}
	if len(form["query"]) != 0 {
		body := []byte(replaceParameter(r.rawBody, updated))
		if len(body) > maxBodyBytes {
			return processor.Reject(http.StatusRequestEntityTooLarge, "Transformed body exceeds 1 MiB")
		}
		return processor.Result{Body: body}
	}
	copy := *r.target
	copy.RawQuery = replaceParameter(copy.RawQuery, updated)
	return processor.Result{Path: copy.RequestURI()}
}

// replaceParameter preserves every unrelated URL parameter byte for byte.
func replaceParameter(raw, query string) string {
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		if name, _ := url.QueryUnescape(key); name == "query" {
			parts[i] = key + "=" + url.QueryEscape(query)
		}
	}
	return strings.Join(parts, "&")
}
