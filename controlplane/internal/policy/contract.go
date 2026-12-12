// SPDX-License-Identifier: Apache-2.0

// Package policy is the control plane's application policy evaluator
// (ADR-0002): a typed, versioned authorization contract (design §5.2). Trusted Go owns the semantics: input validation, grant
// resolution from owner policy, scope intersection, deny precedence, approval
// validation, versioning and fail-closed behaviour. Rule conditions come from
// a pluggable backend (pred, generic predicates; CEL stays a tested
// alternative in spikes/e02-policy).
package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// Outcome is one of the four decisions in design §5.2.
type Outcome string

const (
	Allow           Outcome = "allow"
	RequireApproval Outcome = "require_approval"
	Deny            Outcome = "deny"
	Defer           Outcome = "defer"
)

// Request is built by a broker from the authenticated execution identity and
// authoritative records, never from caller-supplied privilege fields (S-02).
// Grants, destinations, skills and templates are NOT in the request: the
// engine resolves them from the owner's policy document.
type Request struct {
	Principal     Principal      `json:"principal"`
	Assignment    Assignment     `json:"assignment"`
	TemplateID    string         `json:"template_id"`
	Skill         *SkillRef      `json:"skill,omitempty"`
	Action        string         `json:"action"`
	Resource      map[string]any `json:"resource"` // "id" (canonical) + declared attributes
	Artifact      *Artifact      `json:"artifact,omitempty"`
	Verification  *Verification  `json:"verification,omitempty"`
	ContextClass  string         `json:"context_class,omitempty"`  // join of the context's labels
	DestinationID string         `json:"destination_id,omitempty"` // for transfers
	Environment   Environment    `json:"environment"`
	Approval      *Approval      `json:"approval,omitempty"` // looked up by the broker, never sent by a worker
}

type Principal struct {
	ExecutionID   string `json:"execution_id"`
	ProjectID     string `json:"project_id"`
	Authenticated bool   `json:"authenticated"`
}

// Assignment carries the assignment's own scope (authoritative record).
type Assignment struct {
	ID               string   `json:"id"`
	ResponsibilityID string   `json:"responsibility_id"`
	Actions          []string `json:"actions"`   // scope patterns
	Resources        []string `json:"resources"` // scope patterns
	Namespaces       []string `json:"namespaces"`
}

type SkillRef struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

type Artifact struct {
	Digest string `json:"digest"`
}

type Verification struct {
	Status         string `json:"status"`
	ArtifactDigest string `json:"artifact_digest"`
}

// Environment is current state from trusted collectors; absent numbers are
// absent facts (conditions naming them error and deny).
type Environment struct {
	Admission           string   `json:"admission"` // normal | pressure | degraded | stale | "" (unknown)
	MemoryRequestedFrac *float64 `json:"memory_requested_frac,omitempty"`
	MemoryUsedFrac      *float64 `json:"memory_used_frac,omitempty"`
	MetricsAgeSeconds   *float64 `json:"metrics_age_seconds,omitempty"`
}

// Approval is an owner decision bound to an effect fingerprint (S-05).
// Consumption (single use, replay) is the approval store's job: it reserves
// the approval atomically with the effect, outside this pure evaluator.
type Approval struct {
	ID            string    `json:"id"`
	Fingerprint   string    `json:"fingerprint"`
	PolicyVersion string    `json:"policy_version"`
	Approver      string    `json:"approver"`
	ExpiresAt     time.Time `json:"expires_at"`
	Revoked       bool      `json:"revoked"`
}

// Decision is what the evaluator returns; every field is audited.
type Decision struct {
	Outcome       Outcome `json:"outcome"`
	Reason        string  `json:"reason"`
	Rule          string  `json:"rule,omitempty"`
	Grant         string  `json:"grant,omitempty"`
	PolicyVersion string  `json:"policy_version"` // declared version + content digest
	Fingerprint   string  `json:"fingerprint,omitempty"`
}

// validate rejects requests missing the facts every decision needs (S-01).
func (r *Request) validate() error {
	switch {
	case !r.Principal.Authenticated:
		return errors.New("unauthenticated principal")
	case r.Principal.ExecutionID == "" || r.Principal.ProjectID == "":
		return errors.New("principal lacks execution or project")
	case r.Assignment.ID == "":
		return errors.New("no assignment")
	case r.TemplateID == "":
		return errors.New("no execution template")
	case r.Action == "":
		return errors.New("no action")
	case r.Resource == nil:
		return errors.New("no resource")
	}
	if id, ok := r.Resource["id"].(string); !ok || id == "" {
		return errors.New("no canonical resource id")
	}
	return nil
}

// Fingerprint identifies the exact effect an approval covers: action,
// canonical resource, artifact digest, project, destination, the context's
// data class, the execution template, the skill version and the policy
// version. A rise in the context's class (or any other change) makes an
// earlier approval inapplicable.
// encoding/json sorts map keys, so the encoding is canonical for these types.
func Fingerprint(r *Request, policyVersion string) string {
	digest, skill := "", ""
	if r.Artifact != nil {
		digest = r.Artifact.Digest
	}
	if r.Skill != nil {
		skill = r.Skill.ID + "@" + r.Skill.Digest
	}
	b, _ := json.Marshal(struct {
		Action   string         `json:"action"`
		Resource map[string]any `json:"resource"`
		Digest   string         `json:"digest"`
		Policy   string         `json:"policy"`
		Project  string         `json:"project"`
		Dest     string         `json:"destination"`
		Class    string         `json:"class"`
		Template string         `json:"template"`
		Skill    string         `json:"skill"`
	}{r.Action, r.Resource, digest, policyVersion, r.Principal.ProjectID, r.DestinationID, r.ContextClass, r.TemplateID, skill})
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}
