// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Condition is a compiled rule condition. Eval must be pure and bounded; an
// error denies.
type Condition interface {
	Eval(facts map[string]any) (bool, error)
}

// CompileEnv is what a backend may use to check a condition before
// activation: the fact schema and the document's named conditions.
type CompileEnv struct {
	Schema Schema
	Defs   map[string]json.RawMessage
}

// Backend compiles a rule's `when`. A compile error rejects the whole
// document (nothing is activated).
type Backend interface {
	Name() string
	Compile(src json.RawMessage, env *CompileEnv) (Condition, error)
}

// ReloadMode decides what an invalid reload leaves active (ADR-0002: FailClosed).
type ReloadMode int

const (
	FailClosed ReloadMode = iota
	KeepLastValid
)

// Engine is shared library code: every broker links the same package and
// loads the same document, and every decision names the version it used.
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

// SetClock is for tests.
func (e *Engine) SetClock(f func() time.Time) { e.now = f }

// Load validates and compiles a document, then activates it. Errors follow
// the reload mode and are returned for audit.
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

// Version is the active declared version + content digest ("" when none).
func (e *Engine) Version() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.active == nil {
		return ""
	}
	return e.active.version
}

// Evaluate is pure relative to its inputs and the active document.
func (e *Engine) Evaluate(r *Request) Decision {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return Decision{Outcome: Deny, Reason: "no active policy"}
	}
	d := Decision{PolicyVersion: c.version}
	deny := func(reason string) Decision { d.Outcome, d.Reason = Deny, reason; return d }

	if err := r.validate(); err != nil {
		return deny("invalid request: " + err.Error())
	}
	res, err := e.resourceFacts(c, r)
	if err != nil {
		return deny("invalid resource: " + err.Error())
	}
	if matchAny(c.doc.HeavyActions, r.Action) && r.Environment.Admission != "normal" {
		d.Outcome, d.Reason = Defer, "admission state "+quoteOr(r.Environment.Admission, "unknown")
		return d
	}

	// Scope intersection (S-04): template ∩ skill ∩ assignment ∩ grant.
	// Each layer can only narrow; a missing layer denies.
	var tmpl *Template
	for i := range c.doc.Templates {
		if c.doc.Templates[i].ID == r.TemplateID {
			tmpl = &c.doc.Templates[i]
		}
	}
	if tmpl == nil {
		return deny("unknown execution template")
	}
	if !matchAny(tmpl.Actions, r.Action) {
		return deny("action outside execution template")
	}
	var skill *Skill
	if r.Skill != nil {
		for i := range c.doc.Skills {
			s := &c.doc.Skills[i]
			if s.ID == r.Skill.ID && s.Digest == r.Skill.Digest {
				skill = s
			}
		}
		switch {
		case skill == nil:
			return deny("skill version not approved")
		case skill.Revoked:
			return deny("skill version revoked")
		case !matchAny(skill.Capabilities, r.Action):
			return deny("action outside skill capabilities")
		}
	}
	if !matchAny(r.Assignment.Actions, r.Action) || !matchAny(r.Assignment.Resources, res["id"].(string)) {
		return deny("outside assignment scope")
	}

	// Information flow (S-07, S-16): a transfer needs an enabled destination
	// whose ceiling is at least the context's class. Unknown class counts as
	// restricted (S-20), which no destination accepts.
	var dest *Destination
	if r.DestinationID == "" && matchAny(c.doc.TransferActions, r.Action) {
		return deny("transfer action without a destination")
	}
	if r.DestinationID != "" {
		for i := range c.doc.Destinations {
			if c.doc.Destinations[i].ID == r.DestinationID {
				dest = &c.doc.Destinations[i]
			}
		}
		if dest == nil || !dest.Enabled {
			return deny("destination not approved")
		}
		cls := r.ContextClass
		if ClassRank(cls) < 0 {
			cls = "restricted"
		}
		if ClassRank(cls) > ClassRank(dest.MaxClass) {
			return deny(fmt.Sprintf("context class %s exceeds destination %s ceiling %s", cls, dest.ID, dest.MaxClass))
		}
	}

	grants := e.matchingGrants(c, r, res["id"].(string))
	if len(grants) == 0 {
		return deny("no grant covers this action and resource")
	}

	// Rules, per matching grant; grants are independent authorities, so the
	// most permissive per-grant outcome wins. Grant-independent deny rules
	// deny under every grant.
	best := Decision{Outcome: Deny, Reason: "no rule allows"}
	for _, g := range grants {
		facts := buildFacts(c, r, res, g, dest, skill)
		gd := e.applyRules(c, r, facts)
		gd.Grant = g.ID
		if rank(gd.Outcome) > rank(best.Outcome) || best.Grant == "" && gd.Outcome == best.Outcome {
			best = gd
		}
	}
	best.PolicyVersion = c.version
	return best
}

func rank(o Outcome) int {
	switch o {
	case Allow:
		return 3
	case RequireApproval:
		return 2
	case Defer:
		return 1
	}
	return 0
}

func (e *Engine) matchingGrants(c *compiled, r *Request, resID string) []*Grant {
	var out []*Grant
	now := e.now()
	for i := range c.doc.Grants {
		g := &c.doc.Grants[i]
		switch {
		case g.Project != r.Principal.ProjectID,
			g.Responsibility != "*" && g.Responsibility != r.Assignment.ResponsibilityID,
			g.Suspended,
			g.ExpiresAt != nil && !now.Before(*g.ExpiresAt),
			!matchAny(g.Actions, r.Action),
			!matchAny(g.Resources, resID):
			continue
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (e *Engine) applyRules(c *compiled, r *Request, facts map[string]any) Decision {
	d := Decision{}
	var allowBy, approvalBy, deferBy string
	for _, ru := range c.rules {
		if !matchAny(ru.Actions, r.Action) {
			continue
		}
		ok, err := ru.cond.Eval(facts)
		if err != nil {
			// An applicable rule that can't be evaluated denies, even an
			// allow rule: a deny must never be skipped by accident (S-01).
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
		case EffDefer:
			if deferBy == "" {
				deferBy = ru.ID
			}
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
	case deferBy != "":
		d.Outcome, d.Rule, d.Reason = Defer, deferBy, "deferred by rule"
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

// resourceFacts checks the resource's attributes against the declared types.
// Undeclared attributes are refused: a broker can't smuggle facts in.
func (e *Engine) resourceFacts(c *compiled, r *Request) (map[string]any, error) {
	out := map[string]any{"id": r.Resource["id"]}
	for k, v := range r.Resource {
		if k == "id" {
			continue
		}
		t, ok := c.doc.ResourceAttributes[k]
		if !ok {
			return nil, fmt.Errorf("undeclared attribute %q", k)
		}
		f, err := toFact(t, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = f
	}
	return out, nil
}

func buildFacts(c *compiled, r *Request, res map[string]any, g *Grant, dest *Destination, skill *Skill) map[string]any {
	env := map[string]any{"admission": r.Environment.Admission}
	if v := r.Environment.MemoryRequestedFrac; v != nil {
		env["memory_requested_frac"] = *v
	}
	if v := r.Environment.MemoryUsedFrac; v != nil {
		env["memory_used_frac"] = *v
	}
	if v := r.Environment.MetricsAgeSeconds; v != nil {
		env["metrics_age_seconds"] = *v
	}
	params := map[string]any{}
	for k, v := range g.Params {
		params[k], _ = toFact(c.doc.GrantParams[k], v) // checked at load
	}
	f := map[string]any{
		"principal": map[string]any{"execution_id": r.Principal.ExecutionID, "project_id": r.Principal.ProjectID},
		"assignment": map[string]any{
			"id": r.Assignment.ID, "responsibility_id": r.Assignment.ResponsibilityID,
			"namespaces": slices.Clone(r.Assignment.Namespaces),
		},
		"action":      r.Action,
		"resource":    res,
		"environment": env,
		"grant":       map[string]any{"id": g.ID, "authority": g.Authority, "params": params},
		"template":    map[string]any{"id": r.TemplateID},
		"data":        c.data,
	}
	if r.Artifact != nil {
		f["artifact"] = map[string]any{"digest": r.Artifact.Digest}
	}
	if r.Verification != nil {
		f["verification"] = map[string]any{"status": r.Verification.Status, "artifact_digest": r.Verification.ArtifactDigest}
	}
	if ClassRank(r.ContextClass) >= 0 {
		f["context"] = map[string]any{"class": r.ContextClass}
	}
	if dest != nil {
		f["destination"] = map[string]any{"id": dest.ID, "kind": dest.Kind, "max_class": dest.MaxClass}
	}
	if skill != nil {
		f["skill"] = map[string]any{"id": skill.ID, "digest": skill.Digest}
	}
	return f
}

func quoteOr(s, alt string) string {
	if s == "" {
		return alt
	}
	return fmt.Sprintf("%q", s)
}

// Projects lists the projects that hold at least one grant in the active
// document (the registry of what assignments may be created for).
func (e *Engine) Projects() []string {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, g := range c.doc.Grants {
		if !seen[g.Project] {
			seen[g.Project] = true
			out = append(out, g.Project)
		}
	}
	sort.Strings(out)
	return out
}

// Grants reports whether the active document has a live grant that lets a
// project's responsibility take an action on any resource of a kind ("web"
// for web:<host>). A hint for what to offer, never a decision: Evaluate
// still decides each call.
func (e *Engine) Grants(project, responsibility, action, kind string) bool {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return false
	}
	now := e.now()
	for i := range c.doc.Grants {
		g := &c.doc.Grants[i]
		if g.Project != project || g.Responsibility != "*" && g.Responsibility != responsibility ||
			g.Suspended || g.ExpiresAt != nil && !now.Before(*g.ExpiresAt) || !matchAny(g.Actions, action) {
			continue
		}
		for _, p := range g.Resources {
			if strings.HasPrefix(p, kind+":") || matchAny([]string{p}, kind+":") {
				return true
			}
		}
	}
	return false
}

// Responsibilities lists the active document's responsibilities (nil with
// no active policy: nothing is scheduled while every decision is deny).
func (e *Engine) Responsibilities() []Responsibility {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return nil
	}
	return slices.Clone(c.doc.Responsibilities)
}

// Repos returns the active document's repositories.
func (e *Engine) Repos() []Repo {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return nil
	}
	return slices.Clone(c.doc.Repos)
}

// Repo returns the active document's repository by id.
func (e *Engine) Repo(id string) (Repo, bool) {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return Repo{}, false
	}
	for _, r := range c.doc.Repos {
		if r.ID == id {
			return r, true
		}
	}
	return Repo{}, false
}

// DataNumber reads a number from the active document's data registry by
// dotted path (e.g. "admission.max_memory_used_frac"). ok=false when there
// is no active policy or the value is missing or not a number.
func (e *Engine) DataNumber(path string) (float64, bool) {
	e.mu.RLock()
	c := e.active
	e.mu.RUnlock()
	if c == nil {
		return 0, false
	}
	var v any = c.data
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return 0, false
		}
		if v, ok = m[k]; !ok {
			return 0, false
		}
	}
	f, ok := v.(float64)
	return f, ok
}
