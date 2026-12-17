package processor

import (
	"context"
	"errors"

	"github.com/prometheus/prometheus/model/labels"

	"obs-transform/internal/pkg/expression"
	"obs-transform/pkg/api"
)

var (
	ErrAttributes = errors.New("invalid processing attributes")
	ErrJWT        = errors.New("invalid verified JWT payload")
)

// Policy is a compiled request predicate and its matcher bindings.
type Policy struct {
	Name, Mode string
	match      *expression.Program
	bindings   []api.MatcherBinding
}

type Evaluation struct {
	Outcome  string
	Matchers []*labels.Matcher
}

func CompilePolicies(config *api.BackendPolicy) ([]Policy, error) {
	if err := config.Valid(); err != nil {
		return nil, err
	}
	policies := make([]Policy, 0, len(config.Policies))
	for _, step := range config.Policies {
		program, err := expression.Compile(step.Match)
		if err != nil {
			return nil, err
		}
		mode := step.Mode
		if mode == "" {
			mode = "append"
		}
		policies = append(policies, Policy{step.Name, mode, program, append([]api.MatcherBinding(nil), step.Matchers...)})
	}
	return policies, nil
}

func (p Policy) Evaluate(ctx context.Context, inputs *Inputs) (Evaluation, error) {
	if p.match.Uses("jwt") && inputs != nil && inputs.JWTError != nil {
		return Evaluation{Outcome: "jwt_error"}, ErrJWT
	}
	bound := expression.Inputs{}
	if inputs != nil {
		bound = expression.Inputs{JWT: inputs.JWT, Attributes: inputs.Attributes, Envoy: inputs.Envoy}
	}
	matched, err := p.match.Eval(ctx, bound)
	if err != nil {
		return Evaluation{Outcome: "evaluation_error"}, err
	}
	if !matched {
		return Evaluation{Outcome: "not_matched"}, nil
	}
	matchers, err := ResolveMatchers(p.bindings, inputs)
	if err != nil {
		outcome := "matcher_error"
		if errors.Is(err, ErrAttributes) {
			outcome = "attribute_error"
		}
		return Evaluation{Outcome: outcome}, err
	}
	return Evaluation{Outcome: "applied", Matchers: matchers}, nil
}

func ResolveMatchers(bindings []api.MatcherBinding, inputs *Inputs) ([]*labels.Matcher, error) {
	resolved := make([]*labels.Matcher, 0, len(bindings))
	for _, binding := range bindings {
		var value string
		if binding.Value == nil {
			var ok bool
			value, ok = inputs.Attribute(binding.FromAttribute)
			if !ok {
				return nil, ErrAttributes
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

// MergeMatchers preserves order and removes duplicate matcher triples.
func MergeMatchers(current, required []*labels.Matcher, mode string) []*labels.Matcher {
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
	result := make([]*labels.Matcher, 0, len(current)+len(required))
	add := func(matcher *labels.Matcher) {
		key := triple{matcher.Name, matcher.Type, matcher.Value}
		if !seen[key] {
			result = append(result, matcher)
			seen[key] = true
		}
	}
	for _, matcher := range current {
		if !replaced[matcher.Name] {
			add(matcher)
		}
	}
	for _, matcher := range required {
		add(matcher)
	}
	return result
}
