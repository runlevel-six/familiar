// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// --- effect policy (trusted configuration, ADR-0005 requirement 10) ---

// RetryMode says when an operation of a kind may be attempted again. It is
// owner/trusted configuration per capability, never the worker's claim.
type RetryMode int

const (
	// RetryNever: destructive, irreversible or poorly reconcilable effects.
	RetryNever RetryMode = iota
	// RetryIfProvenNotApplied: retry only when trusted reconciliation proves
	// the effect did not happen and no earlier attempt can still commit.
	RetryIfProvenNotApplied
	// RetryIdempotent: the external system dedupes by the operation id (or an
	// atomic precondition), so even an indeterminate attempt may be retried.
	RetryIdempotent
)

type EffectPolicy struct {
	Retry       RetryMode
	MaxAttempts int // attempts of the logical operation, including the first
}

// --- broker contract ---

// Op is an effect as the broker sees it. ID is the logical operation (and
// external idempotency key); Attempt identifies this try.
type Op struct {
	ID, AssignmentID, Kind, Target, Artifact string
	Attempt                                  int64
}

type Outcome string

const (
	Applied       Outcome = "applied"
	NotApplied    Outcome = "not_applied"
	Indeterminate Outcome = "indeterminate"
	Conflict      Outcome = "conflict"
)

// Proof qualifies NotApplied (requirement 9): not seeing an effect is not
// enough; the broker must know no earlier attempt can still commit.
type Proof string

const (
	ProofNone         Proof = ""
	ProofFenced       Proof = "fenced"       // earlier attempts can no longer commit (e.g. request deadline passed, credential revoked)
	ProofPrecondition Proof = "precondition" // an atomic precondition / idempotency key prevents a duplicate
)

// Verdict comes from trusted, operation-specific broker logic (requirement
// 13), never from a model or a worker.
type Verdict struct {
	Outcome  Outcome
	Proof    Proof
	Evidence string
}

// Execute's errors: a *VerdictError carries the broker's trusted verdict
// (refused before effect, precondition conflict); anything else is
// indeterminate.
type VerdictError struct{ V Verdict }

func (e *VerdictError) Error() string {
	return fmt.Sprintf("%s (%s): %s", e.V.Outcome, e.V.Proof, e.V.Evidence)
}

type Broker interface {
	Execute(ctx context.Context, op Op) (result string, err error)
	Inspect(ctx context.Context, op Op) (Verdict, error)
}

// AuditEvent goes to the independent audit sink (requirement 14); the
// controller's own tables are operational state.
type AuditEvent struct {
	Kind, Assignment, Op string
	Attempt              int64
	Outcome, Evidence    string
}

type Effect struct {
	OpID, Kind, Target, Artifact string
	ApprovalID, Fingerprint      string // required for effects the policy says need approval
}

var (
	kindRe   = regexp.MustCompile(`^[a-z][a-z0-9_.]{1,63}$`)
	targetRe = regexp.MustCompile(`^[A-Za-z0-9:/._@-]{1,200}$`)
	opIDRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)
)

const maxReconcileTries = 3

func (c *Controller) backoff(n int) time.Duration {
	d := c.cfg.RetryBase << max(n-1, 0)
	return min(d, c.cfg.RetryMax)
}

func (c *Controller) audit(e AuditEvent) {
	if c.Audit != nil {
		c.Audit(e)
	}
}

// RecordEffect writes the intended effect before anything is attempted
// (outbox). Only structured, bounded fields; unknown kinds refused. A
// re-record with identical inputs continues the same logical operation
// (a new attempt of the assignment does not create a new operation).
func (c *Controller) RecordEffect(ctx context.Context, fence int64, e Effect) error {
	if !opIDRe.MatchString(e.OpID) || !kindRe.MatchString(e.Kind) || !targetRe.MatchString(e.Target) ||
		(e.Artifact != "" && !digestRe.MatchString(e.Artifact)) {
		return fmt.Errorf("%w: effect fields must be ids, kinds, canonical targets and digests", ErrPolicy)
	}
	if _, ok := c.cfg.Effects[e.Kind]; !ok {
		return fmt.Errorf("%w: no effect policy for kind %q", ErrPolicy, e.Kind)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var st, aid, kind, target, artifact, appr, fp string
		err = tx.QueryRowContext(ctx, `SELECT status,assignment_id,kind,target,artifact,approval_id,fingerprint FROM operations WHERE id=?`, e.OpID).
			Scan(&st, &aid, &kind, &target, &artifact, &appr, &fp)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case aid != id || kind != e.Kind || target != e.Target || artifact != e.Artifact || appr != e.ApprovalID || fp != e.Fingerprint:
			return fmt.Errorf("%w: operation id reused with different inputs", ErrConflict)
		case st == "abandoned":
			_, err = tx.ExecContext(ctx, `UPDATE operations SET status='requested', fence=? WHERE id=?`, fence, e.OpID)
			return err
		default:
			return nil // same logical operation: idempotent, whatever its state
		}
		if e.ApprovalID != "" {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM approvals WHERE id=? AND assignment_id=? AND status='approved' AND fingerprint=? AND expires_ns>?`,
				e.ApprovalID, id, e.Fingerprint, c.Now().UnixNano()).Scan(&n); err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("%w: approval missing, used, expired or for another effect", ErrConflict)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO operations(id,assignment_id,fence,kind,target,artifact,retry_safe,approval_id,fingerprint,status,created_ns)
			VALUES(?,?,?,?,?,?,0,?,?,'requested',?)`, e.OpID, id, fence, e.Kind, e.Target, e.Artifact, e.ApprovalID, e.Fingerprint, c.Now().UnixNano())
		return err
	})
}

type opRow struct {
	op               Op
	fence            int64
	approval, fp     string
	attempts, rtries int
}

// Dispatch attempts due operations. Per attempt: revalidate (current policy,
// revocation, approval, inputs, admission, budget), then in one transaction
// claim it with compare-and-set (concurrent dispatchers can't both send it),
// check a live execution of its assignment, consume or re-check the approval,
// and record the attempt; then call the broker; then record the outcome.
func (c *Controller) Dispatch(ctx context.Context, b Broker) (applied int, err error) {
	due := []string{}
	rows, err := c.db.QueryContext(ctx, `SELECT id FROM operations WHERE status='requested' AND next_try_ns<=? ORDER BY created_ns LIMIT 100`, c.Now().UnixNano())
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		due = append(due, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	skip := map[string]bool{}
	for _, opID := range due {
		var r opRow
		err := c.db.QueryRowContext(ctx, `SELECT id,assignment_id,kind,target,artifact,fence,approval_id,fingerprint,attempts,reconcile_tries
			FROM operations WHERE id=? AND status='requested'`, opID).
			Scan(&r.op.ID, &r.op.AssignmentID, &r.op.Kind, &r.op.Target, &r.op.Artifact, &r.fence, &r.approval, &r.fp, &r.attempts, &r.rtries)
		if errors.Is(err, sql.ErrNoRows) {
			continue // settled or claimed meanwhile
		}
		if err != nil {
			return applied, err
		}
		if c.Revalidate != nil {
			if verr := c.Revalidate(ctx, r.op); verr != nil {
				err := c.tx(ctx, func(tx *sql.Tx) error {
					return c.settle(ctx, tx, r, 0, Verdict{Outcome: Conflict, Evidence: "revalidation failed: " + verr.Error()}, false)
				})
				if err != nil {
					return applied, err
				}
				continue
			}
		}
		claimed := false
		err = c.tx(ctx, func(tx *sql.Tx) error {
			// A first attempt needs the execution that asked to be live; a
			// retry continues the logical operation under any live execution
			// of the same assignment (the worker may have been replaced).
			live := r.fence
			if r.attempts > 0 {
				live = 0
				_ = tx.QueryRowContext(ctx, `SELECT e.fence FROM executions e JOIN assignments a ON a.id=e.assignment_id
					WHERE e.assignment_id=? AND e.ended_ns=0 AND e.lease_expires_ns>? AND a.state IN ('running','verifying') AND a.cancel_requested=0`,
					r.op.AssignmentID, c.Now().UnixNano()).Scan(&live)
				if live == 0 {
					skip[r.op.ID] = true // waits for the assignment's next execution
					return nil
				}
			}
			if _, err := c.liveFence(ctx, tx, live); err != nil {
				_, err := tx.ExecContext(ctx, `UPDATE operations SET status='abandoned', result='requesting execution no longer live' WHERE id=? AND status='requested'`, r.op.ID)
				return err
			}
			if r.approval != "" {
				// First attempt consumes the approval; a retry continues it and
				// needs it still consumed by this operation, unexpired, unrevoked.
				q := `UPDATE approvals SET status='consumed', consumed_by=? WHERE id=? AND status='approved' AND fingerprint=? AND expires_ns>?`
				if r.attempts > 0 {
					q = `UPDATE approvals SET status='consumed' WHERE consumed_by=? AND id=? AND status='consumed' AND fingerprint=? AND expires_ns>?`
				}
				res, err := tx.ExecContext(ctx, q, r.op.ID, r.approval, r.fp, c.Now().UnixNano())
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n != 1 {
					return c.settle(ctx, tx, r, 0, Verdict{Outcome: Conflict, Evidence: "approval no longer valid: fresh authorization required"}, false)
				}
			}
			res, err := tx.ExecContext(ctx, `UPDATE operations SET status='dispatched', attempts=attempts+1, fence=? WHERE id=? AND status='requested'`, live, r.op.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return nil // another dispatcher claimed it
			}
			ins, err := tx.ExecContext(ctx, `INSERT INTO op_attempts(op_id,n,fence,started_ns) VALUES(?,?,?,?)`, r.op.ID, r.attempts+1, live, c.Now().UnixNano())
			if err != nil {
				return err
			}
			r.op.Attempt, _ = ins.LastInsertId()
			r.attempts++
			claimed = true
			return nil
		})
		if err != nil {
			return applied, err
		}
		if !claimed {
			continue
		}
		c.audit(AuditEvent{Kind: "effect.attempt", Assignment: r.op.AssignmentID, Op: r.op.ID, Attempt: r.op.Attempt})
		c.crash("dispatch.after-mark")
		result, xerr := b.Execute(ctx, r.op)
		c.crash("dispatch.after-execute")
		v := Verdict{Outcome: Applied, Evidence: result}
		var ve *VerdictError
		switch {
		case xerr == nil:
		case errors.As(xerr, &ve):
			v = ve.V
		default:
			v = Verdict{Outcome: Indeterminate, Evidence: xerr.Error()}
		}
		if v.Outcome == Applied {
			applied++
		}
		if err := c.tx(ctx, func(tx *sql.Tx) error { return c.settle(ctx, tx, r, r.op.Attempt, v, false) }); err != nil {
			return applied, err
		}
	}
	return applied, nil
}

// Reconcile settles dispatched (crash) and uncertain operations by asking
// the broker's operation-specific inspection. It never executes anything.
func (c *Controller) Reconcile(ctx context.Context, b Broker) (settled int, err error) {
	rows, err := c.db.QueryContext(ctx, `SELECT o.id,o.assignment_id,o.kind,o.target,o.artifact,o.fence,o.approval_id,o.fingerprint,o.attempts,o.reconcile_tries,
		COALESCE((SELECT max(attempt_id) FROM op_attempts WHERE op_id=o.id),0)
		FROM operations o WHERE o.status IN ('dispatched','uncertain') AND o.next_try_ns<=?`, c.Now().UnixNano())
	if err != nil {
		return 0, err
	}
	var items []opRow
	for rows.Next() {
		var r opRow
		if err := rows.Scan(&r.op.ID, &r.op.AssignmentID, &r.op.Kind, &r.op.Target, &r.op.Artifact, &r.fence, &r.approval, &r.fp, &r.attempts, &r.rtries, &r.op.Attempt); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range items {
		v, ierr := b.Inspect(ctx, r.op)
		if ierr != nil {
			v = Verdict{Outcome: Indeterminate, Evidence: "inspection failed: " + ierr.Error()}
		}
		if err := c.tx(ctx, func(tx *sql.Tx) error { return c.settle(ctx, tx, r, r.op.Attempt, v, true) }); err != nil {
			return settled, err
		}
		settled++
	}
	return settled, nil
}

// settle applies a verdict to a logical operation (one transaction).
func (c *Controller) settle(ctx context.Context, tx *sql.Tx, r opRow, attempt int64, v Verdict, inspected bool) error {
	pol := c.cfg.Effects[r.op.Kind]
	now := c.Now()
	// Not seeing an effect is not proof (requirement 9).
	if v.Outcome == NotApplied && v.Proof == ProofNone {
		v = Verdict{Outcome: Indeterminate, Evidence: "not visible, but an earlier attempt may still commit: " + v.Evidence}
	}
	if attempt > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE op_attempts SET ended_ns=?, outcome=?, evidence=? WHERE attempt_id=?`,
			now.UnixNano(), string(v.Outcome)+proofSuffix(v.Proof), v.Evidence, attempt); err != nil {
			return err
		}
	}
	set := func(status, result string, extra string, args ...any) error {
		q := `UPDATE operations SET status=?, result=?` + extra + ` WHERE id=?`
		a := append([]any{status, result}, args...)
		_, err := tx.ExecContext(ctx, q, append(a, r.op.ID)...)
		c.audit(AuditEvent{Kind: "effect." + status, Assignment: r.op.AssignmentID, Op: r.op.ID, Attempt: attempt, Outcome: string(v.Outcome), Evidence: v.Evidence})
		return err
	}
	retryable := func() bool {
		switch pol.Retry {
		case RetryIdempotent:
			return true
		case RetryIfProvenNotApplied:
			return v.Outcome == NotApplied
		}
		return false
	}
	switch v.Outcome {
	case Applied:
		return set("done", v.Evidence, "")
	case NotApplied, Indeterminate:
		if v.Outcome == NotApplied || pol.Retry == RetryIdempotent {
			if retryable() && r.attempts < pol.MaxAttempts {
				return set("requested", "retry: "+v.Evidence, ", next_try_ns=?, reconcile_tries=0", now.Add(c.backoff(r.attempts)).UnixNano())
			}
			if v.Outcome == NotApplied {
				why := "not applied; retry not allowed for this kind"
				if retryable() {
					why = "not applied; retry budget exhausted"
				}
				return set("failed", why+": "+v.Evidence, "")
			}
		}
		// Indeterminate: inspect at once after an ambiguous attempt; each
		// inspection that can't tell counts and backs off; then the owner.
		if !inspected {
			return set("uncertain", v.Evidence, ", next_try_ns=?", now.UnixNano())
		}
		if r.rtries+1 < maxReconcileTries {
			return set("uncertain", v.Evidence, ", reconcile_tries=reconcile_tries+1, next_try_ns=?", now.Add(c.backoff(r.rtries+1)).UnixNano())
		}
		if err := set("needs_owner", "outcome unknown after reconciliation: "+v.Evidence, ""); err != nil {
			return err
		}
		return c.blockFor(ctx, tx, r.op.AssignmentID, "effect "+r.op.ID+" outcome unknown")
	case Conflict:
		if err := set("conflict", v.Evidence, ""); err != nil {
			return err
		}
		return c.blockFor(ctx, tx, r.op.AssignmentID, "effect "+r.op.ID+" conflict: reassess, new authorization required")
	}
	return fmt.Errorf("unknown outcome %q", v.Outcome)
}

func proofSuffix(p Proof) string {
	if p == ProofNone {
		return ""
	}
	return "/" + string(p)
}

// blockFor fences and blocks a non-terminal assignment on an effect problem.
// A terminal assignment stays terminal: reconciliation finishes after it.
func (c *Controller) blockFor(ctx context.Context, tx *sql.Tx, id, reason string) error {
	var st State
	if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, id).Scan(&st); err != nil {
		return err
	}
	if st.Terminal() || st == Blocked {
		return nil
	}
	if _, err := c.closeOpen(ctx, tx, id, "blocked_on_effect"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET status='cancelled' WHERE assignment_id=? AND status='requested' AND attempts=0`, id); err != nil {
		return err
	}
	return c.move(ctx, tx, id, Blocked, reason, "")
}

// OwnerResolve records the owner's authenticated determination of an
// operation that reconciliation could not settle (with their evidence).
func (c *Controller) OwnerResolve(ctx context.Context, opID string, applied bool, owner, evidence string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		status := "failed"
		if applied {
			status = "done"
		}
		res, err := tx.ExecContext(ctx, `UPDATE operations SET status=?, result=? WHERE id=? AND status IN ('needs_owner','conflict')`,
			status, "resolved by "+owner+": "+evidence, opID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		c.audit(AuditEvent{Kind: "effect.owner_resolved", Op: opID, Outcome: status, Evidence: owner + ": " + evidence})
		return nil
	})
}

// OpStatus is for tests and the API.
func (c *Controller) OpStatus(ctx context.Context, id string) (status, result string, attempts int, err error) {
	err = c.db.QueryRowContext(ctx, `SELECT status,result,attempts FROM operations WHERE id=?`, id).Scan(&status, &result, &attempts)
	return
}

// Attempts lists an operation's attempts as "n:outcome".
func (c *Controller) Attempts(ctx context.Context, id string) ([]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT n, outcome FROM op_attempts WHERE op_id=? ORDER BY attempt_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n int
		var o string
		if err := rows.Scan(&n, &o); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("%d:%s", n, o))
	}
	return out, rows.Err()
}
