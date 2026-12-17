package prometheus

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func FuzzQueryPolicy(f *testing.F) {
	p := fuzzProcessor(f)
	for _, query := range []string{`up`, `up{tenant=~".*",job="api"}`, `{tenant="other"}`, `sum(rate(errors_total[5m])) / sum(rate(requests_total[5m]))`, `up + on(job) group_left(version) target_info`, `sum_over_time(up[1h:5m] @ 123 offset 1m)`, `1 + 2`, `info(up)`, `rate(`} {
		f.Add(query, "prod-west")
	}
	f.Add("up", "west\"\\\n&query=other")
	f.Fuzz(func(t *testing.T, query, tenant string) {
		if len(query) > 64<<10 || tenant == "" || len(tenant) > 4096 || !utf8.ValidString(tenant) {
			t.Skip()
		}
		inputs := &processor.Inputs{Attributes: map[string]any{"tenant": tenant}}
		updated, err := p.rewrite(t.Context(), query, inputs)
		if err != nil {
			if updated != "" {
				t.Fatal("rejection returned an intermediate query")
			}
			return
		}
		before, err := parser.NewParser(parser.Options{}).ParseExpr(query)
		if err != nil {
			t.Fatal("accepted an invalid query")
		}
		count := 0
		parser.Inspect(before, func(node parser.Node, _ []parser.Node) error {
			if _, ok := node.(*parser.VectorSelector); ok {
				count++
			}
			return nil
		})
		if scopedSelectors(t, updated, tenant) != count {
			t.Fatal("mutation changed the number of selectors")
		}
		again, err := p.rewrite(t.Context(), updated, inputs)
		if err != nil || again != updated {
			t.Fatal("query mutation is not idempotent")
		}
	})
}

func FuzzFormPolicy(f *testing.F) {
	p := fuzzProcessor(f)
	for _, form := range []string{`query=up`, `query=up%7Btenant%3D%22other%22%7D&timeout=1%73&custom=a%20b`, `query=up&query=down`, `query=%ZZ`, `timeout=1s`, `query=1+%2B+2`} {
		f.Add(form)
	}
	f.Fuzz(func(t *testing.T, form string) {
		if len(form) > 64<<10 {
			t.Skip()
		}
		r, result := p.ProcessHeaders(t.Context(), processor.Headers{
			Method: "POST", Path: "/api/v1/query", Buffered: true,
			ContentType: "application/x-www-form-urlencoded",
		}, &processor.Inputs{Attributes: map[string]any{"tenant": "prod-west"}})
		if r == nil || result.Rejection != nil || result.Body != nil || result.Path != "" {
			t.Fatal("unexpected form headers result")
		}
		result = r.ProcessBody(t.Context(), []byte(form))
		if result.Rejection != nil {
			if result.Body != nil || result.Path != "" {
				t.Fatal("rejection returned a partial mutation")
			}
			return
		}
		updated := form
		if result.Body != nil {
			updated = string(result.Body)
		}
		parameters, err := url.ParseQuery(updated)
		if err != nil || len(parameters["query"]) != 1 || strings.TrimSpace(parameters.Get("query")) == "" {
			t.Fatal("accepted an invalid or ambiguous form query")
		}
		if !reflect.DeepEqual(unrelatedForm(form), unrelatedForm(updated)) {
			t.Fatal("mutation changed unrelated form bytes")
		}
		scopedSelectors(t, parameters.Get("query"), "prod-west")
	})
}

func fuzzProcessor(f *testing.F) *Processor {
	f.Helper()
	p, err := NewProcessor(&api.PrometheusPolicy{Policies: []api.QueryPolicy{{
		Name: "tenant", Match: "true", Mode: "replace",
		Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=", FromAttribute: "tenant"}},
	}}})
	if err != nil {
		f.Fatal(err)
	}
	return p
}

func scopedSelectors(t *testing.T, query, tenant string) int {
	t.Helper()
	expr, err := parser.NewParser(parser.Options{}).ParseExpr(query)
	if err != nil {
		t.Fatalf("mutation returned an invalid query: %v", err)
	}
	count := 0
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		selector, ok := node.(*parser.VectorSelector)
		if !ok {
			return nil
		}
		count++
		constraints := 0
		for _, matcher := range selector.LabelMatchers {
			if matcher.Name == "tenant" {
				constraints++
				if matcher.Type != labels.MatchEqual || matcher.Value != tenant {
					t.Fatal("selector escaped the configured tenant")
				}
			}
		}
		if constraints != 1 {
			t.Fatal("expected exactly one tenant equality per selector")
		}
		return nil
	})
	return count
}

func unrelatedForm(form string) []string {
	var result []string
	for part := range strings.SplitSeq(form, "&") {
		key, _, _ := strings.Cut(part, "=")
		if key, _ = url.QueryUnescape(key); key != "query" {
			result = append(result, part)
		}
	}
	return result
}
