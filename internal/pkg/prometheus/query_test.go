package prometheus

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func literal(name, operator, value string) api.MatcherBinding {
	return api.MatcherBinding{Name: name, Operator: operator, Value: &value}
}
func step(mode string, matchers ...api.MatcherBinding) api.Policy {
	return api.Policy{Name: mode, Match: "true", Mode: mode, Matchers: matchers}
}
func newProcessor(t *testing.T, policies ...api.Policy) *Processor {
	t.Helper()
	for i := range policies {
		policies[i].Name += strings.Repeat("-", i)
	}
	p, err := NewProcessor(&api.BackendPolicy{Policies: policies})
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
		policies []api.Policy
		want     string
	}{
		{"append", []api.Policy{appendReplica}, `requests_total{replica!="rep-a",replica!~"rep-test.*",replica=~"rep.*"}`},
		{"append then replace", []api.Policy{appendReplica, replaceReplica}, `requests_total{replica!="rep-c",replica="rep-b"}`},
		{"replace then append", []api.Policy{replaceReplica, appendReplica}, `requests_total{replica!="rep-a",replica!="rep-c",replica!~"rep-test.*",replica="rep-b",replica=~"rep.*"}`},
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
	matchers, err := processor.ResolveMatchers(bindings, nil)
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
		{nil, false, processor.ErrAttributes}, {42, true, processor.ErrAttributes}, {map[string]any{"id": "x"}, true, processor.ErrAttributes},
		{"", true, nil}, {"prod.*", true, nil}, {"[", true, errors.New("regex")},
	} {
		inputs := &processor.Inputs{Attributes: map[string]any{"organization": map[string]any{"id": "nested"}}}
		if test.present {
			inputs.Attributes["organization.id"] = test.value
		}
		_, err := processor.ResolveMatchers(bindings, inputs)
		if (err == nil) != (test.want == nil) || (test.want == processor.ErrAttributes && !errors.Is(err, processor.ErrAttributes)) {
			t.Errorf("value %v: %v", test.value, err)
		}
	}
	bad := api.Policy{Name: "bad", Match: "true", Matchers: bindings}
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
	for _, policy := range []*api.Policy{&a, &b} {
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

func TestPolicyTracingShowsPipeline(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(t.Context()) })
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(observability.NewLogger(&logs, slog.LevelDebug))
	t.Cleanup(func() { slog.SetDefault(logger) })
	metrics := observability.NewMetrics()
	ctx := observability.WithRequest(t.Context(), metrics, "prod-west")
	a := step("append", literal("tenant", "=", "private-value"))
	b := api.Policy{Name: "skip", Match: "false", Matchers: []api.MatcherBinding{literal("tenant", "=", "unused")}}
	c := step("replace", literal("tenant", "=", "west"))
	_, err := newProcessor(t, a, b, c).rewrite(ctx, "private_metric", &processor.Inputs{
		JWT: map[string]any{"claim": "jwt-must-not-be-exported"}, Attributes: map[string]any{"claim": "attribute-must-not-be-exported"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spans := recorder.Ended()
	if len(spans) != 4 {
		t.Fatalf("spans = %d", len(spans))
	}
	parent := spans[len(spans)-1]
	for index, want := range []struct {
		name, mode, before, after, outcome string
		matched                            bool
	}{
		{"append", "append", "private_metric", `private_metric{tenant="private-value"}`, "applied", true},
		{"skip-", "append", `private_metric{tenant="private-value"}`, `private_metric{tenant="private-value"}`, "not_matched", false},
		{"replace--", "replace", `private_metric{tenant="private-value"}`, `private_metric{tenant="west"}`, "applied", true},
	} {
		span := spans[index]
		attrs := spanAttributes(span)
		if span.Name() != "prometheus.policy."+want.name || span.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Fatal("policy span is missing its name or rewrite parent")
		}
		for key, value := range map[string]string{"policy.name": want.name, "policy.mode": want.mode, "policy.outcome": want.outcome, "promql.before": want.before, "promql.after": want.after, "tenant.name": "prod-west"} {
			if attrs[key].AsString() != value {
				t.Errorf("policy %d: %s = %s, want %s", index, key, attrs[key].AsString(), value)
			}
		}
		if attrs["policy.index"].AsInt64() != int64(index) || !attrs["policy.evaluated"].AsBool() || attrs["policy.matched"].AsBool() != want.matched {
			t.Fatal("incorrect policy evaluation state")
		}
	}
	for _, span := range spans {
		for _, a := range span.Attributes() {
			if strings.Contains(a.Value.AsString(), "must-not-be-exported") {
				t.Fatal("trace contains identity metadata")
			}
		}
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "must-not-be-exported") {
		t.Fatal("logs contain query text or identity metadata")
	}
	if !strings.Contains(logs.String(), "trace_id=") || !strings.Contains(logs.String(), "policy=append") {
		t.Fatal("policy logs lack correlation fields")
	}
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{
		`ext_proc_policy_evaluations_total{outcome="applied",policy="append",tenant="prod-west"} 1`,
		`ext_proc_policy_evaluations_total{outcome="not_matched",policy="skip-",tenant="prod-west"} 1`,
		`ext_proc_policy_evaluations_total{outcome="applied",policy="replace--",tenant="prod-west"} 1`,
	} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}

func TestPolicyFailureTracing(t *testing.T) {
	for _, test := range []struct {
		name, match, outcome  string
		inputs                *processor.Inputs
		evaluated, knownMatch bool
	}{
		{"JWT metadata", `has(jwt.iss)`, "jwt_error", &processor.Inputs{JWTError: errors.New("jwt-must-not-be-exported")}, false, false},
		{"CEL error", `attributes.missing == "all"`, "evaluation_error", nil, true, false},
		{"missing attribute", "true", "attribute_error", nil, true, true},
		{"invalid pattern", "true", "matcher_error", &processor.Inputs{Attributes: map[string]any{"scope": "["}}, true, true},
		{"cost exhausted", `attributes.items.all(x, x >= 0)`, "evaluation_error", &processor.Inputs{Attributes: map[string]any{"items": make([]int, 10000)}}, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(t.Context()) })
			bad := api.Policy{Name: "bad", Match: test.match, Matchers: []api.MatcherBinding{{Name: "scope", Operator: "=~", FromAttribute: "scope"}}}
			p := newProcessor(t, step("append", literal("tenant", "=", "west")), bad, step("replace", literal("tenant", "=", "never")))
			metrics := observability.NewMetrics()
			updated, err := p.rewrite(observability.WithRequest(t.Context(), metrics, "prod-west"), "up", test.inputs)
			if err == nil || updated != "" {
				t.Fatal("failed policy returned an intermediate mutation")
			}
			spans := recorder.Ended()
			if len(spans) != 3 {
				t.Fatalf("spans = %d; a later policy ran after failure", len(spans))
			}
			badSpan := spans[1]
			attrs := spanAttributes(badSpan)
			if badSpan.Status().Code != codes.Error || spans[2].Status().Code != codes.Error {
				t.Fatal("policy and rewrite failures must be marked as errors")
			}
			if attrs["policy.outcome"].AsString() != test.outcome || attrs["policy.evaluated"].AsBool() != test.evaluated {
				t.Fatal("failure state is incorrect")
			}
			if _, known := attrs["policy.matched"]; known != test.knownMatch {
				t.Fatal("an evaluation error was reported as a nonmatch")
			}
			for _, key := range []string{"promql.before", "promql.after"} {
				if attrs[key].AsString() != `up{tenant="west"}` {
					t.Fatal("failed policy did not preserve its input snapshot")
				}
			}
			response := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
			want := `ext_proc_policy_evaluations_total{outcome="` + test.outcome + `",policy="bad-",tenant="prod-west"} 1`
			if !strings.Contains(response.Body.String(), want) {
				t.Fatal("failed policy was not counted")
			}
		})
	}
}

func spanAttributes(span sdktrace.ReadOnlySpan) map[string]attribute.Value {
	attrs := make(map[string]attribute.Value)
	for _, a := range span.Attributes() {
		attrs[string(a.Key)] = a.Value
	}
	return attrs
}

func TestPolicySamplingDoesNotChangeProcessing(t *testing.T) {
	for _, test := range []struct {
		name    string
		sampled bool
	}{
		{name: "sampled", sampled: true},
		{name: "unsampled", sampled: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(
				sdktrace.WithSpanProcessor(recorder),
				sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
			)
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(t.Context()) })
			var flags trace.TraceFlags
			if test.sampled {
				flags = trace.FlagsSampled
			}
			parent := trace.NewSpanContext(trace.SpanContextConfig{
				TraceID:    trace.TraceID{1},
				SpanID:     trace.SpanID{2},
				TraceFlags: flags,
				Remote:     true,
			})
			metrics := observability.NewMetrics()
			ctx := observability.WithRequest(t.Context(), metrics, "prod-west")
			ctx = trace.ContextWithRemoteSpanContext(ctx, parent)
			updated, err := newProcessor(t, step("append", literal("tenant", "=", "west"))).rewrite(ctx, "up", nil)
			if err != nil || updated != `up{tenant="west"}` {
				t.Fatalf("processing changed with sampling: %s, %v", updated, err)
			}
			wantSpans := 0
			if test.sampled {
				wantSpans = 2
			}
			if len(recorder.Ended()) != wantSpans {
				t.Fatal("policy tracing ignored parent sampling")
			}
			response := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
			if !strings.Contains(response.Body.String(), `ext_proc_policy_evaluations_total{outcome="applied",policy="append",tenant="prod-west"} 1`) {
				t.Fatal("sampling suppressed policy metrics")
			}
		})
	}
}

func TestMetricNameReplacement(t *testing.T) {
	got, err := newProcessor(t, step("replace", literal(labels.MetricName, "=", "other"))).rewrite(t.Context(), "up", nil)
	if err != nil || got != `{__name__="other"}` {
		t.Fatalf("metric replacement = %s, %v", got, err)
	}
}

func TestReplacementMustProduceValidQuery(t *testing.T) {
	for _, binding := range []api.MatcherBinding{
		literal("tenant", "=", ""), literal("tenant", "=~", ".*"),
		literal(labels.MetricName, "=~", ".*"),
	} {
		input := `{tenant="west"}`
		if binding.Name == labels.MetricName {
			input = "up"
		}
		updated, err := newProcessor(t, step("replace", binding)).rewrite(t.Context(), input, nil)
		if !errors.Is(err, errQuery) || updated != "" {
			t.Fatalf("invalid replacement returned %q, %v", updated, err)
		}
	}
	p := newProcessor(t, step("replace", literal("tenant", "=", "")), step("replace", literal("tenant", "=", "west")))
	if updated, err := p.rewrite(t.Context(), `{tenant="east"}`, nil); err != nil || updated != `{tenant="west"}` {
		t.Fatalf("later policy could not repair an intermediate selector: %q, %v", updated, err)
	}
}

func TestConcurrentTenantQueries(t *testing.T) {
	p := newProcessor(t, step("replace", api.MatcherBinding{Name: "tenant", Operator: "=", FromAttribute: "tenant"}))
	for i := range 20 {
		tenant := "tenant-" + strconv.Itoa(i)
		t.Run(tenant, func(t *testing.T) {
			t.Parallel()
			inputs := &processor.Inputs{Attributes: map[string]any{"tenant": tenant}}
			updated, err := p.rewrite(t.Context(), `up{tenant="caller"}`, inputs)
			if err != nil {
				t.Error(err)
				return
			}
			scopedSelectors(t, updated, tenant)
		})
	}
}
