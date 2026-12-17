package alertmanager

import (
	amlabels "github.com/prometheus/alertmanager/pkg/labels"
	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/processor"
)

type transformation struct {
	mode     string
	matchers []*labels.Matcher
}

func applyPolicies(current []*labels.Matcher, policies []transformation) []*labels.Matcher {
	for _, policy := range policies {
		current = processor.MergeMatchers(current, policy.matchers, policy.mode)
	}
	return current
}

func enforce(targets []*amlabels.Matcher, policies []transformation) ([]*amlabels.Matcher, error) {
	converted := make([]*labels.Matcher, 0, len(targets))
	originals := make(map[*labels.Matcher]*amlabels.Matcher, len(targets))
	for _, target := range targets {
		matcher, err := labels.NewMatcher(labels.MatchType(target.Type), target.Name, target.Value)
		if err != nil {
			return nil, err
		}
		converted = append(converted, matcher)
		originals[matcher] = target
	}
	result := applyPolicies(converted, policies)
	scope := applyPolicies(nil, policies)
	positions := make(map[string]int, len(scope))
	for i, matcher := range scope {
		positions[matcher.String()] = i
	}
	out := make([]*amlabels.Matcher, 0, len(result))
	ordered := make([]*amlabels.Matcher, len(scope))
	for _, matcher := range result {
		converted := originals[matcher]
		if converted == nil {
			converted = &amlabels.Matcher{Type: amlabels.MatchType(matcher.Type), Name: matcher.Name, Value: matcher.Value}
		}
		if index, ok := positions[matcher.String()]; ok {
			ordered[index] = converted
		} else {
			out = append(out, converted)
		}
	}
	// Keep policy matcher order stable across repeated silence updates.
	return append(out, ordered...), nil
}
