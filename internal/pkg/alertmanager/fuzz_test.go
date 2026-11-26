package alertmanager

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/prometheus/alertmanager/matcher/parse"
	"github.com/prometheus/alertmanager/pkg/labels"
)

func FuzzAlertLabels(f *testing.F) {
	for _, body := range []string{`[{}]`, `[{"labels":{"tenant":"other","alertname":"Keep"},"extra":9007199254740993}]`, `[{"Labels":{}}]`, `null`, `[{"labels":null}]`} {
		f.Add([]byte(body), "prod-west")
	}
	f.Add([]byte(`[{}]`), "west\"\\\n&filter=tenant=other")
	f.Fuzz(func(t *testing.T, body []byte, tenant string) {
		if len(body) > 64<<10 || tenant == "" || len(tenant) > 4096 || !utf8.ValidString(tenant) {
			t.Skip()
		}
		updated, err := Body(Alerts, body, []Label{{Name: "tenant", Value: tenant}})
		if err != nil {
			return
		}
		var before, after []map[string]json.RawMessage
		if json.Unmarshal(body, &before) != nil || json.Unmarshal(updated, &after) != nil || len(before) != len(after) {
			t.Fatal("mutation changed the alert array structure")
		}
		for i, alert := range after {
			preservedFields(t, before[i], alert, "labels")
			var oldLabels, newLabels map[string]json.RawMessage
			if raw, ok := before[i]["labels"]; ok && json.Unmarshal(raw, &oldLabels) != nil {
				t.Fatal("accepted invalid labels")
			}
			if err := json.Unmarshal(alert["labels"], &newLabels); err != nil {
				t.Fatal(err)
			}
			preservedFields(t, oldLabels, newLabels, "tenant")
			var got string
			if json.Unmarshal(newLabels["tenant"], &got) != nil || got != tenant {
				t.Fatal("alert escaped the configured tenant")
			}
		}
	})
}

func FuzzSilenceMatchers(f *testing.F) {
	for _, body := range []string{`{}`, `{"id":"keep","comment":"keep","matchers":[{"name":"tenant","value":".*","isRegex":true},{"name":"severity","value":"critical","isRegex":false}]}`, `{"matchers":[{"name":"tenant","value":"other","isRegex":false,"isEqual":false}]}`, `{"Matchers":[]}`, `null`} {
		f.Add([]byte(body), "prod-west")
	}
	f.Add([]byte(`{}`), "west\"\\\n&filter=tenant=other")
	f.Fuzz(func(t *testing.T, body []byte, tenant string) {
		if len(body) > 64<<10 || tenant == "" || len(tenant) > 4096 || !utf8.ValidString(tenant) {
			t.Skip()
		}
		updated, err := Body(Silence, body, []Label{{Name: "tenant", Value: tenant}})
		if err != nil {
			return
		}
		var before, after map[string]json.RawMessage
		if json.Unmarshal(body, &before) != nil || json.Unmarshal(updated, &after) != nil {
			t.Fatal("mutation returned an invalid silence")
		}
		preservedFields(t, before, after, "matchers")
		var matchers []*labels.Matcher
		if err := json.Unmarshal(after["matchers"], &matchers); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, matcher := range matchers {
			if matcher.Name == "tenant" {
				count++
				if matcher.Type != labels.MatchEqual || matcher.Value != tenant {
					t.Fatal("silence escaped the configured tenant")
				}
			}
		}
		if count != 1 {
			t.Fatal("expected exactly one tenant equality matcher")
		}
		var oldMatchers, newMatchers []json.RawMessage
		if raw, ok := before["matchers"]; ok && json.Unmarshal(raw, &oldMatchers) != nil {
			t.Fatal("accepted invalid matchers")
		}
		if err := json.Unmarshal(after["matchers"], &newMatchers); err != nil {
			t.Fatal(err)
		}
		var want, got []any
		for i, raw := range oldMatchers {
			matcher := jsonValue(t, raw).(map[string]any)
			if matcher["name"] != "tenant" {
				want = append(want, jsonValue(t, oldMatchers[i]))
			}
		}
		for _, raw := range newMatchers {
			matcher := jsonValue(t, raw).(map[string]any)
			if matcher["name"] != "tenant" {
				got = append(got, matcher)
			}
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatal("mutation changed unrelated silence matchers")
		}
		again, err := Body(Silence, updated, []Label{{Name: "tenant", Value: tenant}})
		if err != nil || !bytes.Equal(updated, again) {
			t.Fatal("silence mutation is not idempotent")
		}
	})
}

func FuzzFilterPath(f *testing.F) {
	for _, query := range []string{"", `filter=tenant!%3Dother&filter=severity%3Dcritical&custom=a%20b`, `filter=tenant%3D~%22.*%22&filter=tenant%3Dother`, `filter=%ZZ`, `filter=broken`, `filter=a=1;filter=tenant=other`} {
		f.Add(query, "prod-west")
	}
	f.Add("", "west\"\\\n&filter=tenant=other")
	f.Fuzz(func(t *testing.T, query, tenant string) {
		if len(query) > 64<<10 || tenant == "" || len(tenant) > 4096 || !utf8.ValidString(tenant) {
			t.Skip()
		}
		target, err := url.ParseRequestURI("/alertmanager/api/v2/alerts?" + query)
		if err != nil {
			return
		}
		updated, err := FilterPath(target, []Label{{Name: "tenant", Value: tenant}})
		if err != nil {
			return
		}
		result, err := url.ParseRequestURI(updated)
		if err != nil || result.Path != target.Path || target.RawQuery != query {
			t.Fatal("mutation changed the path or original URL")
		}
		if !reflect.DeepEqual(unrelatedParameters(query), unrelatedParameters(result.RawQuery)) {
			t.Fatal("mutation changed unrelated query bytes")
		}
		count := 0
		for _, filter := range result.Query()["filter"] {
			matcher, err := parse.Matcher(filter)
			if err != nil {
				matcher, err = labels.ParseMatcher(filter)
			}
			if err != nil {
				t.Fatal("mutation returned an invalid filter")
			}
			if matcher.Name == "tenant" {
				count++
				if matcher.Type != labels.MatchEqual || matcher.Value != tenant {
					t.Fatal("filter escaped the configured tenant")
				}
			}
		}
		if count != 1 {
			t.Fatal("expected exactly one tenant equality filter")
		}
	})
}

func unrelatedParameters(query string) []string {
	var result []string
	if query != "" {
		for part := range strings.SplitSeq(query, "&") {
			key, _, _ := strings.Cut(part, "=")
			if key, _ = url.QueryUnescape(key); key != "filter" {
				result = append(result, part)
			}
		}
	}
	return result
}

func preservedFields(t *testing.T, before, after map[string]json.RawMessage, changed string) {
	t.Helper()
	for key, want := range before {
		if key == changed {
			continue
		}
		if !reflect.DeepEqual(jsonValue(t, want), jsonValue(t, after[key])) {
			t.Fatalf("mutation changed field %q", key)
		}
	}
}

func jsonValue(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
