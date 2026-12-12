// SPDX-License-Identifier: Apache-2.0

package ctrl

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
)

// Op is an effect as the broker sees it. ID is the idempotency key.
type Op struct {
	ID, AssignmentID, Kind, Target, Artifact string
	RetrySafe                                bool
}

// ErrNotPerformed is a broker's definite answer that the effect did not
// happen. Any other error from Execute is ambiguous.
var ErrNotPerformed = errors.New("effect definitely not performed")

// Broker executes effects and can inspect external state for an operation
// (PR exists? commit merged? Argo synced?) by its canonical identity.
type Broker interface {
	Execute(ctx context.Context, op Op) (result string, err error)
	Inspect(ctx context.Context, op Op) (happened, known bool, result string, err error)
}

type Effect struct {
	OpID, Kind, Target, Artifact string
	RetrySafe                    bool
	ApprovalID, Fingerprint      string // required for effects the policy says need approval
}

var (
	kindRe   = regexp.MustCompile(`^[a-z][a-z0-9_.]{1,63}$`)
	targetRe = regexp.MustCompile(`^[A-Za-z0-9:/._@-]{1,200}$`)
	opIDRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)
)

// RecordEffect writes the intended effect before anything is attempted
// (outbox). Only structured, bounded fields are accepted: no free text,
// prompts or context in the durable history (data policy).
func (c *Controller) RecordEffect(ctx context.Context, fence int64, e Effect) error {
	if !opIDRe.MatchString(e.OpID) || !kindRe.MatchString(e.Kind) || !targetRe.MatchString(e.Target) ||
		(e.Artifact != "" && !digestRe.MatchString(e.Artifact)) {
		return fmt.Errorf("%w: effect fields must be ids, kinds, canonical targets and digests", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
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
		var st, kind, target, artifact string
		err = tx.QueryRowContext(ctx, `SELECT status,kind,target,artifact FROM operations WHERE id=?`, e.OpID).Scan(&st, &kind, &target, &artifact)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case kind != e.Kind || target != e.Target || artifact != e.Artifact:
			return fmt.Errorf("%w: operation id reused for a different effect", ErrConflict)
		case st == "abandoned":
			// A new attempt re-requests an effect its predecessor never dispatched.
			_, err = tx.ExecContext(ctx, `UPDATE operations SET status='requested', fence=?, approval_id=?, fingerprint=? WHERE id=?`,
				fence, e.ApprovalID, e.Fingerprint, e.OpID)
			return err
		default:
			return nil // already recorded: idempotent
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO operations(id,assignment_id,fence,kind,target,artifact,retry_safe,approval_id,fingerprint,status,created_ns)
			VALUES(?,?,?,?,?,?,?,?,?,'requested',?)`, e.OpID, id, fence, e.Kind, e.Target, e.Artifact, e.RetrySafe, e.ApprovalID, e.Fingerprint, c.Now().UnixNano())
		return err
	})
}

// Dispatch attempts requested effects. Per operation: (1) in one
// transaction, check the requesting execution is still live, consume the
// approval atomically with reserving the effect, mark it dispatched;
// (2) call the broker; (3) record the outcome. A crash between (1) and (3)
// leaves it dispatched, and Reconcile inspects before anything is retried.
func (c *Controller) Dispatch(ctx context.Context, b Broker) (done int, err error) {
	for {
		var op Op
		var fence int64
		var approval, fp string
		err := c.db.QueryRowContext(ctx, `SELECT id,assignment_id,kind,target,artifact,retry_safe,fence,approval_id,fingerprint
			FROM operations WHERE status='requested' ORDER BY created_ns LIMIT 1`).
			Scan(&op.ID, &op.AssignmentID, &op.Kind, &op.Target, &op.Artifact, &op.RetrySafe, &fence, &approval, &fp)
		if errors.Is(err, sql.ErrNoRows) {
			return done, nil
		}
		if err != nil {
			return done, err
		}
		proceed := false
		err = c.tx(ctx, func(tx *sql.Tx) error {
			if _, err := c.liveFence(ctx, tx, fence); err != nil {
				// The worker that asked was replaced, parked or cancelled:
				// its intent no longer stands.
				_, err := tx.ExecContext(ctx, `UPDATE operations SET status='abandoned', result='requesting execution no longer live' WHERE id=?`, op.ID)
				return err
			}
			if approval != "" {
				res, err := tx.ExecContext(ctx, `UPDATE approvals SET status='consumed', consumed_by=? WHERE id=? AND status='approved' AND fingerprint=? AND expires_ns>?`,
					op.ID, approval, fp, c.Now().UnixNano())
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n != 1 {
					_, err := tx.ExecContext(ctx, `UPDATE operations SET status='abandoned', result='approval no longer valid' WHERE id=?`, op.ID)
					return err
				}
			}
			proceed = true
			_, err := tx.ExecContext(ctx, `UPDATE operations SET status='dispatched', attempts=attempts+1 WHERE id=?`, op.ID)
			return err
		})
		if err != nil {
			return done, err
		}
		if !proceed {
			continue
		}
		c.crash("dispatch.after-mark")
		result, xerr := b.Execute(ctx, op)
		c.crash("dispatch.after-execute")
		status := "done"
		switch {
		case xerr == nil:
			done++
		case errors.Is(xerr, ErrNotPerformed):
			status, result = "failed", xerr.Error()
		default:
			status, result = "uncertain", xerr.Error()
		}
		if _, err := c.db.ExecContext(ctx, `UPDATE operations SET status=?, result=? WHERE id=? AND status='dispatched'`, status, result, op.ID); err != nil {
			return done, err
		}
	}
}

// Reconcile settles dispatched (crash) and uncertain (ambiguous) operations
// by inspecting external state. Never re-executes: an effect that definitely
// did not happen becomes requested again only if retry-safe; one whose
// state can't be determined goes to the owner and blocks its assignment.
func (c *Controller) Reconcile(ctx context.Context, b Broker) (settled int, err error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id,assignment_id,kind,target,artifact,retry_safe,approval_id FROM operations WHERE status IN ('dispatched','uncertain')`)
	if err != nil {
		return 0, err
	}
	type item struct {
		op       Op
		approval string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.op.ID, &it.op.AssignmentID, &it.op.Kind, &it.op.Target, &it.op.Artifact, &it.op.RetrySafe, &it.approval); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, it := range items {
		happened, known, result, ierr := b.Inspect(ctx, it.op)
		err := c.tx(ctx, func(tx *sql.Tx) error {
			set := func(status, res string) error {
				_, err := tx.ExecContext(ctx, `UPDATE operations SET status=?, result=? WHERE id=?`, status, res, it.op.ID)
				return err
			}
			switch {
			case ierr == nil && known && happened:
				settled++
				return set("done", "reconciled: "+result)
			case ierr == nil && known:
				settled++
				// Definitely not performed: the approval is unused again.
				if it.approval != "" {
					if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status='approved', consumed_by='' WHERE id=? AND consumed_by=? AND expires_ns>?`,
						it.approval, it.op.ID, c.Now().UnixNano()); err != nil {
						return err
					}
				}
				if it.op.RetrySafe {
					return set("requested", "reconciled: not performed; retry-safe")
				}
				return set("failed", "reconciled: not performed")
			default:
				if err := set("needs_owner", "external state unknown"); err != nil {
					return err
				}
				var st State
				if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, it.op.AssignmentID).Scan(&st); err != nil {
					return err
				}
				if st.Terminal() || st == Blocked {
					return nil
				}
				if _, err := c.closeOpen(ctx, tx, it.op.AssignmentID, "blocked_on_unknown_effect"); err != nil {
					return err
				}
				return c.move(ctx, tx, it.op.AssignmentID, Blocked, "effect "+it.op.ID+" outcome unknown", "")
			}
		})
		if err != nil {
			return settled, err
		}
	}
	return settled, nil
}

// OpStatus is for tests and the API.
func (c *Controller) OpStatus(ctx context.Context, id string) (status, result string, attempts int, err error) {
	err = c.db.QueryRowContext(ctx, `SELECT status,result,attempts FROM operations WHERE id=?`, id).Scan(&status, &result, &attempts)
	return
}
