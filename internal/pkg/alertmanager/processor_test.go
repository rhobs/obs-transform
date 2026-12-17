package alertmanager

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func TestProcessorFilters(t *testing.T) {
	for _, path := range []string{"/api/v2/alerts", "/api/v2/alerts/groups", "/api/v2/silences"} {
		t.Run(path, func(t *testing.T) {
			p := testProcessor(t)
			headers := processor.Headers{Method: "GET", Path: path + `?active=false&filter=severity%3Dcritical&filter=tenant!%3Dother&filter=tenant%3D~%22.*%22&custom=a%20b&custom=c`}
			_, result := p.ProcessHeaders(t.Context(), headers, testAttributes())
			if result.Rejection != nil {
				t.Fatal(result.Rejection)
			}
			if !strings.Contains(result.Path, "custom=a%20b&custom=c") || !strings.Contains(result.Path, "active=false") {
				t.Errorf("unrelated query bytes changed: %s", result.Path)
			}
			parsed, err := url.ParseRequestURI(result.Path)
			if err != nil {
				t.Fatal(err)
			}
			filters := parsed.Query()["filter"]
			if strings.Join(filters, ";") != `severity=critical;tenant="prod-west";namespace="payments";environment="production"` {
				t.Errorf("filters = %v", filters)
			}
		})
	}
}

func TestProcessorBodies(t *testing.T) {
	for _, scenario := range []struct{ path, body string }{
		{"/api/v2/alerts", `[{"labels":{"alertname":"HighErrors","tenant":"other","severity":"critical"},"annotations":{"summary":"keep"},"extra":9007199254740993},{"labels":{"alertname":"Other"}}]`},
		{"/api/v2/silences", `{"comment":"keep","extra":9007199254740993,"matchers":[{"name":"tenant","value":".*","isRegex":true},{"name":"tenant","value":"other","isRegex":false,"isEqual":false},{"name":"severity","value":"critical","isRegex":false}]}`},
	} {
		t.Run(scenario.path, func(t *testing.T) {
			p := testProcessor(t)
			request, result := p.ProcessHeaders(t.Context(), writeHeaders(scenario.path), testAttributes())
			if result.Rejection != nil || request == nil {
				t.Fatalf("headers result = %+v", result)
			}
			result = request.ProcessBody(t.Context(), []byte(scenario.body))
			if result.Rejection != nil {
				t.Fatal(result.Rejection)
			}
			body := result.Body
			if !bytes.Contains(body, []byte("9007199254740993")) || !bytes.Contains(body, []byte("keep")) {
				t.Fatalf("unrelated body fields changed: %s", body)
			}
			if scenario.path == "/api/v2/alerts" {
				var alerts []struct{ Labels map[string]string }
				if err := json.Unmarshal(body, &alerts); err != nil || len(alerts) != 2 {
					t.Fatalf("alerts = %s, error %v", body, err)
				}
				for _, alert := range alerts {
					if alert.Labels["tenant"] != "prod-west" || alert.Labels["namespace"] != "payments" || alert.Labels["environment"] != "production" {
						t.Errorf("labels = %v", alert.Labels)
					}
				}
			} else {
				var silence struct {
					ID       string
					Matchers []struct {
						Name, Value      string
						IsRegex, IsEqual bool
					}
				}
				if err := json.Unmarshal(body, &silence); err != nil || silence.ID != "" || len(silence.Matchers) != 4 {
					t.Fatalf("silence = %s, error %v", body, err)
				}
				if silence.Matchers[0].Name != "severity" || silence.Matchers[1].Name != "tenant" || silence.Matchers[1].Value != "prod-west" || silence.Matchers[1].IsRegex || !silence.Matchers[1].IsEqual {
					t.Fatalf("unexpected matchers: %s", body)
				}
			}
		})
	}
}

func TestProcessorRejections(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		change func(*processor.Headers, *processor.Inputs)
		body   *string
		code   int
	}{
		{"missing attribute", func(_ *processor.Headers, a *processor.Inputs) { delete(a.Attributes, "namespace") }, nil, 403},
		{"non-string attribute", func(_ *processor.Headers, a *processor.Inputs) { a.Attributes["namespace"] = 42 }, nil, 403},
		{"unbuffered body", func(h *processor.Headers, _ *processor.Inputs) { h.Buffered = false }, nil, 500},
		{"gzip", func(h *processor.Headers, _ *processor.Inputs) { h.ContentEncoding = "gzip" }, nil, 415},
		{"wrong content type", func(h *processor.Headers, _ *processor.Inputs) { h.ContentType = "text/plain" }, nil, 415},
		{"empty body", func(h *processor.Headers, _ *processor.Inputs) { h.EndOfStream = true }, nil, 400},
		{"bad JSON", nil, stringPtr("["), 400},
		{"invalid UTF8", nil, stringPtr("[\xff]"), 400},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			p := testProcessor(t)
			headers, attributes := writeHeaders("/api/v2/alerts"), testAttributes()
			if scenario.change != nil {
				scenario.change(&headers, attributes)
			}
			request, result := p.ProcessHeaders(t.Context(), headers, attributes)
			if scenario.body != nil {
				if result.Rejection != nil || request == nil {
					t.Fatalf("headers result = %+v", result)
				}
				result = request.ProcessBody(t.Context(), []byte(*scenario.body))
			}
			if result.Rejection == nil || result.Rejection.StatusCode != scenario.code {
				t.Fatalf("result = %+v, want HTTP %d", result, scenario.code)
			}
		})
	}
}

func TestProcessorUnmatchedRequests(t *testing.T) {
	for _, path := range []string{
		"/", "/ui/assets/app.js", "/api/v2/status", "/api/v2/receivers",
		"/api/status.v3alpha.StatusService/GetStatus", "/metrics", "/-/reload", "/debug/pprof/",
		"/api/v2/silence/invalid", "/api/v2/unknown", "http://other/api/v2/alerts", "/bad%ZZ",
	} {
		t.Run(path, func(t *testing.T) {
			p := testProcessor(t)
			request, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "GET", Path: path}, nil)
			if request != nil || result.Rejection != nil || result.Path != "" || result.Body != nil {
				t.Fatalf("unmatched request was processed: request %v, result %+v", request, result)
			}
		})
	}
	p := testProcessor(t)
	if request, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "PATCH", Path: "/api/v2/alerts"}, nil); request != nil || result.Rejection != nil {
		t.Fatalf("unsupported method was processed: request %v, result %+v", request, result)
	}
}

func TestProcessorRequestState(t *testing.T) {
	p := testProcessor(t)
	first, result := p.ProcessHeaders(t.Context(), writeHeaders("/api/v2/alerts"), testAttributes())
	if result.Rejection != nil || first == nil {
		t.Fatalf("headers result = %+v", result)
	}
	attributes := testAttributes()
	attributes.Attributes["namespace"] = "other"
	second, result := p.ProcessHeaders(t.Context(), writeHeaders("/api/v2/alerts"), attributes)
	if result.Rejection != nil || second == nil {
		t.Fatalf("headers result = %+v", result)
	}
	for _, test := range []struct {
		request   processor.Request
		namespace string
	}{{first, "payments"}, {second, "other"}} {
		result := test.request.ProcessBody(t.Context(), []byte(`[{}]`))
		if result.Rejection != nil || !strings.Contains(string(result.Body), `"namespace":"`+test.namespace+`"`) {
			t.Fatalf("request namespace %q: result %+v", test.namespace, result)
		}
	}
	if result := first.ProcessBody(t.Context(), []byte(`[{}]`)); result.Rejection == nil || result.Rejection.StatusCode != 400 {
		t.Fatalf("repeated body result = %+v", result)
	}
}

func testPolicy() *api.BackendPolicy {
	return &api.BackendPolicy{Policies: []api.Policy{{Name: "scope", Match: "true", Mode: "replace", Matchers: []api.MatcherBinding{
		{Name: "tenant", Operator: "=", FromAttribute: "requested_tenant"},
		{Name: "namespace", Operator: "=", FromAttribute: "namespace"},
		{Name: "environment", Operator: "=", Value: stringPtr("production")},
	}}}}
}

func testBackend(t *testing.T, upstream string) *Backend {
	t.Helper()
	backend, err := NewBackend(api.AlertmanagerConfig{Upstream: upstream})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backend.Close)
	return backend
}

func testProcessor(t *testing.T) *Processor {
	t.Helper()
	backend := testBackend(t, "http://alertmanager.invalid")
	p, err := backend.NewProcessor(testPolicy())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testAttributes() *processor.Inputs {
	return &processor.Inputs{Attributes: map[string]any{"requested_tenant": "prod-west", "namespace": "payments"}}
}

func writeHeaders(path string) processor.Headers {
	return processor.Headers{Method: "POST", Path: path, ContentType: "application/json; charset=utf-8", Buffered: true}
}

func stringPtr(value string) *string { return &value }
