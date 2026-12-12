// SPDX-License-Identifier: Apache-2.0

// Package pred is the dependency-free condition backend (ADR-0002, OD-2):
// a small set of generic, typed, parameterized primitives that the policy
// document composes. Nothing here knows about any project, repository or
// responsibility. A condition is JSON; every node has exactly one key:
//
//	{"true": {}}
//	{"all": [c, ...]}  {"any": [c, ...]}  {"not": c}     (all/any short-circuit left to right)
//	{"ref": "name"}                                      a named condition from the document
//	{"exists": "path"}
//	{"eq":       {"path": P, "to": P2 | "value": V}}            string/number/bool/class
//	{"in":       {"path": P, "set": P2 | "values": [..]}}       string ∈ list
//	{"subset":   {"path": P, "of": P2 | "values": [..]}}        list ⊆ list
//	{"all_match":{"path": P, "patterns_from": P2 | "patterns": [..]}} every list item matches a glob
//	{"cmp":      {"path": P, "op": "<"|"<="|">"|">=", "to": P2 | "value": n, "times": k}}  number vs (P2 or n) × k
//	{"class_at_most": {"path": P, "max": P2 | "value": class}}  data-class lattice
//
// Paths and parameter types are checked against the schema before the
// document activates; a type mismatch, unknown path, unknown key or bad
// pattern rejects the whole document.
package pred

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// MaxNodes bounds a condition's size; evaluation is linear in nodes × list
// lengths, so no runtime cost meter is needed.
const MaxNodes = 64

type Backend struct{}

func New() *Backend { return &Backend{} }

func (*Backend) Name() string { return "pred" }

func (*Backend) Compile(src json.RawMessage, env *policy.CompileEnv) (policy.Condition, error) {
	if len(bytes.TrimSpace(src)) == 0 {
		return always{}, nil
	}
	c := &compiler{s: env.Schema, defs: env.Defs, done: map[string]node{}, active: map[string]bool{}}
	return c.compile(src)
}

// compiler carries the schema, named conditions (compiled once each, cycles
// refused) and the node budget for one condition.
type compiler struct {
	s      policy.Schema
	defs   map[string]json.RawMessage
	done   map[string]node
	active map[string]bool
	n      int
}

func (c *compiler) ref(name string) (node, error) {
	if nd, ok := c.done[name]; ok {
		return nd, nil
	}
	def, ok := c.defs[name]
	if !ok {
		return nil, fmt.Errorf("unknown named condition %q", name)
	}
	if c.active[name] {
		return nil, fmt.Errorf("named condition %q refers to itself", name)
	}
	c.active[name] = true
	nd, err := c.compile(def)
	delete(c.active, name)
	if err != nil {
		return nil, fmt.Errorf("in %s: %w", name, err)
	}
	c.done[name] = nd
	return nd, nil
}

type node = policy.Condition

type always struct{}

func (always) Eval(map[string]any) (bool, error) { return true, nil }

func strict(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (cc *compiler) compile(raw json.RawMessage) (node, error) {
	s := cc.s
	if cc.n++; cc.n > MaxNodes {
		return nil, fmt.Errorf("condition has more than %d nodes", MaxNodes)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || len(m) != 1 {
		return nil, fmt.Errorf("condition node must be an object with one key: %s", raw)
	}
	for op, arg := range m {
		switch op {
		case "true":
			return always{}, nil
		case "ref":
			var name string
			if err := json.Unmarshal(arg, &name); err != nil {
				return nil, errors.New("ref takes a condition name")
			}
			return cc.ref(name)
		case "all", "any":
			var subs []json.RawMessage
			if err := json.Unmarshal(arg, &subs); err != nil || len(subs) == 0 {
				return nil, fmt.Errorf("%s needs a non-empty list", op)
			}
			var cs []node
			for _, sub := range subs {
				c, err := cc.compile(sub)
				if err != nil {
					return nil, err
				}
				cs = append(cs, c)
			}
			return combo{all: op == "all", subs: cs}, nil
		case "not":
			c, err := cc.compile(arg)
			if err != nil {
				return nil, err
			}
			return not{c}, nil
		case "exists":
			var p string
			if err := json.Unmarshal(arg, &p); err != nil {
				return nil, errors.New("exists takes a path")
			}
			if _, err := typeOf(s, p); err != nil {
				return nil, err
			}
			return exists{p}, nil
		case "eq":
			var a struct {
				Path  string `json:"path"`
				To    string `json:"to"`
				Value any    `json:"value"`
			}
			if err := strict(arg, &a); err != nil {
				return nil, fmt.Errorf("eq: %w", err)
			}
			t, err := typeOf(s, a.Path)
			if err != nil {
				return nil, err
			}
			if t == policy.TList {
				return nil, fmt.Errorf("eq: %s is a list", a.Path)
			}
			r, err := operand(s, "eq", a.To, a.Value, t)
			if err != nil {
				return nil, err
			}
			return eq{a.Path, r}, nil
		case "in", "subset":
			var a struct {
				Path   string   `json:"path"`
				Set    string   `json:"set"`
				Of     string   `json:"of"`
				Values []string `json:"values"`
			}
			if err := strict(arg, &a); err != nil {
				return nil, fmt.Errorf("%s: %w", op, err)
			}
			want := policy.TList
			ref := a.Of
			if op == "in" {
				want, ref = policy.TString, a.Set
				if a.Of != "" {
					return nil, errors.New("in: use set, not of")
				}
			} else if a.Set != "" {
				return nil, errors.New("subset: use of, not set")
			}
			ts := []policy.Type{want}
			if op == "in" {
				ts = append(ts, policy.TClass)
			}
			if err := need(s, a.Path, ts...); err != nil {
				return nil, fmt.Errorf("%s: %w", op, err)
			}
			l, err := listOperand(s, op, ref, a.Values, nil)
			if err != nil {
				return nil, err
			}
			return member{a.Path, op == "subset", l}, nil
		case "all_match":
			var a struct {
				Path         string   `json:"path"`
				PatternsFrom string   `json:"patterns_from"`
				Patterns     []string `json:"patterns"`
			}
			if err := strict(arg, &a); err != nil {
				return nil, fmt.Errorf("all_match: %w", err)
			}
			if err := need(s, a.Path, policy.TList); err != nil {
				return nil, fmt.Errorf("all_match: %w", err)
			}
			l, err := listOperand(s, op, a.PatternsFrom, a.Patterns, checkGlob)
			if err != nil {
				return nil, err
			}
			return allMatch{a.Path, l}, nil
		case "cmp":
			var a struct {
				Path  string   `json:"path"`
				Op    string   `json:"op"`
				To    string   `json:"to"`
				Value any      `json:"value"`
				Times *float64 `json:"times"`
			}
			if err := strict(arg, &a); err != nil {
				return nil, fmt.Errorf("cmp: %w", err)
			}
			if err := need(s, a.Path, policy.TNumber); err != nil {
				return nil, fmt.Errorf("cmp: %w", err)
			}
			if !slices.Contains([]string{"<", "<=", ">", ">="}, a.Op) {
				return nil, fmt.Errorf("cmp: op %q", a.Op)
			}
			r, err := operand(s, "cmp", a.To, a.Value, policy.TNumber)
			if err != nil {
				return nil, err
			}
			k := 1.0
			if a.Times != nil {
				k = *a.Times
			}
			return cmp{a.Path, a.Op, r, k}, nil
		case "class_at_most":
			var a struct {
				Path  string `json:"path"`
				Max   string `json:"max"`
				Value any    `json:"value"`
			}
			if err := strict(arg, &a); err != nil {
				return nil, fmt.Errorf("class_at_most: %w", err)
			}
			if err := need(s, a.Path, policy.TClass, policy.TString); err != nil {
				return nil, fmt.Errorf("class_at_most: %w", err)
			}
			r, err := operand(s, "class_at_most", a.Max, a.Value, policy.TClass)
			if err != nil {
				return nil, err
			}
			return classAtMost{a.Path, r}, nil
		default:
			return nil, fmt.Errorf("unknown primitive %q", op)
		}
	}
	panic("unreachable")
}

func typeOf(s policy.Schema, p string) (policy.Type, error) {
	t, ok := s[p]
	if !ok {
		return "", fmt.Errorf("unknown fact path %q", p)
	}
	return t, nil
}

func need(s policy.Schema, p string, ts ...policy.Type) error {
	t, err := typeOf(s, p)
	if err != nil {
		return err
	}
	if !slices.Contains(ts, t) {
		return fmt.Errorf("%s is %s, want %v", p, t, ts)
	}
	return nil
}

func compatible(a, b policy.Type) bool {
	str := func(t policy.Type) bool { return t == policy.TString || t == policy.TClass }
	return a == b || str(a) && str(b)
}

// operand is either a path (`to`/`max`) or a literal (`value`), never both.
type opnd struct {
	path string
	lit  any
}

func operand(s policy.Schema, op, p string, v any, t policy.Type) (opnd, error) {
	switch {
	case p != "" && v != nil, p == "" && v == nil:
		return opnd{}, fmt.Errorf("%s: give exactly one of a path or a value", op)
	case p != "":
		pt, err := typeOf(s, p)
		if err != nil {
			return opnd{}, err
		}
		if !compatible(pt, t) {
			return opnd{}, fmt.Errorf("%s: %s is %s, want %s", op, p, pt, t)
		}
		return opnd{path: p}, nil
	}
	switch t {
	case policy.TNumber:
		if _, ok := v.(float64); !ok {
			return opnd{}, fmt.Errorf("%s: value %v is not a number", op, v)
		}
	case policy.TBool:
		if _, ok := v.(bool); !ok {
			return opnd{}, fmt.Errorf("%s: value %v is not a bool", op, v)
		}
	case policy.TClass:
		if c, ok := v.(string); !ok || policy.ClassRank(c) < 0 {
			return opnd{}, fmt.Errorf("%s: value %v is not a data class", op, v)
		}
	default:
		if _, ok := v.(string); !ok {
			return opnd{}, fmt.Errorf("%s: value %v is not a string", op, v)
		}
	}
	return opnd{lit: v}, nil
}

func listOperand(s policy.Schema, op, p string, vs []string, check func(string) error) (opnd, error) {
	switch {
	case p != "" && vs != nil, p == "" && vs == nil:
		return opnd{}, fmt.Errorf("%s: give exactly one list source", op)
	case p != "":
		if err := need(s, p, policy.TList); err != nil {
			return opnd{}, fmt.Errorf("%s: %w", op, err)
		}
		return opnd{path: p}, nil
	}
	if check != nil {
		for _, v := range vs {
			if err := check(v); err != nil {
				return opnd{}, fmt.Errorf("%s: %w", op, err)
			}
		}
	}
	return opnd{lit: vs}, nil
}

func checkGlob(p string) error {
	if p == "" {
		return errors.New("empty pattern")
	}
	if _, err := path.Match(p, ""); err != nil {
		return fmt.Errorf("pattern %q: %w", p, err)
	}
	return nil
}

func (o opnd) get(f map[string]any) (any, error) {
	if o.path != "" {
		return policy.Lookup(f, o.path)
	}
	return o.lit, nil
}

// --- nodes ---

type combo struct {
	all  bool
	subs []node
}

// Eval short-circuits left to right, like Go's && and ||: a guard such as
// {"exists": p} placed first protects the nodes after it. An error in any
// node that is reached is returned (and denies).
func (c combo) Eval(f map[string]any) (bool, error) {
	for _, s := range c.subs {
		ok, err := s.Eval(f)
		if err != nil {
			return false, err
		}
		if ok != c.all {
			return ok, nil
		}
	}
	return c.all, nil
}

type not struct{ c node }

func (n not) Eval(f map[string]any) (bool, error) {
	ok, err := n.c.Eval(f)
	return !ok, err
}

type exists struct{ path string }

func (e exists) Eval(f map[string]any) (bool, error) {
	_, err := policy.Lookup(f, e.path)
	return err == nil, nil
}

type eq struct {
	path string
	r    opnd
}

func (e eq) Eval(f map[string]any) (bool, error) {
	l, err := policy.Lookup(f, e.path)
	if err != nil {
		return false, err
	}
	r, err := e.r.get(f)
	if err != nil {
		return false, err
	}
	return l == r, nil
}

type member struct {
	path   string
	subset bool
	set    opnd
}

func strs(v any, what string) ([]string, error) {
	l, ok := v.([]string)
	if !ok {
		return nil, fmt.Errorf("%s is not a list", what)
	}
	return l, nil
}

func (m member) Eval(f map[string]any) (bool, error) {
	l, err := policy.Lookup(f, m.path)
	if err != nil {
		return false, err
	}
	sv, err := m.set.get(f)
	if err != nil {
		return false, err
	}
	set, err := strs(sv, "set")
	if err != nil {
		return false, err
	}
	if !m.subset {
		s, ok := l.(string)
		if !ok {
			return false, fmt.Errorf("%s is not a string", m.path)
		}
		return slices.Contains(set, s), nil
	}
	items, err := strs(l, m.path)
	if err != nil {
		return false, err
	}
	for _, it := range items {
		if !slices.Contains(set, it) {
			return false, nil
		}
	}
	return true, nil
}

type allMatch struct {
	path     string
	patterns opnd
}

// globMatch matches the full path, or the base name for patterns without "/".
func globMatch(pat, p string) bool {
	if ok, _ := path.Match(pat, p); ok {
		return true
	}
	if !strings.Contains(pat, "/") {
		ok, _ := path.Match(pat, path.Base(p))
		return ok
	}
	return false
}

func (a allMatch) Eval(f map[string]any) (bool, error) {
	l, err := policy.Lookup(f, a.path)
	if err != nil {
		return false, err
	}
	items, err := strs(l, a.path)
	if err != nil {
		return false, err
	}
	pv, err := a.patterns.get(f)
	if err != nil {
		return false, err
	}
	pats, err := strs(pv, "patterns")
	if err != nil {
		return false, err
	}
	if len(items) == 0 {
		return false, nil // nothing to vouch for: don't treat an empty change as matching
	}
	for _, it := range items {
		if !slices.ContainsFunc(pats, func(p string) bool { return globMatch(p, it) }) {
			return false, nil
		}
	}
	return true, nil
}

type cmp struct {
	path  string
	op    string
	r     opnd
	times float64
}

func (c cmp) Eval(f map[string]any) (bool, error) {
	lv, err := policy.Lookup(f, c.path)
	if err != nil {
		return false, err
	}
	rv, err := c.r.get(f)
	if err != nil {
		return false, err
	}
	l, ok1 := lv.(float64)
	r, ok2 := rv.(float64)
	if !ok1 || !ok2 {
		return false, errors.New("cmp: operand is not a number")
	}
	r *= c.times
	switch c.op {
	case "<":
		return l < r, nil
	case "<=":
		return l <= r, nil
	case ">":
		return l > r, nil
	default:
		return l >= r, nil
	}
}

type classAtMost struct {
	path string
	max  opnd
}

func (c classAtMost) Eval(f map[string]any) (bool, error) {
	lv, err := policy.Lookup(f, c.path)
	if err != nil {
		return false, err
	}
	mv, err := c.max.get(f)
	if err != nil {
		return false, err
	}
	l, _ := lv.(string)
	m, _ := mv.(string)
	lr, mr := policy.ClassRank(l), policy.ClassRank(m)
	if lr < 0 || mr < 0 {
		return false, fmt.Errorf("class_at_most: unknown class %q or %q", l, m)
	}
	return lr <= mr, nil
}
