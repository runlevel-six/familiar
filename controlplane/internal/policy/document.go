// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Document is the owner-controlled, versioned policy (kept in git, loaded at
// run time; no image rebuild). Everything that ordinarily changes — grants,
// authority levels, scopes, destinations, skills, templates, thresholds,
// approval requirements — is data here.
type Document struct {
	Version            string          `json:"version"`
	ResourceAttributes map[string]Type `json:"resource_attributes"`
	GrantParams        map[string]Type `json:"grant_params"`
	HeavyActions       []string        `json:"heavy_actions"`
	// TransferActions send context somewhere: each needs a destination,
	// so a request without one can't skip the class ceiling (S-07, S-16).
	TransferActions []string                   `json:"transfer_actions"`
	Data            map[string]any             `json:"data"`
	Grants          []Grant                    `json:"grants"`
	Destinations    []Destination              `json:"destinations"`
	Skills          []Skill                    `json:"skills"`
	Templates       []Template                 `json:"templates"`
	Conditions      map[string]json.RawMessage `json:"conditions"` // named, reusable
	Rules           []RuleSpec                 `json:"rules"`
}

// Grant is a human-managed standing or task-scoped grant (design §5.1).
type Grant struct {
	ID             string         `json:"id"`
	Project        string         `json:"project"`
	Responsibility string         `json:"responsibility"` // "*" = any responsibility in the project
	Actions        []string       `json:"actions"`
	Resources      []string       `json:"resources"`
	Authority      string         `json:"authority"` // A0..A3
	Params         map[string]any `json:"params"`
	ExpiresAt      *time.Time     `json:"expires_at,omitempty"`
	Suspended      bool           `json:"suspended"`
}

// Destination is an approved data destination (model endpoint, public search,
// notification channel...), with the highest class it may receive.
type Destination struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	MaxClass string `json:"max_class"`
	Enabled  bool   `json:"enabled"`
}

// Skill is an owner-approved immutable skill version and what it may do.
type Skill struct {
	ID           string   `json:"id"`
	Digest       string   `json:"digest"`
	Capabilities []string `json:"capabilities"`
	Revoked      bool     `json:"revoked"`
}

// Template is an approved execution template revision and its actions.
type Template struct {
	ID      string   `json:"id"`
	Actions []string `json:"actions"`
}

type RuleSpec struct {
	ID      string          `json:"id"`
	Actions []string        `json:"actions"`
	Effect  Effect          `json:"effect"`
	When    json.RawMessage `json:"when,omitempty"`
}

// Effect is what a matching rule asks for. Precedence: deny > defer >
// require_approval > allow.
type Effect string

const (
	EffAllow    Effect = "allow"
	EffDeny     Effect = "deny"
	EffApproval Effect = "require_approval"
	EffDefer    Effect = "defer"
)

var authorities = []string{"A0", "A1", "A2", "A3"}

type compiled struct {
	doc     Document
	version string // declared version + content digest
	schema  Schema
	data    map[string]any // d.Data with lists as []string (fact form)
	rules   []rule
}

type rule struct {
	RuleSpec
	cond Condition
}

func (e *Engine) compile(src []byte) (*compiled, error) {
	var d Document
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if dec.More() {
		return nil, errors.New("trailing data after policy document")
	}
	if d.Version == "" {
		return nil, errors.New("policy has no version")
	}
	sum := sha256.Sum256(src)
	c := &compiled{doc: d, version: d.Version + "@" + hex.EncodeToString(sum[:6]), schema: baseSchema()}

	for name, t := range d.ResourceAttributes {
		if name == "id" || name == "" || strings.Contains(name, ".") || !validType(t) {
			return nil, fmt.Errorf("resource attribute %q: bad name or type %q", name, t)
		}
		c.schema["resource."+name] = t
	}
	for name, t := range d.GrantParams {
		if name == "" || strings.Contains(name, ".") || !validType(t) {
			return nil, fmt.Errorf("grant param %q: bad name or type %q", name, t)
		}
		c.schema["grant.params."+name] = t
	}
	if d.Data != nil {
		if err := inferData("data", map[string]any(d.Data), c.schema); err != nil {
			return nil, err
		}
		c.data = normalize(d.Data).(map[string]any)
	}
	if err := checkPatterns("transfer_actions", d.TransferActions); err != nil {
		return nil, err
	}
	if err := checkPatterns("heavy_actions", d.HeavyActions); err != nil {
		return nil, err
	}

	ids := map[string]bool{}
	uniq := func(kind, id string) error {
		if id == "" || ids[kind+"/"+id] {
			return fmt.Errorf("%s id %q empty or duplicate", kind, id)
		}
		ids[kind+"/"+id] = true
		return nil
	}
	for _, g := range d.Grants {
		if err := uniq("grant", g.ID); err != nil {
			return nil, err
		}
		if g.Project == "" || g.Responsibility == "" {
			return nil, fmt.Errorf("grant %s: project and responsibility required", g.ID)
		}
		if !slices.Contains(authorities, g.Authority) {
			return nil, fmt.Errorf("grant %s: authority %q", g.ID, g.Authority)
		}
		for _, ps := range [][]string{g.Actions, g.Resources} {
			if err := checkPatterns("grant "+g.ID, ps); err != nil {
				return nil, err
			}
		}
		for k, v := range g.Params {
			t, ok := d.GrantParams[k]
			if !ok {
				return nil, fmt.Errorf("grant %s: undeclared param %q", g.ID, k)
			}
			if _, err := toFact(t, v); err != nil {
				return nil, fmt.Errorf("grant %s: param %s: %w", g.ID, k, err)
			}
		}
	}
	for _, x := range d.Destinations {
		if err := uniq("destination", x.ID); err != nil {
			return nil, err
		}
		r := ClassRank(x.MaxClass)
		if r < 0 || x.MaxClass == "restricted" {
			// Restricted data never reaches any destination (design §4.1).
			return nil, fmt.Errorf("destination %s: max_class %q", x.ID, x.MaxClass)
		}
	}
	for _, s := range d.Skills {
		if err := uniq("skill", s.ID+"@"+s.Digest); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(s.Digest, "sha256:") {
			return nil, fmt.Errorf("skill %s: digest must be sha256", s.ID)
		}
		if err := checkPatterns("skill "+s.ID, s.Capabilities); err != nil {
			return nil, err
		}
	}
	for _, t := range d.Templates {
		if err := uniq("template", t.ID); err != nil {
			return nil, err
		}
		if err := checkPatterns("template "+t.ID, t.Actions); err != nil {
			return nil, err
		}
	}
	env := &CompileEnv{Schema: c.schema, Defs: d.Conditions}
	for name, def := range d.Conditions {
		// Every named condition must compile on its own, used or not.
		if _, err := e.backend.Compile(def, env); err != nil {
			return nil, fmt.Errorf("condition %s: %w", name, err)
		}
	}
	for _, rs := range d.Rules {
		if err := uniq("rule", rs.ID); err != nil {
			return nil, err
		}
		if err := checkPatterns("rule "+rs.ID, rs.Actions); err != nil {
			return nil, err
		}
		switch rs.Effect {
		case EffAllow, EffDeny, EffApproval, EffDefer:
		default:
			return nil, fmt.Errorf("rule %s: unknown effect %q", rs.ID, rs.Effect)
		}
		cond, err := e.backend.Compile(rs.When, env)
		if err != nil {
			return nil, fmt.Errorf("rule %s: %w", rs.ID, err)
		}
		c.rules = append(c.rules, rule{rs, cond})
	}
	return c, nil
}

func validType(t Type) bool {
	switch t {
	case TString, TNumber, TBool, TList, TClass:
		return true
	}
	return false
}

// Scope patterns: exact, "*" (anything), or a prefix ending in "*".
func checkPatterns(where string, ps []string) error {
	if len(ps) == 0 && !strings.HasPrefix(where, "heavy") {
		return fmt.Errorf("%s: empty pattern list", where)
	}
	for _, p := range ps {
		if p == "" || strings.Contains(strings.TrimSuffix(p, "*"), "*") {
			return fmt.Errorf("%s: bad pattern %q", where, p)
		}
	}
	return nil
}

// MatchAny reports whether s matches one of the patterns (exact, or a
// prefix ending in *), the policy's pattern semantics.
func MatchAny(ps []string, s string) bool { return matchAny(ps, s) }

func matchAny(ps []string, s string) bool {
	for _, p := range ps {
		if p == s || (strings.HasSuffix(p, "*") && strings.HasPrefix(s, p[:len(p)-1])) {
			return true
		}
	}
	return false
}

// normalize converts JSON lists to []string, the fact form of a list
// (inferData has already checked every list holds strings only).
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, sub := range x {
			out[k] = normalize(sub)
		}
		return out
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = e.(string)
		}
		return out
	}
	return v
}
