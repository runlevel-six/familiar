// SPDX-License-Identifier: Apache-2.0

// Package celcond compiles rule conditions as CEL expressions (cel-go). Kept
// as the alternative backend behind the same contract (ADR-0002): the parity
// tests run the baseline cases through it and through pred.
package celcond

import (
	"encoding/json"
	"errors"
	"fmt"

	"cel.dev/cel-go/cel"

	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
)

// Backend type-checks expressions to bool at load and enforces a runtime
// cost limit. Fact objects are map(string, dyn): CEL can't check field names
// against the schema without declared struct types (a known limitation).
type Backend struct {
	env       *cel.Env
	costLimit uint64
}

func New(costLimit uint64) (*Backend, error) {
	obj := cel.MapType(cel.StringType, cel.DynType)
	var opts []cel.EnvOption
	for _, v := range []string{"principal", "assignment", "resource", "artifact", "verification",
		"environment", "context", "destination", "grant", "skill", "template", "data"} {
		opts = append(opts, cel.Variable(v, obj))
	}
	opts = append(opts, cel.Variable("action", cel.StringType))
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, err
	}
	return &Backend{env: env, costLimit: costLimit}, nil
}

func (b *Backend) Name() string { return "cel" }

func (b *Backend) Compile(raw json.RawMessage, _ *policy.CompileEnv) (policy.Condition, error) {
	src := "true"
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &src); err != nil {
			return nil, errors.New("CEL condition must be a JSON string")
		}
	}
	ast, iss := b.env.Compile(src)
	if iss.Err() != nil {
		return nil, iss.Err()
	}
	if !ast.OutputType().IsExactType(cel.BoolType) {
		return nil, fmt.Errorf("condition is %s, not bool", ast.OutputType())
	}
	prg, err := b.env.Program(ast, cel.CostLimit(b.costLimit), cel.EvalOptions(cel.OptOptimize))
	if err != nil {
		return nil, err
	}
	return cond{prg}, nil
}

type cond struct{ prg cel.Program }

func (c cond) Eval(facts map[string]any) (bool, error) {
	act := map[string]any{}
	for k, v := range facts {
		act[k] = v
	}
	// Absent optional objects are empty maps, so has() works and a plain
	// field access errors (and denies).
	for _, k := range []string{"artifact", "verification", "context", "destination", "skill"} {
		if _, ok := act[k]; !ok {
			act[k] = map[string]any{}
		}
	}
	out, _, err := c.prg.Eval(act)
	if err != nil {
		return false, err
	}
	v, ok := out.Value().(bool)
	if !ok {
		return false, errors.New("condition did not yield bool")
	}
	return v, nil
}
