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

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
)

var errQuery = errors.New("invalid Loki query")

type policy struct {
	processor.Policy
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

func (p policy) run(ctx context.Context, query *queryState, inputs *processor.Inputs, index int) error {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "loki.policy."+p.Name)
	defer span.End()
	span.SetAttributes(
		attribute.String("policy.name", p.Name),
		attribute.Int("policy.index", index),
		attribute.String("policy.mode", p.Mode),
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
	recordPolicy(ctx, span, p.Name, result, err, elapsed)
	return err
}

func (p policy) apply(ctx context.Context, query *queryState, inputs *processor.Inputs) (processor.Evaluation, error) {
	result, err := p.Evaluate(ctx, inputs)
	if err != nil || result.Outcome != "applied" {
		return result, err
	}
	for _, selector := range query.selectors {
		enforce(selector, result.Matchers, p.Mode)
	}
	query.changed = query.changed || len(query.selectors) != 0
	return result, nil
}

func enforce(selector *syntax.MatchersExpr, required []*labels.Matcher, mode string) {
	selector.Mts = processor.MergeMatchers(selector.Mts, required, mode)
}
