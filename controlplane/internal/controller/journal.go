// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Restore safety (ADR-0004 decision 6, OD-6 requirement S5).
//
// Every write transaction raises the journal high-water, and before it
// commits the new (high-water, epoch) is written to a witness kept outside
// the database's backup and restore path. At start a database whose
// high-water or epoch is below the witness is an older copy (a restore):
// before anything resumes, approvals that could have been used or revoked
// since are voided, open executions end, requested or dispatched effects
// become uncertain (a broker must inspect the outside world before anything
// repeats), active assignments are suspended for the owner, and the epoch
// rises so every execution token issued before is refused.

// JournalSchema is part of the controller's schema.
const JournalSchema = `
CREATE TABLE IF NOT EXISTS journal_state(
  id INTEGER PRIMARY KEY CHECK(id=1),
  hw INTEGER NOT NULL,
  epoch INTEGER NOT NULL);
INSERT OR IGNORE INTO journal_state(id,hw,epoch) VALUES(1,0,1);
`

// Witness is the independent record of the highest (high-water, epoch).
type Witness interface {
	// Load returns ok=false if there is no witness yet; an error if one
	// exists but can't be read (then nothing consequential may resume).
	Load() (hw, epoch int64, ok bool, err error)
	Store(hw, epoch int64) error
}

// FileWitness keeps the witness in a file that must not live in the
// database's directory or backup set (a separate volume or directory the
// restore procedure doesn't touch). Written atomically and synced.
type FileWitness struct{ Path string }

type witnessDoc struct {
	HW    int64 `json:"hw"`
	Epoch int64 `json:"epoch"`
}

func (w FileWitness) Load() (int64, int64, bool, error) {
	b, err := os.ReadFile(w.Path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	var d witnessDoc
	if err := json.Unmarshal(b, &d); err != nil || d.HW < 0 || d.Epoch < 1 {
		return 0, 0, false, fmt.Errorf("witness %s unreadable", w.Path)
	}
	return d.HW, d.Epoch, true, nil
}

func (w FileWitness) Store(hw, epoch int64) error {
	b, _ := json.Marshal(witnessDoc{hw, epoch})
	dir := filepath.Dir(w.Path)
	f, err := os.CreateTemp(dir, ".witness-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, w.Path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// bumpJournal raises the high-water inside a write transaction and records
// it in the witness before the transaction commits. If the commit then
// fails, the witness is ahead of the database, which the next start treats
// as a restore: conservative, never the other way round.
func (c *Controller) bumpJournal(ctx context.Context, tx *sql.Tx) error {
	var hw, epoch int64
	if err := tx.QueryRowContext(ctx, `UPDATE journal_state SET hw=hw+1 WHERE id=1 RETURNING hw, epoch`).Scan(&hw, &epoch); err != nil {
		return err
	}
	if c.Witness != nil {
		if err := c.Witness.Store(hw, epoch); err != nil {
			return fmt.Errorf("witness: %w", err)
		}
	}
	return nil
}

// Epoch is the current fencing epoch; execution tokens carry it.
func (c *Controller) Epoch(ctx context.Context) (int64, error) {
	var e int64
	err := c.db.QueryRowContext(ctx, `SELECT epoch FROM journal_state WHERE id=1`).Scan(&e)
	return e, err
}

type RecoveryReport struct {
	Restored                    bool
	Reason                      string
	HighWater, WitnessHW, Epoch int64
	ApprovalsInvalidated        int64
	ExecutionsEnded             int64
	OperationsUncertain         int64
	AssignmentsSuspended        int64
	SuspendedIDs                []string
	TerminateHolders            []string
}

// RecoverIfRestored runs at start, before anything else uses the database.
// An error means the witness couldn't be read: do not start.
func (c *Controller) RecoverIfRestored(ctx context.Context) (RecoveryReport, error) {
	var r RecoveryReport
	if c.Witness == nil {
		return r, errors.New("no restore witness configured")
	}
	whw, wep, have, err := c.Witness.Load()
	if err != nil {
		return r, err
	}
	r.WitnessHW = whw
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	var epoch int64
	if err := tx.QueryRowContext(ctx, `SELECT hw, epoch FROM journal_state WHERE id=1`).Scan(&r.HighWater, &epoch); err != nil {
		return r, err
	}
	r.Epoch = epoch
	switch {
	case have && r.HighWater >= whw && epoch >= wep:
		return r, nil // the database is at least as new as anything witnessed
	case !have && r.HighWater == 0:
		// A new database and no witness yet: start the record.
		if err := c.Witness.Store(r.HighWater, epoch); err != nil {
			return r, err
		}
		return r, tx.Commit()
	case !have:
		r.Reason = "witness missing for a used database"
	default:
		r.Reason = fmt.Sprintf("database high-water %d epoch %d below witness %d epoch %d", r.HighWater, epoch, whw, wep)
	}
	r.Restored = true
	r.Epoch = max(epoch, wep) + 1
	now := c.Now().UnixNano()
	exec := func(q string, args ...any) (int64, error) {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	if r.ApprovalsInvalidated, err = exec(`UPDATE approvals SET status='invalidated' WHERE status IN ('pending','approved')`); err != nil {
		return r, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT holder FROM executions WHERE ended_ns=0`)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return r, err
		}
		r.TerminateHolders = append(r.TerminateHolders, h)
	}
	rows.Close()
	if r.ExecutionsEnded, err = exec(`UPDATE executions SET ended_ns=?, outcome='restore' WHERE ended_ns=0`, now); err != nil {
		return r, err
	}
	if r.OperationsUncertain, err = exec(`UPDATE operations SET status='uncertain' WHERE status IN ('requested','dispatched')`); err != nil {
		return r, err
	}
	// A trusted recovery path, outside the normal transition table: every
	// active assignment stops here until the owner resumes it (Resume
	// revalidates authorization, deadline and budget).
	rows, err = tx.QueryContext(ctx, `SELECT id, state FROM assignments WHERE state IN ('admitted','running','verifying','awaiting_approval')`)
	if err != nil {
		return r, err
	}
	type act struct{ id, state string }
	var acts []act
	for rows.Next() {
		var a act
		if err := rows.Scan(&a.id, &a.state); err != nil {
			rows.Close()
			return r, err
		}
		acts = append(acts, a)
	}
	rows.Close()
	for _, a := range acts {
		if _, err := exec(`UPDATE assignments SET state='suspended', version=version+1, reason='restored from backup', updated_ns=? WHERE id=?`, now, a.id); err != nil {
			return r, err
		}
		if _, err := exec(`INSERT INTO events(assignment_id,from_state,to_state,reason,at_ns) VALUES(?,?,'suspended','restored from backup',?)`, a.id, a.state, now); err != nil {
			return r, err
		}
		r.SuspendedIDs = append(r.SuspendedIDs, a.id)
	}
	r.AssignmentsSuspended = int64(len(acts))
	hw := max(r.HighWater, whw) + 1
	if _, err := exec(`UPDATE journal_state SET hw=?, epoch=? WHERE id=1`, hw, r.Epoch); err != nil {
		return r, err
	}
	if err := c.Witness.Store(hw, r.Epoch); err != nil {
		return r, err
	}
	return r, tx.Commit()
}
