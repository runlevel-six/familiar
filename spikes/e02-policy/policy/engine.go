// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Effect is what a matching rule asks for.
type Effect string

const (
	EffAllow    Effect = "allow"
	EffDeny     Effect = "deny"
	EffApproval Effect = "require_approval"
)

// Document is the versioned policy source (owner-managed, in git).
type Document struct {
	Version string     `json:"version"`
	Heavy   []string   `json:"heavy_actions"` // deferred unless admission is normal
	Rules   []RuleSpec `json:"rules"`
}

type RuleSpec struct {
	ID      string   `json:"id"`
	Actions []string `json:"actions"` // exact action names; "*" matches any
	Effect  Effect   `json:"effect"`
	When    string   `json:"when"` // condition, interpreted by the backend
}

// Condition is a compiled rule condition. Eval must be pure and bounded.
type Condition interface {
	Eval(r *Request) (bool, error)
}

// Backend compiles condition source; compile errors reject the whole document.
type Backend interface {
	Name() string
	Compile(src string) (Condition, error)
}

type rule struct {
	RuleSpec
	cond Condition
}

type compiled struct {
	version string
	heavy   []string
	rules   []rule
}

// ReloadMode decides what an invalid reload leaves active.
type ReloadMode int

const (
	// FailClosed: an invalid document replaces the active policy with none,
	// so every request is denied until a valid one loads.
	FailClosed ReloadMode = iota
	// KeepLastValid: the previous valid policy stays active and the error is
	// reported (to be audited and alerted on).
	KeepLastValid
)

// Engine owns matching, precedence, approval validation and fail-closed
// behaviour. Conditions come from the backend.
type Engine struct {
	backend Backend
	mode    ReloadMode
	now     func() time.Time

	mu     sync.RWMutex
	active *compiled
}

func NewEngine(b Backend, mode ReloadMode) *Engine {
	return &Engine{backend: b, mode: mode, now: time.Now}
}

// Load parses and compiles a document. On error the active policy follows
// the reload mode; the error is returned either way.
func (e *Engine) Load(src []byte) error {
	c, err := e.compile(src)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		if e.mode == FailClosed {
			e.active = nil
		}
		return err
	}
	e.active = c
	return nil
}

// Version reports the active policy version ("" when none).
func (e *Engine) Version() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.active == nil {
		return ""
	}
	return e.active.version
}

func (e *Engine) compile(src []byte) (*compiled, error) {
	var d Document
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if d.Version == "" {
		return nil, errors.New("policy has no version")
	}
	c := &compiled{version: d.Version, heavy: d.Heavy}
	seen := map[string]bool{}
	for _, rs := range d.Rules {
		if rs.ID == "" || seen[rs.ID] {
			return nil, fmt.Errorf("rule id %q empty or duplicate", rs.ID)
		}
		seen[rs.ID] = true
		if len(rs.Actions) == 0 {
			return nil, fmt.Errorf("rule %s: no actions", rs.ID)
		}
		switch rs.Effect {
		case EffAllow, EffDeny, EffApproval:
		default:
			return nil, fmt.Errorf("rule %s: unknown effect %q", rs.ID, rs.Effect)
		}
		cond, err := e.backend.Compile(rs.When)
		if err != nil {
			return nil, fmt.Errorf("rule %s: %w", rs.ID, err)
		}
		c.rules = append(c.rules, rule{rs, cond})
	}
	return c, nil
}

// Evaluate is pure relative to its inputs: no side effects, no I/O.
func (e *Engine) Evaluate(r *Request) Decision {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return Decision{Outcome: Deny, Reason: "no active policy"}
	}
	d := Decision{PolicyVersion: c.version}
	if err := r.validate(); err != nil {
		d.Outcome, d.Reason = Deny, "invalid request: "+err.Error()
		return d
	}
	if slices.Contains(c.heavy, r.Action) && r.Environment.Admission != "normal" {
		d.Outcome, d.Reason = Defer, "admission state "+quoteOr(r.Environment.Admission, "missing")
		return d
	}

	var allowBy, approvalBy string
	for _, ru := range c.rules {
		if !slices.Contains(ru.Actions, r.Action) && !slices.Contains(ru.Actions, "*") {
			continue
		}
		ok, err := ru.cond.Eval(r)
		if err != nil {
			// An error in any applicable rule denies: a deny rule that can't
			// be evaluated must not be skipped (S-01).
			d.Outcome, d.Rule, d.Reason = Deny, ru.ID, "condition error: "+err.Error()
			return d
		}
		if !ok {
			continue
		}
		switch ru.Effect {
		case EffDeny:
			d.Outcome, d.Rule, d.Reason = Deny, ru.ID, "denied by rule"
			return d
		case EffApproval:
			if approvalBy == "" {
				approvalBy = ru.ID
			}
		case EffAllow:
			if allowBy == "" {
				allowBy = ru.ID
			}
		}
	}
	switch {
	case approvalBy != "":
		// require_approval outranks allow: a standing allow can't waive an
		// approval another rule demands.
		d.Rule = approvalBy
		d.Fingerprint = Fingerprint(r, c.version)
		if reason := e.checkApproval(r.Approval, d.Fingerprint, c.version); reason != "" {
			d.Outcome, d.Reason = RequireApproval, reason
			return d
		}
		d.Outcome, d.Reason = Allow, "approved by "+r.Approval.Approver+" ("+r.Approval.ID+")"
	case allowBy != "":
		d.Outcome, d.Rule, d.Reason = Allow, allowBy, "allowed by rule"
	default:
		d.Outcome, d.Reason = Deny, "no rule allows"
	}
	return d
}

func (e *Engine) checkApproval(a *Approval, fp, version string) string {
	switch {
	case a == nil:
		return "no approval"
	case a.Revoked:
		return "approval revoked"
	case a.Fingerprint != fp:
		return "approval is for a different effect"
	case a.PolicyVersion != version:
		return "approval was given under another policy version"
	case a.Approver == "":
		return "approval has no approver"
	case !e.now().Before(a.ExpiresAt):
		return "approval expired"
	}
	return ""
}

func quoteOr(s, alt string) string {
	if s == "" {
		return alt
	}
	return fmt.Sprintf("%q", s)
}
