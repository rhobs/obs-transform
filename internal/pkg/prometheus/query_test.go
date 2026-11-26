package prometheus

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

func literal(name, operator, value string) api.MatcherBinding {
	return api.MatcherBinding{Name: name, Operator: operator, Value: &value}
}
func step(mode string, matchers ...api.MatcherBinding) api.QueryPolicy {
	return api.QueryPolicy{Name: mode, Match: "true", Mode: mode, Matchers: matchers}
}
func newProcessor(t *testing.T, policies ...api.QueryPolicy) *Processor {
	t.Helper()
	for i := range policies {
		policies[i].Name += strings.Repeat("-", i)
	}
	p, err := NewProcessor(&api.PrometheusPolicy{Policies: policies})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOrderedPipeline(t *testing.T) {
	appendReplica := step("append", literal("replica", "=~", "rep.*"), literal("replica", "!=", "rep-a"), literal("replica", "!~", "rep-test.*"))
	replaceReplica := step("replace", literal("replica", "=", "rep-b"), literal("replica", "!=", "rep-c"), literal("replica", "=", "rep-b"))
	for _, test := range []struct {
		name     string
		policies []api.QueryPolicy
		want     string
	}{
		{"append", []api.QueryPolicy{appendReplica}, `requests_total{replica!="rep-a",replica!~"rep-test.*",replica=~"rep.*"}`},
		{"append then replace", []api.QueryPolicy{appendReplica, replaceReplica}, `requests_total{replica!="rep-c",replica="rep-b"}`},
		{"replace then append", []api.QueryPolicy{replaceReplica, appendReplica}, `requests_total{replica!="rep-a",replica!="rep-c",replica!~"rep-test.*",replica="rep-b",replica=~"rep.*"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newProcessor(t, test.policies...)
			got, err := p.rewrite(t.Context(), `requests_total{replica!="rep-a"}`, nil)
			if err != nil || got != test.want {
				t.Fatalf("rewrite = %s, %v; want %s", got, err, test.want)
			}
		})
	}
}

func TestEverySelectorAndSyntax(t *testing.T) {
	p := newProcessor(t, step("replace", literal("tenant", "=", "west")))
	for _, test := range []struct{ input, want string }{
		{`sum(rate(errors_total[5m])) / sum(rate(requests_total[5m]))`, `sum(rate(errors_total{tenant="west"}[5m])) / sum(rate(requests_total{tenant="west"}[5m]))`},
		{`sum by (job) (rate(errors_total{tenant=~".*"}[5m] offset 1m)) / on (job) group_left (version) max_over_time(requests_total[30m:1m] @ 123)`, `sum by (job) (rate(errors_total{tenant="west"}[5m] offset 1m)) / on (job) group_left (version) max_over_time(requests_total{tenant="west"}[30m:1m] @ 123.000)`},
		{`1 + 2`, `1 + 2`},
	} {
		got, err := p.rewrite(t.Context(), test.input, nil)
		if err != nil || got != test.want {
			t.Errorf("rewrite(%s) = %s, %v; want %s", test.input, got, err, test.want)
		}
		if _, err := parser.NewParser(parser.Options{}).ParseExpr(got); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{`rate(`, `info(up)`, `info(up, {job="api"})`} {
		if _, err := p.rewrite(t.Context(), query, nil); !errors.Is(err, errQuery) {
			t.Errorf("accepted query %s: %v", query, err)
		}
	}
}

func TestMatcherSemantics(t *testing.T) {
	bindings := []api.MatcherBinding{literal("environment", "=~", "production|staging"), literal("replica", "!~", "rep-test.*"), literal("replica", "!=", ""), literal("missing", "=", "")}
	matchers, err := resolveMatchers(bindings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !matchers[0].Matches("production") || matchers[0].Matches("xproduction") || matchers[0].Matches("") {
		t.Fatal("regex anchoring changed")
	}
	if !matchers[1].Matches("") || matchers[2].Matches("") || !matchers[3].Matches("") {
		t.Fatal("empty/missing label semantics changed")
	}
	p := newProcessor(t, step("append", literal("tenant", "=", "west"), literal("tenant", "=", "east"), literal("escaped", "=", "quote\"\\\n")))
	got, err := p.rewrite(t.Context(), `up{tenant="west"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	ast, err := parser.NewParser(parser.Options{}).ParseExpr(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(ast.(*parser.VectorSelector).LabelMatchers) != 4 {
		t.Fatalf("deduplication or contradiction changed: %s", got)
	}
	for _, m := range ast.(*parser.VectorSelector).LabelMatchers {
		if m.Name == "escaped" && m.Value != "quote\"\\\n" {
			t.Fatal("matcher escaping changed")
		}
	}
}

func TestBindingsAndFailureStopsPipeline(t *testing.T) {
	bindings := []api.MatcherBinding{{Name: "scope", Operator: "=~", FromAttribute: "organization.id"}}
	for _, test := range []struct {
		value   any
		present bool
		want    error
	}{
		{nil, false, errAttributes}, {42, true, errAttributes}, {map[string]any{"id": "x"}, true, errAttributes},
		{"", true, nil}, {"prod.*", true, nil}, {"[", true, errors.New("regex")},
	} {
		inputs := &processor.Inputs{Attributes: map[string]any{"organization": map[string]any{"id": "nested"}}}
		if test.present {
			inputs.Attributes["organization.id"] = test.value
		}
		_, err := resolveMatchers(bindings, inputs)
		if (err == nil) != (test.want == nil) || (test.want == errAttributes && !errors.Is(err, errAttributes)) {
			t.Errorf("value %v: %v", test.value, err)
		}
	}
	bad := api.QueryPolicy{Name: "bad", Match: "true", Matchers: bindings}
	repair := step("replace", literal("scope", "=", "fixed"))
	p := newProcessor(t, step("append", literal("tenant", "=", "west")), bad, repair)
	got, err := p.rewrite(t.Context(), "up", &processor.Inputs{Attributes: map[string]any{"organization.id": "["}})
	if err == nil || got != "" {
		t.Fatalf("forwarded intermediate query: %s, %v", got, err)
	}
	bad.Match = "false"
	p = newProcessor(t, bad)
	const original = `sum ( up )`
	if got, err := p.rewrite(t.Context(), original, nil); err != nil || got != original {
		t.Fatalf("nonmatch changed query or resolved unused binding: %s, %v", got, err)
	}
}

func TestFixedInputsAcrossPolicies(t *testing.T) {
	inputs := &processor.Inputs{Attributes: map[string]any{"tenant": "west"}, JWT: map[string]any{"iss": "internal"}, Envoy: map[string]any{"request": map[string]any{"method": "GET"}}}
	a := step("append", literal("tenant", "=", "east"))
	b := step("replace", literal("tenant", "=", "west"))
	for _, policy := range []*api.QueryPolicy{&a, &b} {
		policy.Match = `attributes.tenant == "west" && jwt.iss == "internal" && envoy.request.method == "GET"`
	}
	p := newProcessor(t, a, b)
	got, err := p.rewrite(t.Context(), "up", inputs)
	if err != nil || got != `up{tenant="west"}` {
		t.Fatalf("rewrite = %s, %v", got, err)
	}
	if inputs.Attributes["tenant"] != "west" {
		t.Fatal("modified request inputs")
	}
	// Replacement has the same result for caller and previously inserted matchers.
	other, err := newProcessor(t, b).rewrite(t.Context(), `up{tenant="east"}`, inputs)
	if err != nil || got != other {
		t.Fatalf("origin-dependent replacement: %s, %v", other, err)
	}
}

func TestPolicyTracingOmitsValues(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(t.Context()) })
	a := step("append", literal("tenant", "=", "private-value"))
	b := step("replace", literal("tenant", "=", "unused"))
	b.Match = "false"
	_, err := newProcessor(t, a, b).rewrite(t.Context(), "private_metric", nil)
	if err != nil {
		t.Fatal(err)
	}
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d", len(spans))
	}
	var matches []bool
	for _, span := range spans {
		for _, a := range span.Attributes() {
			if a.Key == "policy.matched" {
				matches = append(matches, a.Value.AsBool())
			}
			if strings.Contains(a.Value.AsString(), "private") {
				t.Fatal("trace contains query or label value")
			}
		}
	}
	if !reflect.DeepEqual(matches, []bool{true, false}) {
		t.Fatal(matches)
	}
}

func TestMetricNameReplacement(t *testing.T) {
	got, err := newProcessor(t, step("replace", literal(labels.MetricName, "=", "other"))).rewrite(t.Context(), "up", nil)
	if err != nil || got != `{__name__="other"}` {
		t.Fatalf("metric replacement = %s, %v", got, err)
	}
}
