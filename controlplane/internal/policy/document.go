// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
	// Responsibilities are owner-defined recurring work (M2.1).
	Responsibilities []Responsibility `json:"responsibilities,omitempty"`
	// Repos are the source repositories build assignments may work on
	// (M3, ADR-0014). A build names one; nothing else reaches a forge.
	Repos []Repo `json:"repos,omitempty"`
	// Models are the model classes and exact versions offered (ADR-0026).
	Models []ModelClass `json:"models,omitempty"`
}

// Repo is an owner-approved source repository. Its forge location is what
// the forge broker fetches; pushes go only to the build's own branch of the
// broker's push copy (for a private GitHub repository, of the repository
// itself; X-3), never to any other branch.
type Repo struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Upstream      string `json:"upstream"`       // "github:<owner>/<name>" or "gitea:<owner>/<name>" (M3.4)
	DefaultBranch string `json:"default_branch"` // the base when a build names none
	// ContextClass is what the source is: a public repository is
	// shareable, so a build on it carries no private context (ADR-0010).
	ContextClass string `json:"context_class"`
	Toolchain    string `json:"toolchain"` // the builder image family, e.g. "go"
	// Private marks a private GitHub repository (X-3). Its pushes reach the
	// destination forge:github-private rather than forge:github, so its
	// context class may be above public; the forge broker refuses unless
	// GitHub says the repository is private.
	Private bool `json:"private,omitempty"`
	// Verify (optional) replaces the toolchain's default verification
	// commands for this repository (the owner still edits them per build):
	// 1-8 commands, each one line of at most 500 bytes, as a build's.
	Verify []string `json:"verify,omitempty"`
	// SignOff (optional), "Name <email>": the maintainer whose DCO sign-off
	// ends this repository's pull requests (ADR-0014 amendment, 2026-12-17).
	// Familiar's commits never sign off; squash-merging the pull request,
	// with its description as the message, is the maintainer's sign-off.
	SignOff string `json:"signoff,omitempty"`
	// DeployRepo (optional): the id of the repository that deploys this one
	// (ADR-0021 §6): a kustomize repository whose PROFILE.md says how the
	// app releases and deploys. GIDEON proposes its deploy builds there.
	DeployRepo string `json:"deploy_repo,omitempty"`
	// WatchApp (optional, on a deploy repository): the Argo CD application
	// Familiar watches after the owner merges a deploy build (ADR-0021 §7,
	// the Watch tier). Read only: it never merges or syncs it.
	WatchApp string `json:"watch_app,omitempty"`
	// DeployApp makes verified PRs on this repository deployable (M4.3,
	// ADR-0016): the Argo application a merge then syncs, after the owner
	// approves the exact effect. Empty: Familiar never deploys it.
	DeployApp      string `json:"deploy_app,omitempty"`
	ObserveMinutes int    `json:"observe_minutes,omitempty"` // healthy this long before success (default 5)
	// DeployAuthority (M5.3, ADR-0017): "A2" (default: each deployment
	// approved by the owner) or "A3" (deployments start without per-effect
	// approval, under every other safeguard; any failure suspends the repo,
	// which needs the owner again). Only the owner's policy sets it.
	DeployAuthority string `json:"deploy_authority,omitempty"`
}

var appNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var (
	repoIDRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)
	repoUpstreamRe = regexp.MustCompile(`^(github:[A-Za-z0-9][A-Za-z0-9-]{0,38}|gitea:[A-Za-z0-9][A-Za-z0-9_.-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	branchRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	Toolchains     = []string{"go", "kustomize", "node", "python"}
)

// ValidBranch: a plain branch name (no "..", no ref prefix, no trailing
// slash or ".lock").
func ValidBranch(b string) bool {
	return branchRe.MatchString(b) && !strings.Contains(b, "..") && !strings.Contains(b, "//") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock") && !strings.HasPrefix(b, "refs/")
}

var signOffRe = regexp.MustCompile(`^[^<>\x00-\x1f]{1,100} <[^<>\s@]{1,64}@[^<>\s@]{1,190}>$`)

func checkRepo(r Repo, projects map[string]bool) error {
	switch {
	case !repoIDRe.MatchString(r.ID):
		return errors.New("id: 2-40 lowercase letters, digits and dashes")
	case !projects[r.Project]:
		return fmt.Errorf("project %q holds no grant", r.Project)
	case !repoUpstreamRe.MatchString(r.Upstream) || strings.HasSuffix(r.Upstream, ".git"):
		return errors.New(`upstream: "github:<owner>/<name>" or "gitea:<owner>/<name>"`)
	case !ValidBranch(r.DefaultBranch):
		return errors.New("default_branch: a plain branch name")
	case ClassRank(r.ContextClass) < 0:
		return fmt.Errorf("context_class %q", r.ContextClass)
	case !slices.Contains(Toolchains, r.Toolchain):
		return fmt.Errorf("toolchain: one of %s", strings.Join(Toolchains, ", "))
	case r.Private && !strings.HasPrefix(r.Upstream, "github:"):
		return errors.New("private: only for a github repository (gitea ones are always private)")
	case len(r.Verify) > 8 || slices.ContainsFunc(r.Verify, func(v string) bool {
		return strings.TrimSpace(v) == "" || len(v) > 500 || strings.ContainsAny(v, "\x00\n\r")
	}):
		return errors.New("verify: at most 8 commands, each one line of 1-500 bytes")
	case r.SignOff != "" && !signOffRe.MatchString(r.SignOff):
		return errors.New(`signoff: "Name <email>"`)
	case r.WatchApp != "" && (!appNameRe.MatchString(r.WatchApp) || r.Toolchain != "kustomize"):
		return errors.New("watch_app: an Argo application name, on a kustomize repository")
	case r.DeployApp != "" && (!appNameRe.MatchString(r.DeployApp) || !strings.HasPrefix(r.Upstream, "gitea:")):
		return errors.New("deploy_app: an Argo application name, on a gitea repository")
	case r.ObserveMinutes < 0 || r.ObserveMinutes > 120:
		return errors.New("observe_minutes: 0-120")
	case r.DeployAuthority != "" && r.DeployAuthority != "A2" && r.DeployAuthority != "A3":
		return errors.New("deploy_authority: A2 or A3")
	case r.DeployAuthority == "A3" && r.DeployApp == "":
		return errors.New("deploy_authority A3 needs a deploy_app")
	}
	return nil
}

// Responsibility is owner-defined recurring work (design §5, §6.3): what to
// do, for which project, how often, within which scope and budget. The
// control plane creates one assignment per period from it. It grants
// nothing: each action the assignment takes is still decided by grants and
// rules, and the scope here can only narrow them.
type Responsibility struct {
	ID            string   `json:"id"`
	Project       string   `json:"project"`
	Objective     string   `json:"objective"`
	ContextClass  string   `json:"context_class"`
	Every         string   `json:"every"`            // Go duration, 1h to 744h
	Offset        string   `json:"offset,omitempty"` // into each period, from the Unix epoch in UTC; < every
	Actions       []string `json:"actions"`
	Resources     []string `json:"resources"`
	BudgetUSD     float64  `json:"budget_usd"`
	DeadlineHours float64  `json:"deadline_hours"`
	MaxAttempts   int      `json:"max_attempts,omitempty"`
	Model         string   `json:"model,omitempty"`
	Suspended     bool     `json:"suspended"`
	// OnAlert makes the responsibility alert-triggered (M4.1) instead of
	// periodic: exactly one of Every and OnAlert is set.
	OnAlert *AlertTrigger `json:"on_alert,omitempty"`
}

// AlertTrigger: which received alerts start a run, and how often. Alerts
// about familiar itself never do (a failed run would trigger another).
type AlertTrigger struct {
	Severities        []string `json:"severities"`                   // e.g. ["warning","critical"]
	ExcludeAlertnames []string `json:"exclude_alertnames,omitempty"` // never these
	Cooldown          string   `json:"cooldown"`                     // per alert fingerprint, Go duration 10m-168h
	PerDay            int      `json:"per_day"`                      // runs started in any 24 h, 1-50
}

// CooldownDuration (valid once the document loaded).
func (a AlertTrigger) CooldownDuration() time.Duration {
	d, _ := time.ParseDuration(a.Cooldown)
	return d
}

// Period is the responsibility's cadence (valid once the document loaded).
func (r Responsibility) Period() (every, offset time.Duration) {
	every, _ = time.ParseDuration(r.Every)
	if r.Offset != "" {
		offset, _ = time.ParseDuration(r.Offset)
	}
	return every, offset
}

// ResponsibilityIDRe: short enough that "<id>-<yyyymmdd-hhmm>" is a valid
// assignment id. Responsibilities the control plane itself uses are reserved.
var ResponsibilityIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

var reservedResponsibilities = []string{"conversation", "research", "release"}

func checkResponsibility(r Responsibility, projects map[string]bool) error {
	if r.OnAlert != nil {
		return checkAlertResponsibility(r, projects)
	}
	every, err := time.ParseDuration(r.Every)
	var offset time.Duration
	if err == nil && r.Offset != "" {
		offset, err = time.ParseDuration(r.Offset)
	}
	switch {
	case !ResponsibilityIDRe.MatchString(r.ID) || slices.Contains(reservedResponsibilities, r.ID):
		return errors.New("id: 2-40 lowercase letters, digits and dashes, not a reserved name")
	case !projects[r.Project]:
		return fmt.Errorf("project %q holds no grant", r.Project)
	case r.Objective == "" || len(r.Objective) > 8000:
		return errors.New("objective: 1-8000 bytes")
	case ClassRank(r.ContextClass) < 0:
		return fmt.Errorf("context_class %q", r.ContextClass)
	case err != nil:
		return fmt.Errorf("every/offset: %w", err)
	case every < time.Hour || every > 744*time.Hour:
		return errors.New("every: 1h to 744h")
	case offset < 0 || offset >= every:
		return errors.New("offset: 0 up to every")
	case r.BudgetUSD <= 0 || r.BudgetUSD > 100:
		return errors.New("budget_usd: (0, 100]")
	case r.DeadlineHours <= 0 || time.Duration(r.DeadlineHours*float64(time.Hour)) > every:
		return errors.New("deadline_hours: positive, at most one period")
	case r.MaxAttempts < 0 || r.MaxAttempts > 10:
		return errors.New("max_attempts: 0-10 (0 = 3)")
	}
	if err := checkPatterns("actions", r.Actions); err != nil {
		return err
	}
	return checkPatterns("resources", r.Resources)
}

func checkAlertResponsibility(r Responsibility, projects map[string]bool) error {
	a := r.OnAlert
	cd, err := time.ParseDuration(a.Cooldown)
	switch {
	case r.Every != "" || r.Offset != "":
		return errors.New("on_alert: no every or offset (a responsibility is periodic or alert-triggered)")
	case !ResponsibilityIDRe.MatchString(r.ID) || len(r.ID) > 24 || slices.Contains(reservedResponsibilities, r.ID):
		return errors.New("id: 2-24 lowercase letters, digits and dashes (alert runs append the alert's name), not a reserved name")
	case !projects[r.Project]:
		return fmt.Errorf("project %q holds no grant", r.Project)
	case r.Objective == "" || len(r.Objective) > 8000:
		return errors.New("objective: 1-8000 bytes")
	case ClassRank(r.ContextClass) < 0:
		return fmt.Errorf("context_class %q", r.ContextClass)
	case len(a.Severities) == 0 || len(a.Severities) > 8:
		return errors.New("on_alert.severities: 1-8 values")
	case len(a.ExcludeAlertnames) > 64:
		return errors.New("on_alert.exclude_alertnames: at most 64")
	case err != nil || cd < 10*time.Minute || cd > 168*time.Hour:
		return errors.New("on_alert.cooldown: a duration, 10m to 168h")
	case a.PerDay < 1 || a.PerDay > 50:
		return errors.New("on_alert.per_day: 1-50")
	case r.BudgetUSD <= 0 || r.BudgetUSD > 100:
		return errors.New("budget_usd: (0, 100]")
	case r.DeadlineHours <= 0 || r.DeadlineHours > 24:
		return errors.New("deadline_hours: (0, 24]")
	case r.MaxAttempts < 0 || r.MaxAttempts > 10:
		return errors.New("max_attempts: 0-10 (0 = 3)")
	}
	for _, v := range append(append([]string{}, a.Severities...), a.ExcludeAlertnames...) {
		if v == "" || len(v) > 100 {
			return errors.New("on_alert: severities and alert names are 1-100 characters")
		}
	}
	if err := checkPatterns("actions", r.Actions); err != nil {
		return err
	}
	return checkPatterns("resources", r.Resources)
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

	classes, err := checkModels(d.Models)
	if err != nil {
		return nil, err
	}
	for i := range d.Grants { // c.doc shares this slice
		g := &d.Grants[i]
		if g.Resources, err = expandModelClasses(g.Resources, classes); err != nil {
			return nil, fmt.Errorf("grant %s: %w", g.ID, err)
		}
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
	projects := map[string]bool{}
	for _, g := range d.Grants {
		projects[g.Project] = true
	}
	for _, r := range d.Responsibilities {
		if err := uniq("responsibility", r.ID); err != nil {
			return nil, err
		}
		if err := checkResponsibility(r, projects); err != nil {
			return nil, fmt.Errorf("responsibility %s: %w", r.ID, err)
		}
	}
	upstreams := map[string]bool{}
	for _, r := range d.Repos {
		if err := uniq("repo", r.ID); err != nil {
			return nil, err
		}
		if err := checkRepo(r, projects); err != nil {
			return nil, fmt.Errorf("repo %s: %w", r.ID, err)
		}
		if upstreams[strings.ToLower(r.Upstream)] {
			return nil, fmt.Errorf("repo %s: upstream listed twice", r.ID)
		}
		upstreams[strings.ToLower(r.Upstream)] = true
	}
	for _, r := range d.Repos {
		if r.DeployRepo == "" {
			continue
		}
		var dr *Repo
		for i := range d.Repos {
			if d.Repos[i].ID == r.DeployRepo {
				dr = &d.Repos[i]
			}
		}
		switch {
		case dr == nil:
			return nil, fmt.Errorf("repo %s: deploy_repo %q is not a listed repository", r.ID, r.DeployRepo)
		case dr.ID == r.ID || dr.Toolchain != "kustomize":
			return nil, fmt.Errorf("repo %s: deploy_repo %q must be another, kustomize repository", r.ID, r.DeployRepo)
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
