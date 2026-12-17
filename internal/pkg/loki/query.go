// Package loki applies ordered label policies to LogQL queries.
package loki

import (
	"context"
	"errors"
	"time"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"obs-transform/internal/pkg/expression"
	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

var (
	errAttributes = errors.New("invalid processing attributes")
	errJWT        = errors.New("invalid verified JWT payload")
	errQuery      = errors.New("invalid Loki query")
)

type policy struct {
	name, mode string
	match      *expression.Program
	matchers   []api.MatcherBinding
}

type queryState struct {
	expr      syntax.Expr
	selectors []*syntax.MatchersExpr
	original  string
	changed   bool
}

func (p *Processor) rewrite(ctx context.Context, query string, inputs *processor.Inputs) (string, error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "loki.rewrite_query")
	defer span.End()
	span.SetAttributes(attribute.Int("loki.policies", len(p.policies)))

	updated, err := p.runQuery(ctx, query, inputs)
	if err != nil {
		errorType := "policy_error"
		if errors.Is(err, errQuery) {
			errorType = "invalid_query"
		}
		span.SetAttributes(semconv.ErrorTypeKey.String(errorType))
		span.SetStatus(codes.Error, "query rewriting failed")
	}
	return updated, err
}

func (p *Processor) runQuery(ctx context.Context, query string, inputs *processor.Inputs) (string, error) {
	current, err := syntax.ParseExpr(query)
	if err != nil {
		return "", errQuery
	}
	var selectors []*syntax.MatchersExpr
	current.Walk(func(node syntax.Expr) bool {
		if selector, ok := node.(*syntax.MatchersExpr); ok {
			selectors = append(selectors, selector)
		}
		return true
	})
	state := queryState{expr: current, selectors: selectors, original: query}
	for index, policy := range p.policies {
		err = policy.run(ctx, &state, inputs, index)
		if err != nil {
			return "", err
		}
	}
	updated := state.String()
	if state.changed {
		if _, err := syntax.ParseExpr(updated); err != nil {
			return "", errQuery
		}
	}
	return updated, nil
}

func (q queryState) String() string {
	if q.changed {
		return q.expr.String()
	}
	return q.original
}

type policyResult struct {
	outcome      string
	matcherCount int
}

func (p policy) run(ctx context.Context, query *queryState, inputs *processor.Inputs, index int) error {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "loki.policy."+p.name)
	defer span.End()
	span.SetAttributes(
		attribute.String("policy.name", p.name),
		attribute.Int("policy.index", index),
		attribute.String("policy.mode", p.mode),
		attribute.String("tenant.name", observability.Tenant(ctx)),
		attribute.Int("loki.selectors", len(query.selectors)),
	)
	var before string
	if span.IsRecording() {
		before = query.String()
	}

	started := time.Now()
	result, err := p.apply(ctx, query, inputs)
	elapsed := time.Since(started)

	if span.IsRecording() {
		after := query.String()
		span.SetAttributes(
			attribute.String("logql.before", before),
			attribute.String("logql.after", after),
			attribute.Bool("logql.changed", before != after),
		)
	}
	recordPolicy(ctx, span, p.name, result, err, elapsed)
	return err
}

func (p policy) apply(ctx context.Context, query *queryState, inputs *processor.Inputs) (policyResult, error) {
	if p.match.Uses("jwt") && inputs != nil && inputs.JWTError != nil {
		return policyResult{outcome: "jwt_error"}, errJWT
	}
	bound := expression.Inputs{}
	if inputs != nil {
		bound = expression.Inputs{JWT: inputs.JWT, Attributes: inputs.Attributes, Envoy: inputs.Envoy}
	}
	matched, err := p.match.Eval(ctx, bound)
	if err != nil {
		return policyResult{outcome: "evaluation_error"}, err
	}
	if !matched {
		return policyResult{outcome: "not_matched"}, nil
	}

	matchers, err := resolveMatchers(p.matchers, inputs)
	if err != nil {
		if errors.Is(err, errAttributes) {
			return policyResult{outcome: "attribute_error"}, err
		}
		return policyResult{outcome: "matcher_error"}, err
	}
	for _, selector := range query.selectors {
		enforce(selector, matchers, p.mode)
	}
	query.changed = query.changed || len(query.selectors) != 0
	return policyResult{outcome: "applied", matcherCount: len(matchers)}, nil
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

func enforce(selector *syntax.MatchersExpr, required []*labels.Matcher, mode string) {
	replaced := make(map[string]bool)
	if mode == "replace" {
		for _, matcher := range required {
			replaced[matcher.Name] = true
		}
	}
	type triple struct {
		name     string
		operator labels.MatchType
		value    string
	}
	seen := make(map[triple]bool)
	result := make([]*labels.Matcher, 0, len(selector.Mts)+len(required))
	add := func(matcher *labels.Matcher) {
		key := triple{matcher.Name, matcher.Type, matcher.Value}
		if !seen[key] {
			result = append(result, matcher)
			seen[key] = true
		}
	}
	for _, matcher := range selector.Mts {
		if !replaced[matcher.Name] {
			add(matcher)
		}
	}
	for _, matcher := range required {
		add(matcher)
	}
	selector.Mts = result
}
