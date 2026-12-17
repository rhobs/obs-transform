package alertmanager

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/prometheus/alertmanager/matcher/parse"
	promlabels "github.com/prometheus/prometheus/model/labels"
)

func TestFilterEscaping(t *testing.T) {
	value := "payments\"}\\\n&filter=tenant=other"
	target, _ := url.ParseRequestURI(`/api/v2/alerts?filter=%22scope%20name%22!%3D%22old%22&other=a%2Bb`)
	path, err := FilterPath(target, replacement("scope name", value))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := url.ParseRequestURI(path)
	filters := result.Query()["filter"]
	if len(filters) != 1 || !strings.Contains(path, "other=a%2Bb") {
		t.Fatal(path)
	}
	matcher, err := parse.Matcher(filters[0])
	if err != nil || matcher.Name != "scope name" || matcher.Value != value {
		t.Fatalf("matcher = %v, error = %v", matcher, err)
	}
}

func TestMalformedFilters(t *testing.T) {
	for _, query := range []string{"filter=%ZZ", "filter=broken", "filter=a=1;filter=tenant=other", "filter="} {
		target := &url.URL{Path: "/api/v2/alerts", RawQuery: query}
		if _, err := FilterPath(target, replacement("tenant", "prod")); err == nil {
			t.Errorf("accepted malformed query %q", query)
		}
	}
}

func TestSilenceStructures(t *testing.T) {
	for _, body := range []string{"null", "[]", `{"matchers":null}`, `{"matchers":[null]}`, `{"matchers":[{}]}`, `{"matchers":[{"name":42}]}`, `{"Matchers":[]}`, `{} {}`} {
		if _, err := Body(Silence, []byte(body), replacement("tenant", "prod")); err == nil {
			t.Errorf("accepted malformed silence %s", body)
		}
	}
	for _, scenario := range []struct {
		operation Operation
		body      string
	}{
		{Alerts, `[{}]`}, {Silence, `{}`},
	} {
		result, err := Body(scenario.operation, []byte(scenario.body), replacement("tenant", "prod"))
		if err != nil || !json.Valid(result) || !strings.Contains(string(result), `"prod"`) {
			t.Fatalf("missing containers: result = %s, error = %v", result, err)
		}
	}
}

func TestAlertStructures(t *testing.T) {
	for _, body := range []string{"null", "[null]", `[{"labels":null}]`, `[{"Labels":{}}]`} {
		if _, err := Body(Alerts, []byte(body), replacement("tenant", "prod")); err == nil {
			t.Errorf("accepted malformed alerts %s", body)
		}
	}
}

func equalityMatchers(pairs ...string) []*promlabels.Matcher {
	matchers := make([]*promlabels.Matcher, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		matchers = append(matchers, promlabels.MustNewMatcher(promlabels.MatchEqual, pairs[i], pairs[i+1]))
	}
	return matchers
}

func replacement(name, value string) []transformation {
	return []transformation{{mode: "replace", matchers: equalityMatchers(name, value)}}
}

func TestSilencePipelineIdempotence(t *testing.T) {
	policies := []transformation{
		{mode: "replace", matchers: equalityMatchers("tenant", "prod", "namespace", "payments")},
		{mode: "replace", matchers: equalityMatchers("environment", "production")},
		{mode: "append", matchers: []*promlabels.Matcher{promlabels.MustNewMatcher(promlabels.MatchRegexp, "alertname", "High.*")}},
	}
	body := []byte(`{"comment":"keep","matchers":[{"name":"severity","value":"critical","isRegex":false,"extra":"keep"}]}`)
	first, err := Body(Silence, body, policies)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Body(Silence, first, policies)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("repeated policy application changed the silence: %s -> %s, %v", first, second, err)
	}
}
