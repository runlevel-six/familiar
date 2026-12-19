// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Assignment spend (OD-15: internal budgets with pre-request reservations;
// provider limits are only a backstop). A broker that spends money (model-gate)
// reserves an estimate when the control plane allows the call, and settles
// it with the real (or conservatively estimated) cost afterwards. A
// reservation never settled stays charged: the conservative reading of an
// outcome nobody reported.

const SpendSchema = `
CREATE TABLE IF NOT EXISTS spend(
  op_id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  fence INTEGER NOT NULL,
  broker TEXT NOT NULL,
  reserved_usd REAL NOT NULL,
  charged_usd REAL NOT NULL DEFAULT 0,
  status TEXT NOT NULL CHECK(status IN ('reserved','settled')),
  created_ns INTEGER NOT NULL,
  settled_ns INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS spend_assignment ON spend(assignment_id);
`

var ErrSpend = errors.New("spend")

// ReserveOp reserves usd against the live execution's assignment for one
// operation, in one transaction with the budget check. An operation id is
// single-use: a second reservation for it is refused, whatever the first one's
// state, so one reservation can never cover two upstream calls (review IR-05).
// A new attempt needs a new operation id and its own reservation.
func (c *Controller) ReserveOp(ctx context.Context, fence int64, opID, broker string, usd float64) error {
	if usd < 0 || math.IsNaN(usd) || math.IsInf(usd, 0) || usd > 1000 {
		return fmt.Errorf("%w: reservation out of range", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var have string
		err = tx.QueryRowContext(ctx, `SELECT assignment_id FROM spend WHERE op_id=?`, opID).Scan(&have)
		if err == nil {
			return fmt.Errorf("%w: operation %s already has a reservation", ErrConflict, opID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE assignments SET spent_usd=spent_usd+?
			WHERE id=? AND spent_usd+children_reserved_usd+? <= budget_usd+1e-9`, usd, id, usd)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrBudget
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO spend(op_id,assignment_id,fence,broker,reserved_usd,status,created_ns) VALUES(?,?,?,?,?,'reserved',?)`,
			opID, id, fence, broker, usd, c.Now().UnixNano())
		return err
	})
}

// SettleOp replaces a reservation by the cost the broker reports. Only the
// broker that reserved may settle, once; the execution need not be live
// (a stream may end after a cancel). The real cost is charged even if it
// overruns the budget: the money is spent; the next reservation then fails.
func (c *Controller) SettleOp(ctx context.Context, opID, broker string, usd float64) (assignment string, err error) {
	if usd < 0 || math.IsNaN(usd) || math.IsInf(usd, 0) || usd > 1000 {
		return "", fmt.Errorf("%w: charge out of range", ErrPolicy)
	}
	err = c.tx(ctx, func(tx *sql.Tx) error {
		var reserved float64
		var owner, status string
		err := tx.QueryRowContext(ctx, `SELECT assignment_id, broker, reserved_usd, status FROM spend WHERE op_id=?`, opID).
			Scan(&assignment, &owner, &reserved, &status)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case owner != broker:
			return fmt.Errorf("%w: reserved by another broker", ErrConflict)
		case status != "reserved":
			return fmt.Errorf("%w: already settled", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spend SET charged_usd=?, status='settled', settled_ns=? WHERE op_id=?`, usd, c.Now().UnixNano(), opID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE assignments SET spent_usd=spent_usd+? WHERE id=?`, usd-reserved, assignment)
		return err
	})
	return assignment, err
}

// BudgetSuspension starts the reason of an assignment suspended because a
// call didn't fit its budget; raising the budget resumes it.
const BudgetSuspension = "budget: "

// RaiseBudget raises an assignment's budget to usd (never lowers it; at most
// maxUSD). An assignment suspended for budget goes back to the queue in the
// same step if the new budget leaves room, its deadline hasn't passed and no
// effects are unresolved. The owner's waiting message is then answered by a
// new execution.
func (c *Controller) RaiseBudget(ctx context.Context, id string, usd, maxUSD float64) (resumed bool, err error) {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 || usd > maxUSD {
		return false, fmt.Errorf("%w: budget must be in (0, %g]", ErrPolicy, maxUSD)
	}
	err = c.tx(ctx, func(tx *sql.Tx) error {
		var state, reason string
		var budget, spent, children float64
		var deadline, open int64
		err := tx.QueryRowContext(ctx, `SELECT state, reason, budget_usd, spent_usd, children_reserved_usd, deadline_ns,
			(SELECT count(*) FROM operations WHERE assignment_id=? AND status IN ('needs_owner','conflict','dispatched','uncertain'))
			FROM assignments WHERE id=?`, id, id).Scan(&state, &reason, &budget, &spent, &children, &deadline, &open)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case State(state).Terminal():
			return fmt.Errorf("%w: assignment is %s", ErrTransition, state)
		case usd <= budget:
			return fmt.Errorf("%w: the budget is already $%.2f; it can only be raised", ErrConflict, budget)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE assignments SET budget_usd=? WHERE id=?`, usd, id); err != nil {
			return err
		}
		if err := c.touch(ctx, tx, id); err != nil {
			return err
		}
		if State(state) == Suspended && strings.HasPrefix(reason, BudgetSuspension) &&
			spent+children < usd && deadline > c.Now().UnixNano() && open == 0 {
			resumed = true
			return c.move(ctx, tx, id, Queued, fmt.Sprintf("budget raised to $%.2f", usd), "")
		}
		return nil
	})
	return resumed, err
}
