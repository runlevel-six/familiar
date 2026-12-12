// SPDX-License-Identifier: Apache-2.0

// Package policy is the E-02 spike: a typed, versioned authorization contract
// (design §5.2) whose matching, precedence, approval validation and fail-closed
// behaviour are trusted Go code, with rule conditions supplied by a pluggable
// backend (CEL or plain Go). Not production code.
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

// Request is built by a broker from authenticated identity and authoritative
// records, never from caller-supplied privilege fields (S-02).
type Request struct {
	Principal    Principal         `json:"principal"`
	Assignment   Assignment        `json:"assignment"`
	Action       string            `json:"action"`
	Resource     map[string]any    `json:"resource"`
	Artifact     *Artifact         `json:"artifact,omitempty"`
	Verification *Verification     `json:"verification,omitempty"`
	Environment  Environment       `json:"environment"`
	Approval     *Approval         `json:"approval,omitempty"` // looked up by the broker, not sent by the worker
}

type Principal struct {
	ExecutionID   string `json:"execution_id"`
	ProjectID     string `json:"project_id"`
	Authenticated bool   `json:"authenticated"`
}

type Assignment struct {
	ID               string   `json:"id"`
	ResponsibilityID string   `json:"responsibility_id"`
	Repositories     []string `json:"repositories"`
	Namespaces       []string `json:"namespaces"`
}

type Artifact struct {
	Digest string `json:"digest"`
}

type Verification struct {
	Status         string `json:"status"`
	ArtifactDigest string `json:"artifact_digest"`
}

type Environment struct {
	Admission string `json:"admission"` // normal | pressure | stale | unknown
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
	PolicyVersion string  `json:"policy_version"`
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
	case r.Action == "":
		return errors.New("no action")
	case r.Resource == nil || r.Resource["id"] == nil:
		return errors.New("no canonical resource id")
	}
	return nil
}

// Fingerprint identifies the exact effect an approval covers: action,
// canonical resource, artifact digest and policy version. Go's encoding/json
// sorts map keys, so the encoding is canonical for these types.
func Fingerprint(r *Request, policyVersion string) string {
	digest := ""
	if r.Artifact != nil {
		digest = r.Artifact.Digest
	}
	b, _ := json.Marshal(struct {
		Action   string         `json:"action"`
		Resource map[string]any `json:"resource"`
		Digest   string         `json:"digest"`
		Policy   string         `json:"policy"`
		Project  string         `json:"project"`
	}{r.Action, r.Resource, digest, policyVersion, r.Principal.ProjectID})
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}
