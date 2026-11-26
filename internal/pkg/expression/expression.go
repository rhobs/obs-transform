// Package expression compiles reusable Boolean predicates over plain Go inputs.
package expression

import (
	"context"
	"errors"
	"fmt"

	"cel.dev/cel-go/cel"
)

const CostLimit uint64 = 10000

// Inputs contains the fixed inputs available to every predicate.
type Inputs struct {
	JWT, Attributes, Envoy map[string]any
}

// Program is safe to evaluate concurrently with independent inputs.
type Program struct {
	program cel.Program
	roots   map[string]bool
}

func Compile(source string) (*Program, error) {
	env, err := cel.NewEnv(
		cel.Variable("jwt", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("attributes", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("envoy", cel.MapType(cel.StringType, cel.DynType)),
	)
	if err != nil {
		return nil, err
	}
	checked, issues := env.Compile(source)
	if err := issues.Err(); err != nil {
		return nil, err
	}
	if !checked.OutputType().IsExactType(cel.BoolType) {
		return nil, errors.New("expression must return a Boolean")
	}
	program, err := env.Program(checked, cel.CostLimit(CostLimit), cel.InterruptCheckFrequency(100))
	if err != nil {
		return nil, err
	}
	roots := make(map[string]bool)
	for _, reference := range checked.NativeRep().ReferenceMap() {
		roots[reference.Name] = true
	}
	return &Program{program: program, roots: roots}, nil
}

// Uses reports whether a compiled expression references an input root.
func (p *Program) Uses(root string) bool { return p.roots[root] }

func (p *Program) Eval(ctx context.Context, inputs Inputs) (bool, error) {
	object := func(value map[string]any) map[string]any {
		if value == nil {
			return map[string]any{}
		}
		return value
	}
	result, _, err := p.program.ContextEval(ctx, map[string]any{
		"jwt": object(inputs.JWT), "attributes": object(inputs.Attributes), "envoy": object(inputs.Envoy),
	})
	if err != nil {
		return false, fmt.Errorf("evaluate expression: %w", err)
	}
	value, ok := result.Value().(bool)
	if !ok {
		return false, errors.New("expression did not return a Boolean")
	}
	return value, nil
}
