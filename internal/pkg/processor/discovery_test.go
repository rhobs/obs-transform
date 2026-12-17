package processor_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	"obs-transform/internal/pkg/loki"
	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/internal/pkg/prometheus"
	"obs-transform/pkg/api"
)

type discoveryBackend struct {
	name, base, mount, key, selector string
	postLabels                       bool
	new                              func(*api.BackendPolicy) (processor.Processor, error)
	parse                            func(string) ([]*labels.Matcher, error)
}

var discoveryBackends = []discoveryBackend{
	{
		name: "prometheus", base: "/api/v1", mount: "/metrics", key: "match[]", selector: `up{tenant="caller"}`, postLabels: true,
		new: func(config *api.BackendPolicy) (processor.Processor, error) { return prometheus.NewProcessor(config) },
		parse: func(value string) ([]*labels.Matcher, error) {
			return parser.NewParser(parser.Options{}).ParseMetricSelector(value)
		},
	},
	{
		name: "loki", base: "/loki/api/v1", mount: "/logs", key: "query", selector: `{app="api",tenant="caller"}`,
		new:   func(config *api.BackendPolicy) (processor.Processor, error) { return loki.NewProcessor(config) },
		parse: func(value string) ([]*labels.Matcher, error) { return syntax.ParseMatchers(value, true) },
	},
}

func discoveryPolicy(name, match, mode, operator, value string) api.Policy {
	return api.Policy{Name: name, Match: match, Mode: mode, Matchers: []api.MatcherBinding{{Name: "tenant", Operator: operator, Value: &value}}}
}

func discoveryProcessor(t testing.TB, backend discoveryBackend, policies ...api.Policy) processor.Processor {
	t.Helper()
	p, err := backend.new(&api.BackendPolicy{PathPrefixes: []string{"", backend.mount, "/nested" + backend.mount}, Policies: policies})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func processDiscovery(ctx context.Context, p processor.Processor, method, path, body string, inputs *processor.Inputs) (processor.Request, processor.Result) {
	r, result := p.ProcessHeaders(ctx, processor.Headers{
		Method: method, Path: path, Buffered: true, EndOfStream: method != "POST",
		ContentType: "application/x-www-form-urlencoded; charset=utf-8",
	}, inputs)
	if r != nil && result.Rejection == nil && method == "POST" {
		result = r.ProcessBody(ctx, []byte(body))
	}
	return r, result
}

func discoveryValues(t testing.TB, result processor.Result, path, body, key string) []string {
	t.Helper()
	if result.Rejection != nil {
		t.Fatal(result.Rejection)
	}
	if result.Path != "" {
		path = result.Path
	}
	if result.Body != nil {
		body = string(result.Body)
	}
	target, err := url.ParseRequestURI(path)
	if err != nil {
		t.Fatal(err)
	}
	form, err := url.ParseQuery(body)
	if err != nil {
		t.Fatal(err)
	}
	return append(target.Query()[key], form[key]...)
}

func TestDiscoveryTransport(t *testing.T) {
	for _, backend := range discoveryBackends {
		t.Run(backend.name, func(t *testing.T) {
			p := discoveryProcessor(t, backend, discoveryPolicy("scope", "true", "replace", "=", "west"))
			for _, mount := range []string{"", backend.mount, "/nested" + backend.mount} {
				for _, endpoint := range []string{"/labels", "/label/jo%62/values", "/series"} {
					for _, method := range []string{"GET", "POST"} {
						for _, location := range []string{"URL", "body", "both", "absent"} {
							t.Run(mount+endpoint+"/"+method+"/"+location, func(t *testing.T) {
								if method == "GET" && (location == "body" || location == "both") {
									t.Skip()
								}
								key := backend.key
								if endpoint == "/series" {
									key = "match[]"
								}
								path := mount + backend.base + endpoint + "?start=123%2e00&other=a%20b"
								body := ""
								if method == "POST" {
									body = "end=456%2e00&custom=a+b"
								}
								parameter := url.QueryEscape(key) + "=" + url.QueryEscape(backend.selector)
								if location == "URL" || location == "both" {
									path += "&" + parameter
								}
								if location == "body" || location == "both" {
									body += "&" + parameter
								}
								r, result := processDiscovery(t.Context(), p, method, path, body, nil)
								matched := method == "GET" || endpoint == "/series" || endpoint == "/labels" && backend.postLabels
								if (r != nil) != matched {
									t.Fatalf("matched = %t, want %t", r != nil, matched)
								}
								if !matched {
									if result.Rejection != nil || result.Path != "" || result.Body != nil {
										t.Fatal("unmatched request was processed")
									}
									return
								}
								if endpoint == "/series" && location == "absent" {
									if result.Rejection == nil || result.Rejection.StatusCode != 400 {
										t.Fatal("missing required selector was accepted")
									}
									return
								}
								values := discoveryValues(t, result, path, body, key)
								wantCount := 1
								if location == "both" {
									wantCount = 2
								}
								if len(values) != wantCount {
									t.Fatalf("selectors = %v, want %d", values, wantCount)
								}
								for _, value := range values {
									matchers, err := backend.parse(value)
									if err != nil {
										t.Fatal(err)
									}
									count := 0
									for _, matcher := range matchers {
										if matcher.Name == "tenant" {
											count++
											if matcher.Type != labels.MatchEqual || matcher.Value != "west" {
												t.Fatalf("unscoped selector: %s", value)
											}
										}
									}
									if count != 1 {
										t.Fatalf("expected one tenant matcher: %s", value)
									}
								}
								if result.Path != "" {
									target, _ := url.ParseRequestURI(result.Path)
									original, _ := url.ParseRequestURI(path)
									if target.EscapedPath() != original.EscapedPath() || !strings.Contains(result.Path, "start=123%2e00&other=a%20b") {
										t.Fatal("unrelated URL bytes changed")
									}
								}
								if result.Body != nil && !strings.Contains(string(result.Body), "end=456%2e00&custom=a+b") {
									t.Fatal("unrelated form bytes changed")
								}
							})
						}
					}
				}
			}
		})
	}
}

func TestDiscoveryPolicies(t *testing.T) {
	for _, backend := range discoveryBackends {
		t.Run(backend.name, func(t *testing.T) {
			p := discoveryProcessor(t, backend,
				discoveryPolicy("replace", `attributes.environment == "production"`, "replace", "=~", "west.*"),
				discoveryPolicy("append", `jwt.role == "reader" && envoy.request.method == "GET"`, "", "!=", "west-test"),
			)
			inputs := &processor.Inputs{
				Attributes: map[string]any{"environment": "production"}, JWT: map[string]any{"role": "reader"},
				Envoy: map[string]any{"request": map[string]any{"method": "GET"}},
			}
			path := backend.base + "/series?match%5B%5D=" + url.QueryEscape(backend.selector) + "&ma%74ch%5B%5D=" + url.QueryEscape(backend.selector)
			metrics := observability.NewMetrics()
			ctx := observability.WithRequest(t.Context(), metrics, "team-a")
			_, result := processDiscovery(ctx, p, "GET", path, "", inputs)
			for _, value := range discoveryValues(t, result, path, "", "match[]") {
				matchers, err := backend.parse(value)
				if err != nil {
					t.Fatal(err)
				}
				var operators []labels.MatchType
				for _, matcher := range matchers {
					if matcher.Name == "tenant" {
						operators = append(operators, matcher.Type)
					}
				}
				slices.Sort(operators)
				if !slices.Equal(operators, []labels.MatchType{labels.MatchNotEqual, labels.MatchRegexp}) {
					t.Fatalf("matcher operators changed: %s", value)
				}
			}
			if !strings.Contains(result.Path, "ma%74ch%5B%5D=") {
				t.Fatal("raw selector key changed")
			}
			response := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
			for _, name := range []string{"replace", "append"} {
				if !strings.Contains(response.Body.String(), `ext_proc_policy_evaluations_total{outcome="applied",policy="`+name+`",tenant="team-a"} 1`) {
					t.Fatal("policies were not evaluated exactly once per request")
				}
			}
		})
	}
}

func TestDiscoveryNonmatches(t *testing.T) {
	for _, backend := range discoveryBackends {
		p := discoveryProcessor(t, backend, api.Policy{Name: "skip", Match: "false", Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=", FromAttribute: "missing"}}})
		for _, endpoint := range []string{"/labels", "/label/job/values", "/series?match%5b%5d=" + url.QueryEscape(backend.selector)} {
			path := backend.base + endpoint
			_, result := processDiscovery(t.Context(), p, "GET", path, "", nil)
			if !reflect.DeepEqual(result, processor.Result{}) {
				t.Fatalf("nonmatching %s policy changed the request: %+v", backend.name, result)
			}
		}
		for _, path := range []string{backend.base + "/labels/", backend.base + "/label//values", backend.base + "/label/a/b/values", "/unconfigured" + backend.base + "/labels"} {
			r, result := processDiscovery(t.Context(), p, "GET", path, "", nil)
			if r != nil || !reflect.DeepEqual(result, processor.Result{}) {
				t.Fatalf("unmatched path was processed: %s", path)
			}
		}
		for _, method := range []string{"HEAD", "DELETE", "PUT"} {
			r, result := processDiscovery(t.Context(), p, method, backend.base+"/labels", "", nil)
			if r != nil || !reflect.DeepEqual(result, processor.Result{}) {
				t.Fatalf("unmatched method was processed: %s", method)
			}
		}
	}
}

func TestDiscoveryFailures(t *testing.T) {
	for _, backend := range discoveryBackends {
		for _, test := range []struct {
			name, selector, match, operator string
			inputs                          *processor.Inputs
			status                          int
		}{
			{"missing selector", "", "true", "=", nil, 400},
			{"invalid selector", "not a selector", "true", "=", nil, 400},
			{"expression", "sum(up)", "true", "=", nil, 400},
			{"invalid UTF-8", "\xff", "true", "=", nil, 400},
			{"missing attribute", backend.selector, "true", "=", nil, 403},
			{"invalid regex", backend.selector, "true", "=~", &processor.Inputs{Attributes: map[string]any{"scope": "["}}, 500},
			{"evaluation error", backend.selector, `attributes.missing == "x"`, "=", nil, 500},
			{"JWT error", backend.selector, `has(jwt.role)`, "=", &processor.Inputs{JWTError: errors.New("invalid payload")}, 403},
		} {
			t.Run(backend.name+"/"+test.name, func(t *testing.T) {
				p := discoveryProcessor(t, backend, api.Policy{Name: "scope", Match: test.match, Mode: "replace", Matchers: []api.MatcherBinding{{Name: "tenant", Operator: test.operator, FromAttribute: "scope"}}})
				path := backend.base + "/series"
				if test.name != "missing selector" {
					path += "?match%5B%5D=" + url.QueryEscape(test.selector)
				}
				_, result := processDiscovery(t.Context(), p, "GET", path, "", test.inputs)
				if result.Rejection == nil || result.Rejection.StatusCode != test.status || result.Path != "" || result.Body != nil {
					t.Fatalf("result = %+v, want %d", result, test.status)
				}
			})
		}
	}
}
