package alertmanager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
)

const ownedMatchers = `[
  {"name":"tenant","value":"prod-west","isRegex":false},
  {"name":"namespace","value":"payments","isRegex":false},
  {"name":"environment","value":"production","isRegex":false}
]`

func TestProcessorSilenceOperations(t *testing.T) {
	for _, test := range []struct {
		name, method  string
		backendStatus int
		wantStatus    int
		foreign       bool
		outcome       string
	}{
		{"read", "GET", 200, 0, false, "owned"},
		{"read headers", "HEAD", 200, 0, false, "owned"},
		{"expire", "DELETE", 200, 0, false, "owned"},
		{"update", "POST", 200, 0, false, "owned"},
		{"read missing silence", "GET", 404, 404, false, "not_found"},
		{"update missing silence", "POST", 404, 404, false, "not_found"},
		{"foreign silence", "GET", 200, 404, true, "foreign"},
		{"lookup failure", "GET", 500, 502, false, "error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var lookups atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if r.Method != "GET" || r.URL.Path != "/api/v2/silence/"+testSilenceID {
					t.Errorf("unexpected lookup: %s %s", r.Method, r.URL)
				}
				matchers := ownedMatchers
				if test.foreign {
					matchers = "[]"
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.backendStatus)
				_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":%s}`, testSilenceID, matchers)
			}))
			t.Cleanup(backend.Close)
			backendClient := testBackend(t, backend.URL)
			p, err := backendClient.NewProcessor(testPolicy())
			if err != nil {
				t.Fatal(err)
			}
			headers := processor.Headers{Method: test.method, Path: "/api/v2/silence/" + testSilenceID}
			if test.method == "POST" {
				headers = writeHeaders("/api/v2/silences")
			}
			metrics := observability.NewMetrics()
			ctx := observability.WithRequest(t.Context(), metrics, "prod-west")
			request, result := p.ProcessHeaders(ctx, headers, testAttributes())
			if test.method == "POST" {
				if result.Rejection != nil || request == nil {
					t.Fatalf("headers result = %+v", result)
				}
				if lookups.Load() != 0 {
					t.Fatal("update triggered a lookup before the body supplied its ID")
				}
				body := fmt.Sprintf(`{"id":%q,"matchers":[]}`, testSilenceID)
				result = request.ProcessBody(ctx, []byte(body))
			}
			if test.wantStatus != 0 {
				if result.Rejection == nil || result.Rejection.StatusCode != test.wantStatus {
					t.Fatalf("result = %+v, want HTTP %d", result, test.wantStatus)
				}
			} else if result.Rejection != nil {
				t.Fatal(result.Rejection)
			} else if test.method == "POST" && (!strings.Contains(string(result.Body), testSilenceID) || !strings.Contains(string(result.Body), "prod-west")) {
				t.Fatalf("update not transformed: %s", result.Body)
			}
			if lookups.Load() != 1 {
				t.Errorf("lookups = %d, want 1", lookups.Load())
			}
			response := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
			want := `ext_proc_alertmanager_lookup_duration_seconds_count{outcome="` + test.outcome + `"} 1`
			if !strings.Contains(response.Body.String(), want) {
				t.Fatal("ownership lookup outcome was not recorded")
			}
		})
	}
}

func TestProcessorSilenceInvalidID(t *testing.T) {
	p := testProcessor(t)
	request, result := p.ProcessHeaders(t.Context(), writeHeaders("/api/v2/silences"), testAttributes())
	if result.Rejection != nil || request == nil {
		t.Fatalf("headers result = %+v", result)
	}
	result = request.ProcessBody(t.Context(), []byte(`{"id":"invalid","matchers":[]}`))
	if result.Rejection == nil || result.Rejection.StatusCode != 400 {
		t.Fatalf("result = %+v, want HTTP 400", result)
	}
}

func TestProcessorSilenceLookupTimeout(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(backend.Close)
	backendClient := testBackend(t, backend.URL)
	p, err := backendClient.NewProcessor(testPolicy())
	if err != nil {
		t.Fatal(err)
	}
	p.client.httpClient.Timeout = 20 * time.Millisecond
	headers := processor.Headers{Method: "DELETE", Path: "/api/v2/silence/" + testSilenceID}
	metrics := observability.NewMetrics()
	_, result := p.ProcessHeaders(observability.WithRequest(t.Context(), metrics, "prod-west"), headers, testAttributes())
	if result.Rejection == nil || result.Rejection.StatusCode != 504 {
		t.Fatalf("result = %+v, want HTTP 504", result)
	}
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(response.Body.String(), `ext_proc_alertmanager_lookup_duration_seconds_count{outcome="timeout"} 1`) {
		t.Fatal("lookup timeout was not recorded")
	}
}
