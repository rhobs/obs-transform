package processor_test

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func FuzzDiscoverySelectors(f *testing.F) {
	var handlers []processor.Processor
	for _, backend := range discoveryBackends {
		handlers = append(handlers, discoveryProcessor(f, backend, api.Policy{
			Name: "scope", Match: "true", Mode: "replace",
			Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=", FromAttribute: "tenant"}},
		}))
	}
	for _, seed := range []struct {
		query, form string
		mode        byte
	}{
		{"", "", 0},
		{"query=%7Bapp%3D%22api%22%7D", "", 1},
		{"match%5B%5D=up&match%5B%5D=down&start=1%2e0", "", 2},
		{"match%5B%5D=%7Bapp%3D%22api%22%7D", "match%5B%5D=%7Btenant%3D%22other%22%7D&other=a%20b", 7},
		{"match%5B%5D=up", "match%5B%5D=down", 6},
		{"query=&query=%7Bapp%3D%22api%22%7D", "", 1},
		{"match%5B%5D=%ZZ", "", 2},
	} {
		f.Add(seed.query, seed.form, "west", seed.mode)
	}
	f.Fuzz(func(t *testing.T, query, form, tenant string, mode byte) {
		if len(query)+len(form) > 64<<10 || len(tenant) > 4096 || !utf8.ValidString(tenant) {
			t.Skip()
		}
		index := int(mode % 2)
		backend := discoveryBackends[index]
		endpoint, key := "/labels", backend.key
		if mode&2 != 0 {
			endpoint, key = "/series", "match[]"
		}
		method := "GET"
		if mode&4 != 0 && (endpoint == "/series" || backend.postLabels) {
			method = "POST"
		} else {
			form = ""
		}
		path := backend.base + endpoint + "?" + query
		inputs := &processor.Inputs{Attributes: map[string]any{"tenant": tenant}}
		r, result := processDiscovery(t.Context(), handlers[index], method, path, form, inputs)
		if r == nil {
			if _, err := url.ParseRequestURI(path); err == nil || !reflect.DeepEqual(result, processor.Result{}) {
				t.Fatal("valid discovery endpoint did not match")
			}
			return
		}
		if result.Rejection != nil {
			if result.Path != "" || result.Body != nil {
				t.Fatal("rejection returned a partial mutation")
			}
			return
		}
		values := discoveryValues(t, result, path, form, key)
		if len(values) == 0 {
			t.Fatal("discovery request escaped its policy")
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
					if matcher.Type != labels.MatchEqual || matcher.Value != tenant {
						t.Fatal("selector escaped the configured tenant")
					}
				}
			}
			if count != 1 {
				t.Fatal("expected one tenant equality per selector")
			}
		}
		updatedQuery, updatedForm := query, form
		if result.Path != "" {
			target, err := url.ParseRequestURI(result.Path)
			if err != nil {
				t.Fatal(err)
			}
			updatedQuery = target.RawQuery
			path = result.Path
		}
		if result.Body != nil {
			updatedForm = string(result.Body)
		}
		if !reflect.DeepEqual(unrelatedDiscovery(query, key), unrelatedDiscovery(updatedQuery, key)) ||
			!reflect.DeepEqual(unrelatedDiscovery(form, key), unrelatedDiscovery(updatedForm, key)) {
			t.Fatal("mutation changed unrelated parameters")
		}
		_, again := processDiscovery(t.Context(), handlers[index], method, path, updatedForm, inputs)
		if again.Rejection != nil || again.Path != "" || again.Body != nil {
			t.Fatal("discovery mutation is not idempotent")
		}
	})
}

func unrelatedDiscovery(raw, name string) []string {
	var parts []string
	if raw == "" {
		return nil
	}
	for part := range strings.SplitSeq(raw, "&") {
		key, _, _ := strings.Cut(part, "=")
		if decoded, _ := url.QueryUnescape(key); decoded != name {
			parts = append(parts, part)
		}
	}
	return parts
}
