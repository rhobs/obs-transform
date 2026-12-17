package loki

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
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
	p, err := NewProcessor(&api.LokiPolicy{Policies: policies})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEveryStreamSelectorAndSyntax(t *testing.T) {
	p := newProcessor(t, step("replace", literal("tenant", "=", "west")))
	for _, test := range []struct {
		input, want string
		selectors   int
	}{
		{`{app="api",tenant=~".*"}`, `{app="api",tenant="west"}`, 1},
		{`{app="api"} |= "error" != "ignore" | json | level="error" | line_format "{{.message}}"`, `{app="api",tenant="west"} |= "error" != "ignore" | json | level="error" | line_format "{{.message}}"`, 1},
		{`{app="api"} |~ "error|warn" !~ "debug.*" | logfmt --strict | label_format tenant="display" | drop secret`, `{app="api",tenant="west"} |~ "error|warn" !~ "debug.*" | logfmt --strict | label_format tenant="display" | drop secret`, 1},
		{"{app=`api`} |> `<_> error <_>` | keep app, tenant", "{app=`api`,tenant=`west`} |> `<_> error <_>` | keep app, tenant", 1},
		{`sum by (app) (rate({app="api"}[5m] offset 1m)) / on (app) group_left (version) sum by (app, version) (rate({app="worker"}[5m]))`, `sum by (app) (rate({app="api",tenant="west"}[5m] offset 1m)) / on (app) group_left (version) sum by (app, version) (rate({app="worker",tenant="west"}[5m]))`, 2},
		{`sum_over_time({app="api"} | json | unwrap duration_seconds(latency) | __error__="" [5m])`, `sum_over_time({app="api",tenant="west"} | json | unwrap duration_seconds(latency) | __error__="" [5m])`, 1},
		{`label_replace(count_over_time({app="api"}[1m]), "tenant", "$1", "app", "(.*)") or vector(0)`, `label_replace(count_over_time({app="api",tenant="west"}[1m]), "tenant", "$1", "app", "(.*)") or vector(0)`, 1},
		{`sum(count_over_time({app="api"}[1m])) unless sum(count_over_time({app="worker"}[1m]))`, `sum(count_over_time({app="api",tenant="west"}[1m])) unless sum(count_over_time({app="worker",tenant="west"}[1m]))`, 2},
		{`absent_over_time({app="api"}[5m])`, `absent_over_time({app="api",tenant="west"}[5m])`, 1},
		{`variants(count_over_time({app="api"}[5m]), bytes_over_time({app="api"}[5m])) of ({app="api"}[5m])`, `variants(count_over_time({app="api",tenant="west"}[5m]), bytes_over_time({app="api",tenant="west"}[5m])) of ({app="api",tenant="west"}[5m])`, 3},
		{`vector(1) + 2`, `vector(1) + 2`, 0},
	} {
		t.Run(test.input, func(t *testing.T) {
			want, err := syntax.ParseExpr(test.want)
			if err != nil {
				t.Fatal(err)
			}
			updated, err := p.rewrite(t.Context(), test.input, nil)
			if err != nil {
				t.Fatal(err)
			}
			after, err := syntax.ParseExpr(updated)
			if err != nil || after.String() != want.String() {
				t.Fatalf("pipeline or expression changed: %s, %v; want %s", updated, err, want)
			}
			if got := scopedSelectors(t, updated, "west"); got != test.selectors {
				t.Fatalf("selector count = %d, want %d", got, test.selectors)
			}
			again, err := p.rewrite(t.Context(), updated, nil)
			if err != nil || again != updated {
				t.Fatal("rewriting is not idempotent")
			}
		})
	}
}

func TestOrderedPipeline(t *testing.T) {
	a := step("append", literal("replica", "=~", "rep.*"), literal("replica", "!=", "rep-a"))
	b := step("replace", literal("replica", "=", "rep-b"), literal("replica", "!=", "rep-c"), literal("replica", "=", "rep-b"))
	for _, test := range []struct {
		name     string
		policies []api.QueryPolicy
		want     []string
	}{
		{"append", []api.QueryPolicy{a}, []string{`app="api"`, `replica!="rep-a"`, `replica=~"rep.*"`}},
		{"append then replace", []api.QueryPolicy{a, b}, []string{`app="api"`, `replica!="rep-c"`, `replica="rep-b"`}},
		{"replace then append", []api.QueryPolicy{b, a}, []string{`app="api"`, `replica!="rep-a"`, `replica!="rep-c"`, `replica="rep-b"`, `replica=~"rep.*"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			updated, err := newProcessor(t, test.policies...).rewrite(t.Context(), `{app="api",replica!="rep-a"}`, nil)
			if err != nil {
				t.Fatal(err)
			}
			matchers, err := syntax.ParseMatchers(updated, true)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range matchers {
				got = append(got, m.String())
			}
			slices.Sort(got)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("matchers = %v, want %v", got, test.want)
			}
		})
	}
}

func TestBindingsAndAtomicFailure(t *testing.T) {
	bad := api.QueryPolicy{Name: "binding", Match: "true", Matchers: []api.MatcherBinding{{Name: "scope", Operator: "=~", FromAttribute: "organization.id"}}}
	for _, value := range []any{nil, 42, map[string]any{"id": "nested"}, "["} {
		p := newProcessor(t, step("append", literal("tenant", "=", "west")), bad, step("replace", literal("scope", "=", "fixed")))
		updated, err := p.rewrite(t.Context(), `{app="api"}`, &processor.Inputs{Attributes: map[string]any{"organization.id": value}})
		if err == nil || updated != "" {
			t.Fatalf("forwarded intermediate mutation: %s, %v", updated, err)
		}
	}
	bad.Match = "false"
	const original = `{ app = "api" }  |=  "error"`
	if updated, err := newProcessor(t, bad).rewrite(t.Context(), original, nil); err != nil || updated != original {
		t.Fatalf("nonmatch changed bytes or resolved unused binding: %s, %v", updated, err)
	}
	bound := step("replace", api.MatcherBinding{Name: "tenant", Operator: "=", FromAttribute: "organization.id"})
	bound.Match = `attributes["organization.id"] == "west" && jwt.iss == "internal" && envoy.request.method == "GET"`
	inputs := &processor.Inputs{
		Attributes: map[string]any{"organization.id": "west"}, JWT: map[string]any{"iss": "internal"},
		Envoy: map[string]any{"request": map[string]any{"method": "GET"}},
	}
	updated, err := newProcessor(t, bound).rewrite(t.Context(), `{app="api"}`, inputs)
	if err != nil || scopedSelectors(t, updated, "west") != 1 || inputs.Attributes["organization.id"] != "west" {
		t.Fatalf("fixed inputs: %s, %v", updated, err)
	}
}

func TestInvalidQueriesAndReplacement(t *testing.T) {
	p := newProcessor(t, step("replace", literal("tenant", "=", "west")))
	for _, query := range []string{`rate(`, `{}`, `{app=~".*"}`, `{app="api"} | unknown`, `up`, `{app="api"} |=`, strings.Repeat("x", 131072)} {
		if updated, err := p.rewrite(t.Context(), query, nil); !errors.Is(err, errQuery) || updated != "" {
			t.Fatalf("accepted invalid query %q: %s, %v", query[:min(len(query), 100)], updated, err)
		}
	}
	p = newProcessor(t, step("replace", literal("app", "=~", ".*")))
	if _, err := p.rewrite(t.Context(), `{app="api"}`, nil); !errors.Is(err, errQuery) {
		t.Fatal("replacement produced an invalid empty-compatible selector")
	}
}

func TestMatcherEscapingAndConjunction(t *testing.T) {
	value := "quote\"\\\n&query=other"
	p := newProcessor(t, step("append", literal("tenant", "=", "west"), literal("tenant", "=", "east"), literal("escaped", "=", value), literal("missing", "=", "")))
	updated, err := p.rewrite(t.Context(), `{app="api",tenant="west"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	matchers, err := syntax.ParseMatchers(updated, true)
	if err != nil || len(matchers) != 5 {
		t.Fatalf("conjunction or deduplication changed: %s, %v", updated, err)
	}
	for _, matcher := range matchers {
		if matcher.Name == "escaped" && matcher.Value != value {
			t.Fatal("matcher escaping changed")
		}
	}
}

func scopedSelectors(t *testing.T, query, tenant string) int {
	t.Helper()
	expr, err := syntax.ParseExpr(query)
	if err != nil {
		t.Fatalf("invalid transformed query: %v", err)
	}
	count := 0
	expr.Walk(func(node syntax.Expr) bool {
		if selector, ok := node.(*syntax.MatchersExpr); ok {
			count++
			constraints := 0
			for _, matcher := range selector.Mts {
				if matcher.Name == "tenant" {
					constraints++
					if matcher.Type != labels.MatchEqual || matcher.Value != tenant {
						t.Fatal("selector escaped the configured tenant")
					}
				}
			}
			if constraints != 1 {
				t.Fatal("expected one tenant equality per stream selector")
			}
		}
		return true
	})
	return count
}

func TestConcurrentTenantQueries(t *testing.T) {
	p := newProcessor(t, step("replace", api.MatcherBinding{Name: "tenant", Operator: "=", FromAttribute: "tenant"}))
	for i := range 20 {
		tenant := "tenant-" + strconv.Itoa(i)
		t.Run(tenant, func(t *testing.T) {
			t.Parallel()
			inputs := &processor.Inputs{Attributes: map[string]any{"tenant": tenant}}
			updated, err := p.rewrite(t.Context(), `{app="api",tenant="caller"}`, inputs)
			if err != nil {
				t.Error(err)
				return
			}
			scopedSelectors(t, updated, tenant)
		})
	}
}
