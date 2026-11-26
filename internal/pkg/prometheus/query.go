// Package prometheus applies ordered label policies to PromQL queries.
package prometheus

import (
	"context"
	"errors"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"obs_ext_proc/internal/pkg/expression"
	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

var (
	errAttributes = errors.New("invalid processing attributes")
	errJWT        = errors.New("invalid verified JWT payload")
	errQuery      = errors.New("invalid Prometheus query")
)

type policy struct {
	name, mode string
	match      *expression.Program
	matchers   []api.MatcherBinding
}

func (p *Processor) rewrite(ctx context.Context, query string, inputs *processor.Inputs) (string, error) {
	current, err := parser.NewParser(parser.Options{}).ParseExpr(query)
	if err != nil {
		return "", errQuery
	}
	var selectors []*parser.VectorSelector
	invalid := false
	parser.Inspect(current, func(node parser.Node, _ []parser.Node) error {
		if call, ok := node.(*parser.Call); ok && call.Func.Name == "info" {
			invalid = true
		}
		if selector, ok := node.(*parser.VectorSelector); ok {
			selectors = append(selectors, selector)
		}
		return nil
	})
	if invalid {
		return "", errQuery
	}
	bound := expression.Inputs{}
	if inputs != nil {
		bound = expression.Inputs{JWT: inputs.JWT, Attributes: inputs.Attributes, Envoy: inputs.Envoy}
	}
	changed := false
	for _, policy := range p.policies {
		if policy.match.Uses("jwt") && inputs != nil && inputs.JWTError != nil {
			return "", errJWT
		}
		stepCtx, span := otel.Tracer("obs_ext_proc/internal/pkg/prometheus").Start(ctx, "prometheus.policy")
		span.SetAttributes(attribute.String("policy.name", policy.name))
		matched, err := policy.match.Eval(stepCtx, bound)
		span.SetAttributes(attribute.Bool("policy.matched", matched))
		if err != nil {
			span.SetStatus(codes.Error, "policy evaluation failed")
			span.End()
			return "", err
		}
		if !matched {
			span.End()
			continue
		}
		matchers, err := resolveMatchers(policy.matchers, inputs)
		if err != nil {
			span.SetStatus(codes.Error, "matcher resolution failed")
			span.End()
			return "", err
		}
		for _, selector := range selectors {
			enforce(selector, matchers, policy.mode)
		}
		span.SetAttributes(attribute.Int("prometheus.enforced_labels", len(matchers)))
		span.End()
		changed = changed || len(selectors) != 0
	}
	if !changed {
		return query, nil
	}
	return current.String(), nil
}

func resolveMatchers(bindings []api.MatcherBinding, inputs *processor.Inputs) ([]*labels.Matcher, error) {
	resolved := make([]*labels.Matcher, 0, len(bindings))
	for _, binding := range bindings {
		var value string
		if binding.Value == nil {
			var ok bool
			value, ok = inputs.Attribute(binding.FromAttribute)
			if !ok {
				return nil, errAttributes
			}
		}
		matcher, err := binding.Resolve(value)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, matcher)
	}
	return resolved, nil
}

func enforce(selector *parser.VectorSelector, required []*labels.Matcher, mode string) {
	replaced := make(map[string]bool)
	if mode == "replace" {
		for _, matcher := range required {
			replaced[matcher.Name] = true
		}
		// The metric name is also a matcher and can be replaced by a policy.
		if replaced[labels.MetricName] {
			selector.Name = ""
		}
	}
	type triple struct {
		name     string
		operator labels.MatchType
		value    string
	}
	seen := make(map[triple]bool)
	result := make([]*labels.Matcher, 0, len(selector.LabelMatchers)+len(required))
	add := func(matcher *labels.Matcher) {
		key := triple{matcher.Name, matcher.Type, matcher.Value}
		if !seen[key] {
			result = append(result, matcher)
			seen[key] = true
		}
	}
	for _, matcher := range selector.LabelMatchers {
		if !replaced[matcher.Name] {
			add(matcher)
		}
	}
	for _, matcher := range required {
		add(matcher)
	}
	selector.LabelMatchers = result
}
