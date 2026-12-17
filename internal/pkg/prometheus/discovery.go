package prometheus

import (
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	"obs-transform/internal/pkg/processor"
)

func discoveryProcessor(policies []processor.Policy) processor.Discovery {
	return processor.Discovery{
		APIPath: "/api/v1", LabelParameter: "match[]", PostLabels: true, Policies: policies,
		ParseSelector: parseDiscoverySelector,
		FormatSelector: func(matchers []*labels.Matcher) string {
			return (&parser.VectorSelector{LabelMatchers: matchers}).String()
		},
	}
}

func parseDiscoverySelector(value string) ([]*labels.Matcher, error) {
	matchers, err := parser.NewParser(parser.Options{}).ParseMetricSelector(value)
	if err != nil {
		return nil, err
	}
	for _, matcher := range matchers {
		if !matcher.Matches("") {
			return matchers, nil
		}
	}
	return nil, processor.ErrSelector
}
