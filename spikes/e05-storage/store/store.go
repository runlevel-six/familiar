// SPDX-License-Identifier: Apache-2.0

// Package store is the E-05 spike's storage contract: the transactions the
// v3 control plane needs from its durable store (design §6), implemented by
// sqlitestore and filestore and checked by one shared suite (storetest).
// Not production code.
package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict") // precondition failed: version, status, lease, fence
	ErrExists   = errors.New("already exists with different content")
)

type Assignment struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Version  int64  `json:"version"`
	Body     string `json:"body"`     // opaque JSON for the spike
	Priority int64  `json:"priority"` // added by schema migration 2
}

type Approval struct {
	ID          string    `json:"id"`
	Fingerprint string    `json:"fingerprint"`
	ExpiresAt   time.Time `json:"expires_at"`
	Status      string    `json:"status"` // pending | consumed | revoked
	ConsumedBy  string    `json:"consumed_by,omitempty"`
}

type Operation struct {
	ID           string `json:"id"` // durable operation id = idempotency key
	AssignmentID string `json:"assignment_id"`
	Payload      string `json:"payload"`
	Status       string `json:"status"` // requested | done
	Result       string `json:"result,omitempty"`
}

type AuditEvent struct {
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Body string    `json:"body"`
}

// Store is the contract. Every method is one atomic transaction.
type Store interface {
	CreateAssignment(ctx context.Context, a Assignment) error
	// Transition moves an assignment from (version, from) to `to`, CAS-style.
	Transition(ctx context.Context, id string, version int64, from, to string) (int64, error)
	GetAssignment(ctx context.Context, id string) (Assignment, error)
	ListByState(ctx context.Context, state string) ([]Assignment, error)

	PutApproval(ctx context.Context, a Approval) error
	// ConsumeApproval succeeds once: pending, unexpired, same fingerprint.
	ConsumeApproval(ctx context.Context, id, fingerprint, opID string, now time.Time) error
	RevokeApproval(ctx context.Context, id string) error

	// AcquireLease returns a fencing token, strictly greater than any
	// earlier token for the assignment. Refused while another holder's
	// lease is live.
	AcquireLease(ctx context.Context, assignmentID, holder string, ttl time.Duration, now time.Time) (int64, error)

	// RecordOperation is idempotent for an identical operation; a different
	// payload under the same id is ErrExists.
	RecordOperation(ctx context.Context, op Operation) error
	// CompleteOperation records an effect's result, only under the current
	// live fence for its assignment.
	CompleteOperation(ctx context.Context, id, result string, fence int64, now time.Time) error
	GetOperation(ctx context.Context, id string) (Operation, error)

	AppendAudit(ctx context.Context, at time.Time, body string) (int64, error)
	AuditSince(ctx context.Context, seq int64, limit int) ([]AuditEvent, error)

	// Backup writes a consistent copy to path while the store is in use.
	Backup(ctx context.Context, path string) error
	Close() error
}
