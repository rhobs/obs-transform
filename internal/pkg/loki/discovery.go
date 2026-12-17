package loki

import (
	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/processor"
)

func discoveryProcessor(policies []processor.Policy) processor.Discovery {
	return processor.Discovery{
		APIPath: "/loki/api/v1", LabelParameter: "query", Policies: policies,
		ParseSelector: func(value string) ([]*labels.Matcher, error) {
			return syntax.ParseMatchers(value, true)
		},
		FormatSelector: syntax.MatchersString,
	}
}
