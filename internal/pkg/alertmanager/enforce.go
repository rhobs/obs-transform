package alertmanager

import (
	"github.com/prometheus-community/prom-label-proxy/injectproxy"
	amlabels "github.com/prometheus/alertmanager/pkg/labels"
	promlabels "github.com/prometheus/prometheus/model/labels"
)

// enforce delegates matcher replacement to prom-label-proxy.
func enforce(targets []*amlabels.Matcher, required []Label) ([]*amlabels.Matcher, error) {
	converted := make([]*promlabels.Matcher, 0, len(targets))
	originals := make(map[*promlabels.Matcher]*amlabels.Matcher, len(targets))
	for _, target := range targets {
		matcher, err := promlabels.NewMatcher(promlabels.MatchType(target.Type), target.Name, target.Value)
		if err != nil {
			return nil, err
		}
		converted = append(converted, matcher)
		originals[matcher] = target
	}
	injected := make([]*promlabels.Matcher, 0, len(required))
	positions := make(map[*promlabels.Matcher]int, len(required))
	for i, label := range required {
		matcher, err := promlabels.NewMatcher(promlabels.MatchEqual, label.Name, label.Value)
		if err != nil {
			return nil, err
		}
		injected = append(injected, matcher)
		positions[matcher] = i
	}
	result, err := injectproxy.NewPromQLEnforcer(false, injected...).EnforceMatchers(converted)
	if err != nil {
		return nil, err
	}
	// Preserve caller matcher objects and configuration order for stable output.
	out := make([]*amlabels.Matcher, 0, len(result))
	ordered := make([]*amlabels.Matcher, len(required))
	for _, matcher := range result {
		if original, ok := originals[matcher]; ok {
			out = append(out, original)
		} else {
			ordered[positions[matcher]] = &amlabels.Matcher{Type: amlabels.MatchType(matcher.Type), Name: matcher.Name, Value: matcher.Value}
		}
	}
	return append(out, ordered...), nil
}
