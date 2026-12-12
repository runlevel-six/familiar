// SPDX-License-Identifier: Apache-2.0

// Package celcond compiles rule conditions as CEL expressions (cel-go).
package celcond

import (
	"errors"
	"fmt"

	"cel.dev/cel-go/cel"

	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
)

// Backend type-checks expressions against declared variables at load and
// enforces a runtime cost limit per evaluation.
type Backend struct {
	env       *cel.Env
	costLimit uint64
}

func New(costLimit uint64) (*Backend, error) {
	obj := cel.MapType(cel.StringType, cel.DynType)
	env, err := cel.NewEnv(
		cel.Variable("principal", obj),
		cel.Variable("assignment", obj),
		cel.Variable("action", cel.StringType),
		cel.Variable("resource", obj),
		cel.Variable("artifact", obj),
		cel.Variable("verification", obj),
		cel.Variable("environment", obj),
	)
	if err != nil {
		return nil, err
	}
	return &Backend{env: env, costLimit: costLimit}, nil
}

func (b *Backend) Name() string { return "cel" }

func (b *Backend) Compile(src string) (policy.Condition, error) {
	if src == "" {
		src = "true"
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

func (c cond) Eval(r *policy.Request) (bool, error) {
	out, _, err := c.prg.Eval(activation(r))
	if err != nil {
		return false, err
	}
	v, ok := out.Value().(bool)
	if !ok {
		return false, errors.New("condition did not yield bool")
	}
	return v, nil
}

// activation exposes only the request's facts. Absent optional objects are
// empty maps, so `has()` works and a plain field access errors (and denies).
func activation(r *policy.Request) map[string]any {
	art := map[string]any{}
	if r.Artifact != nil {
		art["digest"] = r.Artifact.Digest
	}
	ver := map[string]any{}
	if r.Verification != nil {
		ver["status"] = r.Verification.Status
		ver["artifact_digest"] = r.Verification.ArtifactDigest
	}
	return map[string]any{
		"principal": map[string]any{
			"execution_id": r.Principal.ExecutionID,
			"project_id":   r.Principal.ProjectID,
		},
		"assignment": map[string]any{
			"id":                r.Assignment.ID,
			"responsibility_id": r.Assignment.ResponsibilityID,
			"repositories":      r.Assignment.Repositories,
			"namespaces":        r.Assignment.Namespaces,
		},
		"action":       r.Action,
		"resource":     r.Resource,
		"artifact":     art,
		"verification": ver,
		"environment":  map[string]any{"admission": r.Environment.Admission},
	}
}
