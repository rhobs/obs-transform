package loki

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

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
	b := api.QueryPolicy{Name: "skip", Match: "false", Matchers: []api.MatcherBinding{literal("tenant", "=", "unused")}}
	c := step("replace", literal("tenant", "=", "west"))
	_, err := newProcessor(t, a, b, c).rewrite(ctx, `{app="private"}`, &processor.Inputs{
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
		{"append", "append", `{app="private"}`, `{app="private", tenant="private-value"}`, "applied", true},
		{"skip-", "append", `{app="private", tenant="private-value"}`, `{app="private", tenant="private-value"}`, "not_matched", false},
		{"replace--", "replace", `{app="private", tenant="private-value"}`, `{app="private", tenant="west"}`, "applied", true},
	} {
		span := spans[index]
		attrs := spanAttributes(span)
		if span.Name() != "loki.policy."+want.name || span.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Fatal("policy span is missing its name or rewrite parent")
		}
		for key, value := range map[string]string{"policy.name": want.name, "policy.mode": want.mode, "policy.outcome": want.outcome, "logql.before": want.before, "logql.after": want.after, "tenant.name": "prod-west"} {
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
			bad := api.QueryPolicy{Name: "bad", Match: test.match, Matchers: []api.MatcherBinding{{Name: "scope", Operator: "=~", FromAttribute: "scope"}}}
			p := newProcessor(t, step("append", literal("tenant", "=", "west")), bad, step("replace", literal("tenant", "=", "never")))
			metrics := observability.NewMetrics()
			updated, err := p.rewrite(observability.WithRequest(t.Context(), metrics, "prod-west"), `{app="api"}`, test.inputs)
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
			for _, key := range []string{"logql.before", "logql.after"} {
				if attrs[key].AsString() != `{app="api", tenant="west"}` {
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
			updated, err := newProcessor(t, step("append", literal("tenant", "=", "west"))).rewrite(ctx, `{app="api"}`, nil)
			if err != nil || updated != `{app="api", tenant="west"}` {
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
