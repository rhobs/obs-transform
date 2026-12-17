package alertmanager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"obs-transform/internal/pkg/processor"
)

func TestProcessorPrefixFilters(t *testing.T) {
	for _, prefix := range []string{"", "/alertmanager", "/alertmanager/nested"} {
		for _, method := range []string{"GET", "HEAD"} {
			for _, path := range []string{"/api/v2/alerts", "/api/v2/alerts/groups", "/api/v2/silences"} {
				t.Run(method+prefix+path, func(t *testing.T) {
					p := testProcessor(t)
					p.policy.PathPrefixes = []string{"", "/alertmanager", "/alertmanager/nested"}
					headers := processor.Headers{Method: method, Path: prefix + path + `?custom=a%20b&filter=tenant!%3Dother&filter=severity%3Dcritical`}
					_, result := p.ProcessHeaders(t.Context(), headers, testAttributes())
					if result.Rejection != nil {
						t.Fatal(result.Rejection)
					}
					got, err := url.ParseRequestURI(result.Path)
					if err != nil {
						t.Fatal(err)
					}
					if got.Path != prefix+path || !strings.HasPrefix(got.RawQuery, "custom=a%20b&") {
						t.Fatalf("changed mount path or unrelated query bytes: %s", result.Path)
					}
					want := []string{`severity=critical`, `tenant="prod-west"`, `namespace="payments"`, `environment="production"`}
					if !reflect.DeepEqual(got.Query()["filter"], want) {
						t.Errorf("got filters %v, want %v", got.Query()["filter"], want)
					}
				})
			}
		}
	}
}

func TestProcessorPrefixWrites(t *testing.T) {
	for _, prefix := range []string{"", "/alertmanager"} {
		for _, operation := range []struct{ path, body string }{
			{"/api/v2/alerts", `[{"labels":{"tenant":"other","alertname":"PrefixTest"}}]`},
			{"/api/v2/silences", `{"id":null,"matchers":[{"name":"tenant","value":".*","isRegex":true}]}`},
		} {
			t.Run(prefix+operation.path, func(t *testing.T) {
				p := testProcessor(t)
				p.policy.PathPrefixes = []string{"", "/alertmanager"}
				request, result := p.ProcessHeaders(t.Context(), writeHeaders(prefix+operation.path), testAttributes())
				if result.Rejection != nil || request == nil {
					t.Fatalf("write headers were not selected: %+v", result)
				}
				result = request.ProcessBody(t.Context(), []byte(operation.body))
				if result.Rejection != nil || result.Body == nil {
					t.Fatalf("write body was not transformed: %+v", result)
				}
				if !strings.Contains(string(result.Body), "prod-west") || !strings.Contains(string(result.Body), "payments") || !strings.Contains(string(result.Body), "production") {
					t.Errorf("missing policy constraints: %s", result.Body)
				}
			})
		}
	}
}

func TestProcessorPrefixOwnership(t *testing.T) {
	for _, prefix := range []string{"", "/alertmanager", "/alertmanager/nested"} {
		for _, method := range []string{"GET", "HEAD", "DELETE", "POST"} {
			for _, foreign := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/foreign=%t", method, prefix, foreign), func(t *testing.T) {
					var lookups atomic.Int32
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						lookups.Add(1)
						if r.Method != "GET" || r.URL.Path != "/backend/api/v2/silence/"+testSilenceID || r.URL.RawQuery != "" {
							t.Errorf("lookup used frontend path: %s %s", r.Method, r.URL)
						}
						matchers := ownedMatchers
						if foreign {
							matchers = "[]"
						}
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":%s}`, testSilenceID, matchers)
					}))
					t.Cleanup(upstream.Close)
					backend := testBackend(t, upstream.URL+"/backend")
					policy := testPolicy()
					policy.PathPrefixes = []string{"/alertmanager", "", "/alertmanager/nested"}
					p, err := backend.NewProcessor(policy)
					if err != nil {
						t.Fatal(err)
					}
					headers := processor.Headers{Method: method, Path: prefix + "/api/v2/silence/" + testSilenceID}
					if method == "POST" {
						headers = writeHeaders(prefix + "/api/v2/silences")
					}
					request, result := p.ProcessHeaders(t.Context(), headers, testAttributes())
					if method == "POST" {
						if request == nil || result.Rejection != nil || lookups.Load() != 0 {
							t.Fatalf("unexpected update headers result: %+v", result)
						}
						result = request.ProcessBody(t.Context(), fmt.Appendf(nil, `{"id":%q,"matchers":[]}`, testSilenceID))
					}
					if lookups.Load() != 1 {
						t.Errorf("got %d ownership lookups, want 1", lookups.Load())
					}
					if foreign {
						if result.Rejection == nil || result.Rejection.StatusCode != 404 {
							t.Fatalf("foreign silence was not rejected: %+v", result)
						}
					} else if result.Rejection != nil {
						t.Fatal(result.Rejection)
					}
				})
			}
		}
	}
}

func TestProcessorUnconfiguredMountsPassThrough(t *testing.T) {
	p := testProcessor(t)
	p.policy.PathPrefixes = []string{"/alertmanager"}
	for _, test := range []struct{ method, path string }{
		{"GET", "/api/v2/alerts"},
		{"POST", "/api/v2/silences"},
		{"GET", "/alertmanager-other/api/v2/alerts"},
		{"GET", "/alertmanager/api/v2/status"},
		{"GET", "/alertmanager/api/v2/receivers"},
		{"GET", "/alertmanager/api/v2/alerts/"},
		{"OPTIONS", "/alertmanager/api/v2/alerts"},
		{"DELETE", "/alertmanager/api/v2/alerts"},
		{"GET", "/alertmanager/api/v2/silence/not-a-uuid"},
	} {
		t.Run(test.method+test.path, func(t *testing.T) {
			request, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: test.method, Path: test.path}, nil)
			if request != nil || !reflect.DeepEqual(result, processor.Result{}) {
				t.Fatalf("unmatched request was processed: %+v", result)
			}
		})
	}
}
