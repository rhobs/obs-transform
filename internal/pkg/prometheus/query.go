// Package prometheus applies ordered label policies to PromQL queries.
package prometheus

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"obs-transform/internal/pkg/observability"
	"obs-transform/internal/pkg/processor"
)

var errQuery = errors.New("invalid Prometheus query")

type policy struct {
	processor.Policy
}

type queryState struct {
	expr      parser.Expr
	selectors []*parser.VectorSelector
	original  string
	changed   bool
}

func (p *Processor) rewrite(ctx context.Context, query string, inputs *processor.Inputs) (string, error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "prometheus.rewrite_query")
	defer span.End()
	span.SetAttributes(attribute.Int("prometheus.policies", len(p.policies)))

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
	state := queryState{expr: current, selectors: selectors, original: query}
	for index, policy := range p.policies {
		err = policy.run(ctx, &state, inputs, index)
		if err != nil {
			return "", err
		}
	}
	updated := state.String()
	if state.changed {
		if _, err := parser.NewParser(parser.Options{}).ParseExpr(updated); err != nil {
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
	ctx, span := otel.Tracer(tracerName).Start(ctx, "prometheus.policy."+p.Name)
	defer span.End()
	span.SetAttributes(
		attribute.String("policy.name", p.Name),
		attribute.Int("policy.index", index),
		attribute.String("policy.mode", p.Mode),
		attribute.String("tenant.name", observability.Tenant(ctx)),
		attribute.Int("prometheus.selectors", len(query.selectors)),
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
			attribute.String("promql.before", before),
			attribute.String("promql.after", after),
			attribute.Bool("promql.changed", before != after),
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

func enforce(selector *parser.VectorSelector, required []*labels.Matcher, mode string) {
	if mode == "replace" {
		for _, matcher := range required {
			if matcher.Name == labels.MetricName {
				selector.Name = ""
			}
		}
	}
	selector.LabelMatchers = processor.MergeMatchers(selector.LabelMatchers, required, mode)
}
