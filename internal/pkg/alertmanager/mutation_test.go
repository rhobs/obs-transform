package alertmanager

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/prometheus/alertmanager/matcher/parse"
)

func TestFilterEscaping(t *testing.T) {
	value := "payments\"}\\\n&filter=tenant=other"
	target, _ := url.ParseRequestURI(`/api/v2/alerts?filter=%22scope%20name%22!%3D%22old%22&other=a%2Bb`)
	path, err := FilterPath(target, []Label{{Name: "scope name", Value: value}})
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
		if _, err := FilterPath(target, []Label{{Name: "tenant", Value: "prod"}}); err == nil {
			t.Errorf("accepted malformed query %q", query)
		}
	}
}

func TestSilenceStructures(t *testing.T) {
	for _, body := range []string{"null", "[]", `{"matchers":null}`, `{"matchers":[null]}`, `{"matchers":[{}]}`, `{"matchers":[{"name":42}]}`, `{"Matchers":[]}`, `{} {}`} {
		if _, err := Body(Silence, []byte(body), []Label{{Name: "tenant", Value: "prod"}}); err == nil {
			t.Errorf("accepted malformed silence %s", body)
		}
	}
	for _, scenario := range []struct {
		operation Operation
		body      string
	}{
		{Alerts, `[{}]`}, {Silence, `{}`},
	} {
		result, err := Body(scenario.operation, []byte(scenario.body), []Label{{Name: "tenant", Value: "prod"}})
		if err != nil || !json.Valid(result) || !strings.Contains(string(result), `"prod"`) {
			t.Fatalf("missing containers: result = %s, error = %v", result, err)
		}
	}
}

func TestAlertStructures(t *testing.T) {
	for _, body := range []string{"null", "[null]", `[{"labels":null}]`, `[{"Labels":{}}]`} {
		if _, err := Body(Alerts, []byte(body), []Label{{Name: "tenant", Value: "prod"}}); err == nil {
			t.Errorf("accepted malformed alerts %s", body)
		}
	}
}
