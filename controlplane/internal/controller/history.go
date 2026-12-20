// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// History is an assignment's conversation and work record, owned by the
// control plane (ADR-0009 P1): workers keep nothing between steps. Every
// entry carries the class of the context it was written in (never lower than
// the assignment's class at that moment; design §4.2, M1.2 A4) and who wrote
// it. Workers write only their own kinds; the owner's words enter only
// through the owner API.

const HistorySchema = `
CREATE TABLE IF NOT EXISTS history(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  kind TEXT NOT NULL,          -- user | assistant | tool_call | tool_result | summary
  content TEXT NOT NULL,       -- JSON value (engine-neutral; engine payloads are checkpoint artifacts)
  op_id TEXT NOT NULL DEFAULT '',
  class TEXT NOT NULL,
  source TEXT NOT NULL,        -- owner:<user> | execution:<fence>
  created_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS hist_assignment ON history(assignment_id, seq);
`

// WorkerKinds are the entry kinds a worker may append. ("evidence" entries
// are written by the control plane when released research returns.)
var WorkerKinds = map[string]bool{"assistant": true, "tool_call": true, "tool_result": true, "summary": true, "document": true}

type HistoryEntry struct {
	Seq     int64           `json:"seq"`
	Kind    string          `json:"kind"`
	Content json.RawMessage `json:"content"`
	OpID    string          `json:"op_id,omitempty"`
	Class   string          `json:"class"`
	Source  string          `json:"source"`
	Created time.Time       `json:"created"`
}

type HistoryLimits struct {
	MaxEntryBytes int   // one entry's content
	MaxBatch      int   // entries per append
	MaxTotalBytes int64 // all of one assignment's history
}

var DefaultHistoryLimits = HistoryLimits{MaxEntryBytes: 64 << 10, MaxBatch: 64, MaxTotalBytes: 8 << 20}

// AppendWorkerHistory stores entries from the live execution. Each entry's
// class is the higher of the assignment's current class and what the worker
// declares; a higher declaration raises the assignment (a worker can only
// make things more restricted).
func (c *Controller) AppendWorkerHistory(ctx context.Context, fence int64, entries []HistoryEntry, lim HistoryLimits) ([]int64, error) {
	if len(entries) == 0 || len(entries) > lim.MaxBatch {
		return nil, fmt.Errorf("%w: 1..%d entries per append", ErrPolicy, lim.MaxBatch)
	}
	for _, e := range entries {
		if !WorkerKinds[e.Kind] {
			return nil, fmt.Errorf("%w: a worker can't write %q entries", ErrPolicy, e.Kind)
		}
	}
	var seqs []int64
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		seqs, err = c.appendTx(ctx, tx, id, fmt.Sprintf("execution:%d", fence), entries, lim)
		return err
	})
	return seqs, err
}

// OwnerMessage records the owner's message on an assignment and, if the
// assignment is waiting for the owner (blocked), queues it again so a new
// execution takes the turn. The authenticated owner is the API's job.
func (c *Controller) OwnerMessage(ctx context.Context, id, owner string, content json.RawMessage, lim HistoryLimits) (int64, error) {
	var seq int64
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, id).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if State(state).Terminal() {
			return fmt.Errorf("%w: assignment is %s", ErrTransition, state)
		}
		seqs, err := c.appendTx(ctx, tx, id, "owner:"+owner, []HistoryEntry{{Kind: "user", Content: content}}, lim)
		if err != nil {
			return err
		}
		seq = seqs[0]
		if err := c.touch(ctx, tx, id); err != nil {
			return err
		}
		if State(state) == Blocked {
			// A short pause before the turn starts, so a burst of messages
			// lands in one turn (2026-12-20).
			return c.move(ctx, tx, id, Queued, "owner replied", "not_before_ns=?", c.Now().Add(c.cfg.ReplyPause).UnixNano())
		}
		return nil
	})
	return seq, err
}

func (c *Controller) appendTx(ctx context.Context, tx *sql.Tx, id, source string, entries []HistoryEntry, lim HistoryLimits) ([]int64, error) {
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(length(content)),0) FROM history WHERE assignment_id=?`, id).Scan(&used); err != nil {
		return nil, err
	}
	now := c.Now().UnixNano()
	var seqs []int64
	for _, e := range entries {
		if len(e.Content) == 0 || len(e.Content) > lim.MaxEntryBytes || !json.Valid(e.Content) {
			return nil, fmt.Errorf("%w: entry content must be JSON of 1..%d bytes", ErrPolicy, lim.MaxEntryBytes)
		}
		if len(e.OpID) > 128 {
			return nil, fmt.Errorf("%w: op_id too long", ErrPolicy)
		}
		used += int64(len(e.Content))
		if used > lim.MaxTotalBytes {
			return nil, fmt.Errorf("%w: history over %d bytes", ErrQuota, lim.MaxTotalBytes)
		}
		if e.Kind == "document" {
			// A document entry names one of this assignment's own artifacts
			// (M1.4): {title, kind, digest}; the artifact holds the content.
			var d struct {
				Title, Kind, Digest string
			}
			if json.Unmarshal(e.Content, &d) != nil || d.Title == "" || len(d.Title) > 200 || !documentKinds[d.Kind] {
				return nil, fmt.Errorf("%w: document: {title (1..200), kind (design, scope, notes, report), digest}", ErrPolicy)
			}
			var one int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM artifacts WHERE assignment_id=? AND digest=?`, id, d.Digest).Scan(&one); err != nil {
				return nil, fmt.Errorf("%w: document names no artifact of this assignment", ErrPolicy)
			}
		}
		class, err := raiseClassTx(ctx, tx, id, e.Class)
		if err != nil {
			return nil, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO history(assignment_id,kind,content,op_id,class,source,created_ns) VALUES(?,?,?,?,?,?,?)`,
			id, e.Kind, string(e.Content), e.OpID, class, source, now)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(source, "execution:") {
			if err := indexPrivateText(ctx, tx, id, class, textOf(e.Content), now); err != nil {
				return nil, err
			}
		}
		seq, _ := res.LastInsertId()
		seqs = append(seqs, seq)
	}
	return seqs, nil
}

// History returns an assignment's entries after seq, oldest first.
func (c *Controller) History(ctx context.Context, id string, after int64, limit int) ([]HistoryEntry, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT seq, kind, content, op_id, class, source, created_ns FROM history
		WHERE assignment_id=? AND seq>? ORDER BY seq LIMIT ?`, id, after, min(max(limit, 1), 1000))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var e HistoryEntry
		var content string
		var ns int64
		if err := rows.Scan(&e.Seq, &e.Kind, &content, &e.OpID, &e.Class, &e.Source, &ns); err != nil {
			return nil, err
		}
		e.Content, e.Created = json.RawMessage(content), time.Unix(0, ns).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// documentKinds a document entry may declare.
var documentKinds = map[string]bool{"design": true, "scope": true, "notes": true, "report": true}
