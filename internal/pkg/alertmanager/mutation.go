// Package alertmanager transforms label-bearing Alertmanager v2 requests.
package alertmanager

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/prometheus/alertmanager/matcher/parse"
	"github.com/prometheus/alertmanager/pkg/labels"
	promlabels "github.com/prometheus/prometheus/model/labels"
)

var errAlertMatchers = errors.New("alert labels require one equality value per name")

// Operation identifies the supported request transformation.
type Operation int

const (
	None Operation = iota
	Filters
	Alerts
	Silence
	SilenceResource
)

// Match selects only the standard Alertmanager v2 paths and methods.
func Match(method, path string) Operation {
	switch {
	case (method == "GET" || method == "HEAD") && (path == "/api/v2/alerts" || path == "/api/v2/alerts/groups" || path == "/api/v2/silences"):
		return Filters
	case method == "POST" && path == "/api/v2/alerts":
		return Alerts
	case method == "POST" && path == "/api/v2/silences":
		return Silence
	case (method == "GET" || method == "HEAD" || method == "DELETE") && strings.HasPrefix(path, "/api/v2/silence/") && silenceIDPattern.MatchString(strings.TrimPrefix(path, "/api/v2/silence/")):
		return SilenceResource
	default:
		return None
	}
}

func matchPath(method, path string, prefixes []string) (Operation, string) {
	if prefixes == nil {
		return Match(method, path), path
	}
	for _, prefix := range prefixes {
		if candidate, ok := strings.CutPrefix(path, prefix); ok {
			if operation := Match(method, candidate); operation != None {
				return operation, candidate
			}
		}
	}
	return None, ""
}

// FilterPath replaces protected filters while preserving unrelated query bytes.
func FilterPath(target *url.URL, policies []transformation) (string, error) {
	if _, err := url.ParseQuery(target.RawQuery); err != nil {
		return "", errors.New("invalid query parameters")
	}
	type queryPart struct {
		raw     string
		matcher *labels.Matcher
	}
	var original []queryPart
	var targets []*labels.Matcher
	if target.RawQuery != "" {
		for part := range strings.SplitSeq(target.RawQuery, "&") {
			entry := queryPart{raw: part}
			key, value, _ := strings.Cut(part, "=")
			key, _ = url.QueryUnescape(key)
			if key == "filter" {
				value, _ = url.QueryUnescape(value)
				matcher, err := parse.Matcher(value)
				if err != nil {
					matcher, err = labels.ParseMatcher(value)
				}
				if err != nil {
					return "", errors.New("invalid filter matcher")
				}
				entry.matcher = matcher
				targets = append(targets, matcher)
			}
			original = append(original, entry)
		}
	}
	result, err := enforce(targets, policies)
	if err != nil {
		return "", err
	}
	retained := make(map[*labels.Matcher]bool, len(result))
	for _, matcher := range result {
		retained[matcher] = true
	}
	var parts []string
	for _, part := range original {
		if part.matcher == nil || retained[part.matcher] {
			parts = append(parts, part.raw)
			delete(retained, part.matcher)
		}
	}
	for _, matcher := range result {
		if retained[matcher] {
			parts = append(parts, "filter="+url.QueryEscape(matcher.String()))
		}
	}
	copy := *target
	copy.RawQuery = strings.Join(parts, "&")
	return copy.RequestURI(), nil
}

// Body preserves unknown JSON fields and number representations.
func Body(operation Operation, body []byte, policies []transformation) ([]byte, error) {
	switch operation {
	case Alerts:
		var alerts []json.RawMessage
		if err := json.Unmarshal(body, &alerts); err != nil || alerts == nil {
			return nil, errors.New("expected an alert array")
		}
		for i, raw := range alerts {
			object, err := jsonObject(raw)
			if err != nil {
				return nil, err
			}
			if err := canonicalField(object, "labels"); err != nil {
				return nil, err
			}
			values := map[string]json.RawMessage{}
			if raw, ok := object["labels"]; ok {
				values, err = jsonObject(raw)
				if err != nil {
					return nil, err
				}
			}
			targets := make([]*promlabels.Matcher, 0, len(values))
			for name, raw := range values {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return nil, err
				}
				matcher, err := promlabels.NewMatcher(promlabels.MatchEqual, name, value)
				if err != nil {
					return nil, err
				}
				targets = append(targets, matcher)
			}
			assigned := make(map[string]string)
			for _, matcher := range applyPolicies(targets, policies) {
				if matcher.Type != promlabels.MatchEqual {
					return nil, errAlertMatchers
				}
				if value, exists := assigned[matcher.Name]; exists && value != matcher.Value {
					return nil, errAlertMatchers
				}
				assigned[matcher.Name] = matcher.Value
				values[matcher.Name], _ = json.Marshal(matcher.Value)
			}
			object["labels"], _ = json.Marshal(values)
			alerts[i], _ = json.Marshal(object)
		}
		return json.Marshal(alerts)
	case Silence:
		object, err := jsonObject(body)
		if err != nil {
			return nil, err
		}
		if err := canonicalField(object, "matchers"); err != nil {
			return nil, err
		}
		matchers := []json.RawMessage{}
		if raw, ok := object["matchers"]; ok {
			if err := json.Unmarshal(raw, &matchers); err != nil || matchers == nil {
				return nil, errors.New("expected a matcher array")
			}
		}
		var targets []*labels.Matcher
		original := make(map[*labels.Matcher]json.RawMessage, len(matchers))
		for _, raw := range matchers {
			object, err := jsonObject(raw)
			if err != nil {
				return nil, err
			}
			for _, field := range []string{"name", "value", "isRegex", "isEqual"} {
				if err := canonicalField(object, field); err != nil {
					return nil, err
				}
			}
			matcher := &labels.Matcher{}
			if err := json.Unmarshal(raw, matcher); err != nil || matcher.Name == "" {
				return nil, errors.New("invalid silence matcher")
			}
			targets = append(targets, matcher)
			original[matcher] = raw
		}
		result, err := enforce(targets, policies)
		if err != nil {
			return nil, err
		}
		kept := make([]json.RawMessage, 0, len(result))
		for _, matcher := range result {
			raw, ok := original[matcher]
			if !ok {
				raw, err = json.Marshal(matcher)
				if err != nil {
					return nil, err
				}
			}
			kept = append(kept, raw)
		}
		object["matchers"], _ = json.Marshal(kept)
		return json.Marshal(object)
	default:
		return nil, errors.New("unsupported body operation")
	}
}

func jsonObject(raw []byte) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("expected a JSON object")
	}
	return object, nil
}

func canonicalField(object map[string]json.RawMessage, name string) error {
	for key := range object {
		if key != name && strings.EqualFold(key, name) {
			return errors.New("ambiguous JSON field casing")
		}
	}
	return nil
}
