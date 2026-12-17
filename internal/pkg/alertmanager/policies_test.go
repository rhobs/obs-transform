package alertmanager

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func policyProcessor(t *testing.T, policies ...api.Policy) *Processor {
	t.Helper()
	p, err := testBackend(t, "http://alertmanager.invalid").NewProcessor(&api.BackendPolicy{Policies: policies})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func matcherPolicy(name, mode, operator, value string) api.Policy {
	return api.Policy{Name: name, Match: "true", Mode: mode, Matchers: []api.MatcherBinding{{Name: "tenant", Operator: operator, Value: stringPtr(value)}}}
}

func TestPolicyPipeline(t *testing.T) {
	for _, test := range []struct {
		name     string
		policies []api.Policy
		want     string
	}{
		{"default append", []api.Policy{matcherPolicy("scope", "", "=", "prod")}, `tenant="caller";severity="critical";tenant="prod"`},
		{"replace", []api.Policy{matcherPolicy("scope", "replace", "=", "prod")}, `severity="critical";tenant="prod"`},
		{"append then replace", []api.Policy{matcherPolicy("first", "append", "=~", "prod.*"), matcherPolicy("last", "replace", "=", "staging")}, `severity="critical";tenant="staging"`},
		{"replace then append", []api.Policy{matcherPolicy("first", "replace", "=~", "prod.*"), matcherPolicy("last", "append", "!~", ".*test")}, `severity="critical";tenant=~"prod.*";tenant!~".*test"`},
		{"negative matcher", []api.Policy{matcherPolicy("scope", "replace", "!=", "staging")}, `severity="critical";tenant!="staging"`},
		{"deduplicate", []api.Policy{matcherPolicy("first", "replace", "=", "prod"), matcherPolicy("last", "append", "=", "prod")}, `severity="critical";tenant="prod"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := policyProcessor(t, test.policies...)
			_, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "GET", Path: `/api/v2/alerts?filter=tenant%3D%22caller%22&filter=severity%3D%22critical%22&other=a%20b`}, nil)
			if result.Rejection != nil {
				t.Fatal(result.Rejection)
			}
			target, err := url.ParseRequestURI(result.Path)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(target.Query()["filter"], ";"); got != test.want {
				t.Fatalf("filters = %s, want %s", got, test.want)
			}
			if !strings.Contains(result.Path, "other=a%20b") {
				t.Fatal("unrelated query bytes changed")
			}
		})
	}
}

func TestPolicyInputs(t *testing.T) {
	for _, test := range []struct {
		name, match string
		inputs      *processor.Inputs
		code        int
		applied     bool
	}{
		{"attributes", `attributes.environment == "production"`, &processor.Inputs{Attributes: map[string]any{"environment": "production", "scope": "prod.*"}}, 0, true},
		{"verified JWT", `jwt.roles.exists(role, role == "reader")`, &processor.Inputs{JWT: map[string]any{"roles": []any{"reader"}}, Attributes: map[string]any{"scope": "prod.*"}}, 0, true},
		{"Envoy properties", `envoy.request.method == "GET"`, &processor.Inputs{Envoy: map[string]any{"request": map[string]any{"method": "GET"}}, Attributes: map[string]any{"scope": "prod.*"}}, 0, true},
		{"skipped bindings", "false", nil, 0, false},
		{"missing attribute", "true", nil, http.StatusForbidden, false},
		{"invalid regex", "true", &processor.Inputs{Attributes: map[string]any{"scope": "["}}, http.StatusInternalServerError, false},
		{"evaluation error", `attributes.missing == "x"`, nil, http.StatusInternalServerError, false},
		{"invalid JWT", `has(jwt.roles)`, &processor.Inputs{JWTError: errors.New("invalid payload")}, http.StatusForbidden, false},
		{"unused invalid JWT", "true", &processor.Inputs{JWTError: errors.New("invalid payload"), Attributes: map[string]any{"scope": "prod.*"}}, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			step := api.Policy{Name: "scope", Match: test.match, Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=~", FromAttribute: "scope"}}}
			p := policyProcessor(t, step)
			_, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "GET", Path: "/api/v2/alerts"}, test.inputs)
			if test.code != 0 {
				if result.Rejection == nil || result.Rejection.StatusCode != test.code {
					t.Fatalf("result = %+v, want %d", result, test.code)
				}
				return
			}
			if result.Rejection != nil || (result.Path != "") != test.applied {
				t.Fatalf("result = %+v, applied = %t", result, test.applied)
			}
		})
	}
}

func TestNoMatchingPolicies(t *testing.T) {
	step := matcherPolicy("skipped", "replace", "=", "prod")
	step.Match = "false"
	p := policyProcessor(t, step)
	for _, headers := range []processor.Headers{
		{Method: "GET", Path: "/api/v2/alerts?filter=broken"},
		{Method: "GET", Path: "/api/v2/silence/" + testSilenceID},
		{Method: "DELETE", Path: "/api/v2/silence/" + testSilenceID},
		{Method: "POST", Path: "/api/v2/alerts"},
		{Method: "POST", Path: "/api/v2/silences"},
	} {
		t.Run(headers.Method+headers.Path, func(t *testing.T) {
			request, result := p.ProcessHeaders(t.Context(), headers, nil)
			if request == nil || result.Rejection != nil || result.Path != "" {
				t.Fatalf("skipped request = %+v", result)
			}
			if result := request.ProcessBody(t.Context(), []byte("unchanged")); result.Rejection != nil || result.Body != nil {
				t.Fatalf("skipped body = %+v", result)
			}
		})
	}
}

func TestAlertPolicyRepresentation(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
		policies         []api.Policy
		rejected         bool
	}{
		{"append missing", `[{}]`, "prod", []api.Policy{matcherPolicy("scope", "", "=", "prod")}, false},
		{"append identical", `[{"labels":{"tenant":"prod"}}]`, "prod", []api.Policy{matcherPolicy("scope", "append", "=", "prod")}, false},
		{"replace value", `[{"labels":{"tenant":"other"}}]`, "prod", []api.Policy{matcherPolicy("scope", "replace", "=", "prod")}, false},
		{"append conflict", `[{"labels":{"tenant":"other"}}]`, "", []api.Policy{matcherPolicy("scope", "append", "=", "prod")}, true},
		{"regex", `[{}]`, "", []api.Policy{matcherPolicy("scope", "replace", "=~", "prod.*")}, true},
		{"negative", `[{}]`, "", []api.Policy{matcherPolicy("scope", "replace", "!=", "other")}, true},
		{"later replacement", `[{}]`, "prod", []api.Policy{matcherPolicy("first", "append", "=~", "prod.*"), matcherPolicy("last", "replace", "=", "prod")}, false},
		{"atomic batch", `[{"labels":{"tenant":"prod"}},{"labels":{"tenant":"other"}}]`, "", []api.Policy{matcherPolicy("scope", "append", "=", "prod")}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := policyProcessor(t, test.policies...)
			request, result := p.ProcessHeaders(t.Context(), writeHeaders("/api/v2/alerts"), nil)
			if result.Rejection != nil {
				t.Fatal(result.Rejection)
			}
			result = request.ProcessBody(t.Context(), []byte(test.body))
			if test.rejected {
				if result.Rejection == nil || result.Rejection.StatusCode != http.StatusBadRequest || result.Body != nil || !strings.Contains(result.Rejection.Message, "one equality value") {
					t.Fatalf("unrepresentable labels = %+v", result)
				}
				return
			}
			if result.Rejection != nil {
				t.Fatal(result.Rejection)
			}
			var alerts []struct{ Labels map[string]string }
			if err := json.Unmarshal(result.Body, &alerts); err != nil || len(alerts) != 1 || alerts[0].Labels["tenant"] != test.want {
				t.Fatalf("alerts = %s, error = %v", result.Body, err)
			}
		})
	}
}

func TestSilencePolicyMatchers(t *testing.T) {
	p := policyProcessor(t, matcherPolicy("first", "replace", "=~", "prod.*"), matcherPolicy("second", "append", "!=", "prod-test"))
	request, result := p.ProcessHeaders(t.Context(), writeHeaders("/api/v2/silences"), nil)
	if result.Rejection != nil {
		t.Fatal(result.Rejection)
	}
	result = request.ProcessBody(t.Context(), []byte(`{"comment":"keep","matchers":[{"name":"tenant","value":"caller","isRegex":false}]}`))
	if result.Rejection != nil {
		t.Fatal(result.Rejection)
	}
	var silence struct {
		Comment  string
		Matchers []struct {
			Name, Value      string
			IsRegex, IsEqual bool
		}
	}
	if err := json.Unmarshal(result.Body, &silence); err != nil {
		t.Fatal(err)
	}
	if silence.Comment != "keep" || len(silence.Matchers) != 2 ||
		!silence.Matchers[0].IsRegex || !silence.Matchers[0].IsEqual || silence.Matchers[0].Value != "prod.*" ||
		silence.Matchers[1].IsRegex || silence.Matchers[1].IsEqual || silence.Matchers[1].Value != "prod-test" {
		t.Fatalf("silence = %s", result.Body)
	}
}
