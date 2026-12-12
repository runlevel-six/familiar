// SPDX-License-Identifier: Apache-2.0

// Package gocond is the zero-dependency alternative: conditions are named Go
// predicates compiled into the binary; the policy document only selects them.
// Changing a condition's logic means a code review and a new image, not a
// policy edit.
package gocond

import (
	"fmt"
	"slices"

	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
)

type Pred func(r *policy.Request) (bool, error)

type Backend struct{ preds map[string]Pred }

func New() *Backend { return &Backend{preds: Builtins()} }

func (b *Backend) Name() string { return "go" }

func (b *Backend) Compile(src string) (policy.Condition, error) {
	if src == "" {
		src = "always"
	}
	p, ok := b.preds[src]
	if !ok {
		return nil, fmt.Errorf("unknown predicate %q", src)
	}
	return cond(p), nil
}

type cond Pred

func (c cond) Eval(r *policy.Request) (bool, error) { return c(r) }

func str(m map[string]any, k string) (string, error) {
	v, ok := m[k]
	if !ok {
		return "", fmt.Errorf("no such key: %s", k)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s is not a string", k)
	}
	return s, nil
}

// Builtins mirrors the CEL rules in the shared test policy.
func Builtins() map[string]Pred {
	return map[string]Pred{
		"always": func(*policy.Request) (bool, error) { return true, nil },
		"resource_protected": func(r *policy.Request) (bool, error) {
			v, ok := r.Resource["protected"]
			if !ok {
				return false, nil // has() semantics, as in the CEL rule
			}
			b, ok := v.(bool)
			if !ok {
				return false, fmt.Errorf("protected is not a bool")
			}
			return b, nil
		},
		"repo_in_assignment_private": func(r *policy.Request) (bool, error) {
			id, err := str(r.Resource, "id")
			if err != nil {
				return false, err
			}
			vis, err := str(r.Resource, "visibility")
			if err != nil {
				return false, err
			}
			return slices.Contains(r.Assignment.Repositories, id) && vis == "private", nil
		},
		"verified_same_digest": func(r *policy.Request) (bool, error) {
			if r.Verification == nil || r.Artifact == nil {
				return false, fmt.Errorf("no verification or artifact")
			}
			return r.Verification.Status == "passed" && r.Verification.ArtifactDigest == r.Artifact.Digest, nil
		},
		"namespace_in_assignment": func(r *policy.Request) (bool, error) {
			ns, err := str(r.Resource, "namespace")
			if err != nil {
				return false, err
			}
			return slices.Contains(r.Assignment.Namespaces, ns), nil
		},
		"secret_kind": func(r *policy.Request) (bool, error) {
			k, err := str(r.Resource, "kind")
			if err != nil {
				return false, err
			}
			return k == "Secret", nil
		},
	}
}
