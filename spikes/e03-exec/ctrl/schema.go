// SPDX-License-Identifier: Apache-2.0

// Package ctrl is the E-03 spike: a narrow, persisted assignment controller
// (design §6) on SQLite (ADR-0004). One process, one writer, a clock passed
// in, every state change a transaction. Not production code.
package ctrl

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// State is an assignment state (design §6.1).
type State string

const (
	Queued           State = "queued"
	Deferred         State = "deferred"
	Admitted         State = "admitted"
	Running          State = "running"
	AwaitingApproval State = "awaiting_approval"
	Suspended        State = "suspended"
	Verifying        State = "verifying"
	Blocked          State = "blocked" // pending a human decision: not terminal
	Completed        State = "completed"
	Failed           State = "failed"
	Cancelled        State = "cancelled"
)

func (s State) Terminal() bool { return s == Completed || s == Failed || s == Cancelled }

// transitions is design §6.1's state diagram, plus the edges marked
// "amendment", which the spike needed (proposed in ADR-0005).
var transitions = map[State][]State{
	Queued:           {Admitted, Deferred, Cancelled, Failed /*amendment: deadline*/},
	Deferred:         {Queued, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
	Admitted:         {Running, Queued /*amendment: start failed*/, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
	Running:          {AwaitingApproval, Suspended, Verifying, Blocked, Failed, Cancelled, Queued /*amendment: lease lost, retry*/},
	AwaitingApproval: {Queued, Blocked, Cancelled, Failed /*amendment: deadline*/},
	Suspended:        {Queued, Cancelled, Failed /*amendment: deadline*/},
	Verifying:        {Running, Completed, Failed, Queued /*amendment: correction needs a new execution*/, Cancelled /*amendment*/},
	Blocked:          {Queued /*amendment: owner unblocks*/, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
}

func allowed(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

var schema = `
CREATE TABLE IF NOT EXISTS assignments(
  id TEXT PRIMARY KEY,
  parent_id TEXT REFERENCES assignments(id),
  state TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  origin TEXT NOT NULL,                 -- owner | responsibility:<id> | parent
  dedupe_key TEXT NOT NULL DEFAULT '',
  priority INTEGER NOT NULL DEFAULT 0,
  heavy INTEGER NOT NULL DEFAULT 1,     -- needs a sandbox (admission-limited)
  attempt INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL,
  corrections INTEGER NOT NULL DEFAULT 0,
  max_corrections INTEGER NOT NULL DEFAULT 2,
  deadline_ns INTEGER NOT NULL,         -- fixed at submit: retries never extend it
  wake_ns INTEGER NOT NULL DEFAULT 0,   -- deferred: retry admission then
  not_before_ns INTEGER NOT NULL DEFAULT 0, -- queued: backoff after a lost worker or failed start
  start_failures INTEGER NOT NULL DEFAULT 0,
  budget_usd REAL NOT NULL,
  spent_usd REAL NOT NULL DEFAULT 0,
  children_reserved_usd REAL NOT NULL DEFAULT 0,
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  checkpoint TEXT NOT NULL DEFAULT '',  -- artifact digest, never raw context
  reason TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS a_state ON assignments(state, priority DESC, created_ns);
CREATE INDEX IF NOT EXISTS a_parent ON assignments(parent_id);
CREATE INDEX IF NOT EXISTS a_origin ON assignments(origin, created_ns);
-- An execution is one attempt; its rowid is the fencing token (never reused).
CREATE TABLE IF NOT EXISTS executions(
  fence INTEGER PRIMARY KEY AUTOINCREMENT,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  attempt INTEGER NOT NULL,
  holder TEXT NOT NULL,
  lease_expires_ns INTEGER NOT NULL,
  started_ns INTEGER NOT NULL,
  ended_ns INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS e_open ON executions(assignment_id) WHERE ended_ns=0;
CREATE TABLE IF NOT EXISTS approvals(
  id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  fingerprint TEXT NOT NULL,
  status TEXT NOT NULL,                 -- pending | approved | rejected | expired | consumed | cancelled | revoked | invalidated
  expires_ns INTEGER NOT NULL,
  decided_by TEXT NOT NULL DEFAULT '',
  consumed_by TEXT NOT NULL DEFAULT '');
-- Outbox: an effect is recorded before it is attempted (design §6.2).
CREATE TABLE IF NOT EXISTS operations(
  id TEXT PRIMARY KEY,                  -- also the broker idempotency key
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  fence INTEGER NOT NULL,
  kind TEXT NOT NULL,
  target TEXT NOT NULL,
  artifact TEXT NOT NULL,
  retry_safe INTEGER NOT NULL,
  approval_id TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,                 -- requested | dispatched | done | failed | uncertain | cancelled | abandoned | needs_owner | conflict
  attempts INTEGER NOT NULL DEFAULT 0,
  reconcile_tries INTEGER NOT NULL DEFAULT 0,
  next_try_ns INTEGER NOT NULL DEFAULT 0,
  result TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS op_status ON operations(status, created_ns);
-- Each attempt of a logical operation, with the evidence that settled it.
CREATE TABLE IF NOT EXISTS op_attempts(
  attempt_id INTEGER PRIMARY KEY AUTOINCREMENT,
  op_id TEXT NOT NULL REFERENCES operations(id),
  n INTEGER NOT NULL,
  fence INTEGER NOT NULL,
  started_ns INTEGER NOT NULL,
  ended_ns INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '',     -- applied | not_applied | indeterminate | conflict | unknown
  evidence TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS opa_op ON op_attempts(op_id, n);
CREATE TABLE IF NOT EXISTS triggers(
  fingerprint TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL,
  first_ns INTEGER NOT NULL,
  last_ns INTEGER NOT NULL,
  count INTEGER NOT NULL,
  cooldown_ns INTEGER NOT NULL);       -- quiet period after its assignment ends
CREATE TABLE IF NOT EXISTS events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  assignment_id TEXT NOT NULL,
  from_state TEXT NOT NULL,
  to_state TEXT NOT NULL,
  reason TEXT NOT NULL,
  at_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ev_assignment ON events(assignment_id, seq);
`

// openDB applies ADR-0004's settings (the production persistence layer
// will share one opener; the spike copies it).
func openDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	q := url.Values{}
	for _, p := range []string{"auto_vacuum(incremental)", "journal_mode(wal)", "synchronous(full)",
		"busy_timeout(5000)", "foreign_keys(on)", "temp_store(memory)", "journal_size_limit(4194304)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite3", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	for _, s := range []string{"-wal", "-shm"} {
		_ = os.Chmod(path+s, 0o600)
	}
	return db, nil
}
