// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"fmt"
	"strings"
)

// Type is a fact type that conditions are checked against before activation.
type Type string

const (
	TString Type = "string"
	TNumber Type = "number"
	TBool   Type = "bool"
	TList   Type = "list"  // list of strings
	TClass  Type = "class" // a data class, ordered (see Classes)
)

// Classes is the data-class lattice of design §4.1, lowest first.
var Classes = []string{"public", "internal-shareable", "internal-private", "confidential", "restricted"}

// ClassRank returns the class's position, or -1 if unknown.
func ClassRank(c string) int {
	for i, x := range Classes {
		if x == c {
			return i
		}
	}
	return -1
}

// Schema maps every fact path a condition may name to its type. The fixed
// part is trusted code; resource attributes, grant parameters and data are
// declared by the policy document and checked when it loads.
type Schema map[string]Type

func baseSchema() Schema {
	return Schema{
		"principal.execution_id":            TString,
		"principal.project_id":              TString,
		"assignment.id":                     TString,
		"assignment.responsibility_id":      TString,
		"assignment.namespaces":             TList,
		"action":                            TString,
		"resource.id":                       TString,
		"artifact.digest":                   TString,
		"verification.status":               TString,
		"verification.artifact_digest":      TString,
		"environment.admission":             TString,
		"environment.memory_requested_frac": TNumber,
		"environment.memory_used_frac":      TNumber,
		"environment.metrics_age_seconds":   TNumber,
		"context.class":                     TClass,
		"destination.id":                    TString,
		"destination.kind":                  TString,
		"destination.max_class":             TClass,
		"grant.id":                          TString,
		"grant.authority":                   TString,
		"skill.id":                          TString,
		"skill.digest":                      TString,
		"template.id":                       TString,
	}
}

// Lookup resolves a dotted path in a fact tree. A missing fact is an error,
// which denies (the `exists` primitive is the only way to test absence).
func Lookup(facts map[string]any, path string) (any, error) {
	var cur any = facts
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("missing fact %s", path)
		}
		cur, ok = m[seg]
		if !ok {
			return nil, fmt.Errorf("missing fact %s", path)
		}
	}
	return cur, nil
}

// inferData types the document's data section: nested objects, numbers,
// strings, bools and lists of strings.
func inferData(prefix string, v any, s Schema) error {
	switch x := v.(type) {
	case map[string]any:
		for k, sub := range x {
			if k == "" || strings.Contains(k, ".") {
				return fmt.Errorf("%s: bad key %q", prefix, k)
			}
			if err := inferData(prefix+"."+k, sub, s); err != nil {
				return err
			}
		}
	case string:
		s[prefix] = TString
	case float64:
		s[prefix] = TNumber
	case bool:
		s[prefix] = TBool
	case []any:
		for _, e := range x {
			if _, ok := e.(string); !ok {
				return fmt.Errorf("%s: lists hold strings only", prefix)
			}
		}
		s[prefix] = TList
	default:
		return fmt.Errorf("%s: unsupported value %T", prefix, v)
	}
	return nil
}

// toFact converts a declared attribute value to its fact form, checking type.
func toFact(t Type, v any) (any, error) {
	switch t {
	case TString:
		if s, ok := v.(string); ok {
			return s, nil
		}
	case TClass:
		if s, ok := v.(string); ok && ClassRank(s) >= 0 {
			return s, nil
		}
	case TNumber:
		switch n := v.(type) {
		case float64:
			return n, nil
		case int:
			return float64(n), nil
		}
	case TBool:
		if b, ok := v.(bool); ok {
			return b, nil
		}
	case TList:
		switch l := v.(type) {
		case []string:
			return l, nil
		case []any:
			out := make([]string, 0, len(l))
			for _, e := range l {
				s, ok := e.(string)
				if !ok {
					return nil, fmt.Errorf("list element %T", e)
				}
				out = append(out, s)
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("value %v is not a %s", v, t)
}
