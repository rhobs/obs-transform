package processor

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/observability"
)

var ErrSelector = errors.New("invalid discovery selector")

// Discovery applies matcher policies to native label and series selectors.
type Discovery struct {
	APIPath, LabelParameter string
	PostLabels              bool
	Policies                []Policy
	ParseSelector           func(string) ([]*labels.Matcher, error)
	FormatSelector          func([]*labels.Matcher) string
}

type selectorEndpoint struct {
	parameter string
	required  bool
}

func (d Discovery) endpoint(method, path string, prefixes []string) (selectorEndpoint, bool) {
	if method != "GET" && method != "POST" {
		return selectorEndpoint{}, false
	}
	if prefixes == nil {
		prefixes = []string{""}
	}
	for _, prefix := range prefixes {
		candidate, ok := strings.CutPrefix(path, prefix+d.APIPath)
		if !ok {
			continue
		}
		if candidate == "/series" {
			return selectorEndpoint{parameter: "match[]", required: true}, true
		}
		if candidate == "/labels" && (method == "GET" || d.PostLabels) {
			return selectorEndpoint{parameter: d.LabelParameter}, true
		}
		if method == "GET" {
			name, ok := strings.CutPrefix(candidate, "/label/")
			if !ok {
				continue
			}
			name, ok = strings.CutSuffix(name, "/values")
			if ok && name != "" && !strings.Contains(name, "/") {
				return selectorEndpoint{parameter: d.LabelParameter}, true
			}
		}
	}
	return selectorEndpoint{}, false
}

func (d Discovery) ProcessHeaders(ctx context.Context, headers Headers, inputs *Inputs, prefixes []string) (Request, Result) {
	target, err := url.ParseRequestURI(headers.Path)
	if err != nil || target.IsAbs() || target.Host != "" {
		return nil, Result{}
	}
	endpoint, ok := d.endpoint(headers.Method, target.Path, prefixes)
	if !ok {
		return nil, Result{}
	}
	r := &discoveryRequest{discovery: d, endpoint: endpoint, target: target, inputs: inputs}
	parameters, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return r, Reject(http.StatusBadRequest, "Invalid query parameters")
	}
	if headers.Method == "GET" {
		return r, r.transform(ctx, parameters, nil)
	}
	if !headers.Buffered {
		return r, Reject(http.StatusInternalServerError, "Discovery POST requests require BUFFERED request bodies")
	}
	if headers.ContentEncoding != "" && !strings.EqualFold(headers.ContentEncoding, "identity") {
		return r, Reject(http.StatusUnsupportedMediaType, "Encoded request bodies are not supported")
	}
	if headers.ContentType != "" {
		mediaType, _, err := mime.ParseMediaType(headers.ContentType)
		if err != nil || mediaType != "application/x-www-form-urlencoded" {
			return r, Reject(http.StatusUnsupportedMediaType, "Expected application/x-www-form-urlencoded")
		}
	} else if !headers.EndOfStream {
		return r, Reject(http.StatusUnsupportedMediaType, "Expected application/x-www-form-urlencoded")
	}
	if headers.EndOfStream {
		return r, r.transform(ctx, parameters, nil)
	}
	r.urlParameters = parameters
	return r, Result{}
}

type discoveryRequest struct {
	discovery     Discovery
	endpoint      selectorEndpoint
	target        *url.URL
	inputs        *Inputs
	urlParameters url.Values
	wroteBody     bool
	rawBody       string
}

func (r *discoveryRequest) ProcessBody(ctx context.Context, body []byte) Result {
	if r.urlParameters == nil {
		return Result{}
	}
	if r.wroteBody {
		return Reject(http.StatusBadRequest, "Expected one buffered request body")
	}
	r.wroteBody = true
	if !utf8.Valid(body) {
		return Reject(http.StatusBadRequest, "Invalid form body")
	}
	parameters, err := url.ParseQuery(string(body))
	if err != nil {
		return Reject(http.StatusBadRequest, "Invalid form body")
	}
	r.rawBody = string(body)
	return r.transform(ctx, r.urlParameters, parameters)
}

func (r *discoveryRequest) transform(ctx context.Context, query, form url.Values) Result {
	key := r.endpoint.parameter
	urlValues, formValues := query[key], form[key]
	values := append(append([]string(nil), urlValues...), formValues...)
	updated, err := r.discovery.rewrite(ctx, values, r.endpoint, r.inputs)
	switch {
	case errors.Is(err, ErrSelector):
		return Reject(http.StatusBadRequest, "Invalid discovery selectors")
	case errors.Is(err, ErrAttributes), errors.Is(err, ErrJWT):
		return Reject(http.StatusForbidden, "Invalid processing attributes")
	case err != nil:
		return Reject(http.StatusInternalServerError, "Discovery policy processing failed")
	}
	if slices.Equal(values, updated) {
		return Result{}
	}
	urlCount := len(urlValues)
	if len(values) == 0 && !r.wroteBody {
		urlCount = len(updated)
	}
	result := Result{}
	if !slices.Equal(urlValues, updated[:urlCount]) {
		copy := *r.target
		copy.RawQuery = replaceParameters(copy.RawQuery, key, updated[:urlCount])
		result.Path = copy.RequestURI()
	}
	if !slices.Equal(formValues, updated[urlCount:]) {
		result.Body = []byte(replaceParameters(r.rawBody, key, updated[urlCount:]))
	}
	return result
}

func (d Discovery) rewrite(ctx context.Context, values []string, endpoint selectorEndpoint, inputs *Inputs) ([]string, error) {
	if endpoint.required && len(values) == 0 || endpoint.parameter == "query" && len(values) > 1 {
		return nil, ErrSelector
	}
	selectors := make([][]*labels.Matcher, max(1, len(values)))
	for i, value := range values {
		if value == "" && endpoint.parameter == "query" {
			continue
		}
		if !utf8.ValidString(value) {
			return nil, ErrSelector
		}
		var err error
		selectors[i], err = d.ParseSelector(value)
		if err != nil {
			return nil, ErrSelector
		}
	}
	changed := false
	for _, policy := range d.Policies {
		started := time.Now()
		result, err := policy.Evaluate(ctx, inputs)
		observability.ObservePolicy(ctx, policy.Name, result.Outcome, time.Since(started))
		if err != nil {
			return nil, err
		}
		if result.Outcome == "applied" {
			for i, current := range selectors {
				selectors[i] = MergeMatchers(current, result.Matchers, policy.Mode)
			}
			changed = true
		}
	}
	if !changed {
		return values, nil
	}
	updated := make([]string, len(selectors))
	for i, matchers := range selectors {
		updated[i] = d.FormatSelector(matchers)
		if _, err := d.ParseSelector(updated[i]); err != nil {
			return nil, ErrSelector
		}
	}
	return updated, nil
}

// replaceParameters preserves the raw keys and unrelated parameter bytes.
func replaceParameters(raw, name string, values []string) string {
	var parts []string
	if raw != "" {
		parts = strings.Split(raw, "&")
	}
	index := 0
	for i, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		if decoded, _ := url.QueryUnescape(key); decoded == name {
			parts[i] = key + "=" + url.QueryEscape(values[index])
			index++
		}
	}
	for _, value := range values[index:] {
		parts = append(parts, url.QueryEscape(name)+"="+url.QueryEscape(value))
	}
	return strings.Join(parts, "&")
}
