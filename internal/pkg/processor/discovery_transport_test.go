package processor_test

import (
	"net/url"
	"strings"
	"testing"

	"obs-transform/internal/pkg/processor"
)

func TestDiscoveryRequestValidation(t *testing.T) {
	for _, backend := range discoveryBackends {
		for _, test := range []struct {
			name, path, body, contentType, encoding string
			end, unbuffered                         bool
			status                                  int
		}{
			{name: "bad URL escape", path: "?match%5B%5D=%ZZ", status: 400},
			{name: "bad form escape", body: "match%5B%5D=%ZZ", status: 400},
			{name: "invalid body UTF8", body: "match%5B%5D=\xff", status: 400},
			{name: "invalid last selector", path: "?match%5B%5D=" + url.QueryEscape(backend.selector), body: "match%5B%5D=invalid+selector", status: 400},
			{name: "JSON", contentType: "application/json", status: 415},
			{name: "missing media type", contentType: "omit", status: 415},
			{name: "encoding", encoding: "gzip", status: 415},
			{name: "unbuffered", unbuffered: true, status: 500},
			{name: "bodyless series", end: true, status: 400},
		} {
			t.Run(backend.name+"/"+test.name, func(t *testing.T) {
				p := discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "replace", "=", "west"))
				contentType := test.contentType
				if contentType == "" {
					contentType = "application/x-www-form-urlencoded"
				} else if contentType == "omit" {
					contentType = ""
				}
				r, result := p.ProcessHeaders(t.Context(), processor.Headers{
					Method: "POST", Path: backend.base + "/series" + test.path,
					ContentType: contentType, ContentEncoding: test.encoding, Buffered: !test.unbuffered, EndOfStream: test.end,
				}, nil)
				if r != nil && result.Rejection == nil && !test.end {
					result = r.ProcessBody(t.Context(), []byte(test.body))
				}
				if result.Rejection == nil || result.Rejection.StatusCode != test.status || result.Path != "" || result.Body != nil {
					t.Fatalf("result = %+v, want %d", result, test.status)
				}
			})
		}
		p := discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "replace", "=", "west"))
		r, result := p.ProcessHeaders(t.Context(), processor.Headers{
			Method: "POST", Path: backend.base + "/series", Buffered: true, ContentType: "application/x-www-form-urlencoded",
		}, nil)
		if r == nil || result.Rejection != nil {
			t.Fatal("failed to start buffered discovery request")
		}
		body := []byte("match%5B%5D=" + url.QueryEscape(backend.selector))
		if result = r.ProcessBody(t.Context(), body); result.Rejection != nil {
			t.Fatal(result.Rejection)
		}
		if result = r.ProcessBody(t.Context(), body); result.Rejection == nil || result.Rejection.StatusCode != 400 {
			t.Fatal("repeated body was accepted")
		}
	}
}

func TestDiscoverySelectorSynthesis(t *testing.T) {
	for _, backend := range discoveryBackends {
		t.Run(backend.name, func(t *testing.T) {
			p := discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "replace", "=", "west"))
			if backend.postLabels {
				r, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "POST", Path: backend.base + "/labels", Buffered: true, EndOfStream: true}, nil)
				if r == nil || result.Rejection != nil || result.Path == "" || result.Body != nil {
					t.Fatalf("bodyless POST was not scoped in its URL: %+v", result)
				}
			}
			p = discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "", "=~", ".*"))
			_, result := processDiscovery(t.Context(), p, "GET", backend.base+"/labels", "", nil)
			if result.Rejection == nil || result.Rejection.StatusCode != 400 {
				t.Fatal("invalid synthesized selector was accepted")
			}
			p = discoveryProcessor(t, backend,
				discoveryPolicy("first", "true", "replace", "=~", "west.*"),
				discoveryPolicy("last", "true", "replace", "=", "east"),
			)
			_, result = processDiscovery(t.Context(), p, "GET", backend.base+"/labels", "", nil)
			values := discoveryValues(t, result, backend.base+"/labels", "", backend.key)
			matchers, err := backend.parse(values[0])
			if err != nil || len(matchers) != 1 || matchers[0].Value != "east" || matchers[0].Type.String() != "=" {
				t.Fatalf("later replacement failed: %v, %v", matchers, err)
			}
		})
	}
}

func TestLokiDiscoverySingleSelector(t *testing.T) {
	backend := discoveryBackends[1]
	p := discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "replace", "=", "west"))
	for _, query := range []string{"query=", "query=" + url.QueryEscape(backend.selector)} {
		path := backend.base + "/labels?" + query
		_, result := processDiscovery(t.Context(), p, "GET", path, "", nil)
		values := discoveryValues(t, result, path, "", "query")
		if len(values) != 1 || !strings.Contains(values[0], `tenant="west"`) {
			t.Fatalf("optional selector was not scoped: %v", values)
		}
	}
	for _, query := range []string{"query=&query=" + url.QueryEscape(backend.selector), "query=" + url.QueryEscape(backend.selector) + "&qu%65ry=" + url.QueryEscape(backend.selector)} {
		_, result := processDiscovery(t.Context(), p, "GET", backend.base+"/labels?"+query, "", nil)
		if result.Rejection == nil || result.Rejection.StatusCode != 400 || result.Path != "" {
			t.Fatal("ambiguous optional selector was accepted")
		}
	}
	_, result := processDiscovery(t.Context(), p, "GET", backend.base+"/labels?query="+url.QueryEscape(`{app="api"} |= "error"`), "", nil)
	if result.Rejection == nil || result.Rejection.StatusCode != 400 {
		t.Fatal("pipeline expression was accepted as a discovery selector")
	}
}
