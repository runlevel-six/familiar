// SPDX-License-Identifier: Apache-2.0

// Package sqlitestore implements store.Store on SQLite through database/sql
// (ADR-0004: ncruces/go-sqlite3 in production; modernc kept as a tested
// fallback). It is the control plane's operational state store, never a
// source of authority: grants and policy live in the owner's policy
// document (ADR-0002), and the security audit lives in the independent
// audit sink. This store's journal only witnesses its own progress.
package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "modernc.org/sqlite"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
)

// Migrations: index i takes the schema from user_version i to i+1. Each runs
// in one transaction with the version bump, so an interrupted migration
// leaves the previous version intact.
var Migrations = []string{
	// 1: operational state.
	`CREATE TABLE assignments(id TEXT PRIMARY KEY, state TEXT NOT NULL, version INTEGER NOT NULL, body TEXT NOT NULL);
	 CREATE INDEX assignments_state ON assignments(state);
	 CREATE TABLE approvals(id TEXT PRIMARY KEY, fingerprint TEXT NOT NULL, expires_ns INTEGER NOT NULL,
	   status TEXT NOT NULL, consumed_by TEXT NOT NULL DEFAULT '');
	 CREATE TABLE leases(assignment_id TEXT PRIMARY KEY, holder TEXT NOT NULL, fence INTEGER NOT NULL, expires_ns INTEGER NOT NULL);
	 CREATE TABLE operations(id TEXT PRIMARY KEY, assignment_id TEXT NOT NULL, payload TEXT NOT NULL,
	   status TEXT NOT NULL, result TEXT NOT NULL DEFAULT '');
	 CREATE TABLE audit(seq INTEGER PRIMARY KEY AUTOINCREMENT, at_ns INTEGER NOT NULL, body TEXT NOT NULL);
	 CREATE INDEX audit_at ON audit(at_ns);
	 CREATE TABLE meta(key TEXT PRIMARY KEY, value INTEGER NOT NULL);
	 INSERT INTO meta(key,value) VALUES('epoch',1);
	 CREATE TABLE journal(seq INTEGER PRIMARY KEY AUTOINCREMENT, at_ns INTEGER NOT NULL, kind TEXT NOT NULL, ref TEXT NOT NULL);`,
	// 2: assignment priority (exercises ALTER on populated data).
	`ALTER TABLE assignments ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;`,
	// 3: inventory with relations (design §8), foreign keys enforced.
	`CREATE TABLE inv_applications(id TEXT PRIMARY KEY, name TEXT NOT NULL, criticality TEXT NOT NULL, class TEXT NOT NULL);
	 CREATE TABLE inv_workloads(id TEXT PRIMARY KEY, application_id TEXT NOT NULL REFERENCES inv_applications(id) ON DELETE RESTRICT,
	   namespace TEXT NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL, mem_request_bytes INTEGER NOT NULL, observed_ns INTEGER NOT NULL);
	 CREATE INDEX inv_workloads_app ON inv_workloads(application_id);
	 CREATE INDEX inv_workloads_ns ON inv_workloads(namespace);
	 CREATE INDEX inv_workloads_observed ON inv_workloads(observed_ns);
	 CREATE TABLE inv_images(digest TEXT PRIMARY KEY, repository TEXT NOT NULL);
	 CREATE TABLE inv_workload_images(workload_id TEXT NOT NULL REFERENCES inv_workloads(id) ON DELETE CASCADE,
	   digest TEXT NOT NULL REFERENCES inv_images(digest) ON DELETE RESTRICT, PRIMARY KEY(workload_id, digest)) WITHOUT ROWID;
	 CREATE INDEX inv_workload_images_digest ON inv_workload_images(digest);`,
}

type Options struct {
	Driver    string // "sqlite3" (ncruces, default) or "sqlite" (modernc)
	ReadConns int    // read-only pool size (default 2); writes use 1 connection
	// MigrateTo stops at this schema version (0 = latest). Tests use it.
	MigrateTo int
	// FailAfterMigration injects a failure inside migration n's transaction.
	FailAfterMigration int
	// FullFsync makes SQLite use F_FULLFSYNC on macOS (Linux fsync already
	// flushes the device), for like-for-like laptop measurements.
	FullFsync bool
	// MaxPageCount caps the database size in pages (0 = unlimited). Tests
	// use it to make the database "full".
	MaxPageCount int
}

type Store struct {
	path string
	db   *sql.DB // writer: exactly one connection
	ro   *sql.DB // readers: query_only, bounded
}

func dsn(path string, o Options, readOnly bool) string {
	q := url.Values{}
	for _, p := range []string{
		// auto_vacuum first: it only takes effect before the database file
		// is initialised, which switching to WAL does (ncruces applies the
		// pragmas in order).
		"auto_vacuum(incremental)",
		"journal_mode(wal)",
		"synchronous(full)",  // every commit reaches the device (ADR-0004)
		"busy_timeout(5000)", // readers vs checkpoints
		"foreign_keys(on)",
		"temp_store(memory)", // no temp files outside the volume
		// WAL: checkpoint every ~4 MiB of pages (SQLite's default, made
		// explicit) and truncate the file back to 4 MiB afterwards, which
		// bounds the free space needed to recover from a full disk.
		"wal_autocheckpoint(1000)",
		"journal_size_limit(4194304)",
	} {
		q.Add("_pragma", p)
	}
	if o.FullFsync {
		q.Add("_pragma", "fullfsync(on)")
		q.Add("_pragma", "checkpoint_fullfsync(on)")
	}
	if o.MaxPageCount > 0 {
		q.Add("_pragma", fmt.Sprintf("max_page_count(%d)", o.MaxPageCount))
	}
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
	}
	return "file:" + path + "?" + q.Encode()
}

func Open(path string, o Options) (*Store, error) {
	if o.Driver == "" {
		o.Driver = "sqlite3"
	}
	if o.ReadConns == 0 {
		o.ReadConns = 2
	}
	// Owner-only from the first byte: SQLite gives -wal and -shm files the
	// database file's mode (data protection, ADR-0004 requirement 9).
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	db, err := sql.Open(o.Driver, dsn(path, o, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{path: path, db: db}
	if err := s.migrate(o); err != nil {
		db.Close()
		return nil, err
	}
	// ncruces creates -wal and -shm with the process umask instead of the
	// database file's mode; the control plane also runs with umask 077.
	for _, f := range []string{path + "-wal", path + "-shm"} {
		if err := os.Chmod(f, 0o600); err != nil && !os.IsNotExist(err) {
			db.Close()
			return nil, err
		}
	}
	ro, err := sql.Open(o.Driver, dsn(path, o, true))
	if err != nil {
		db.Close()
		return nil, err
	}
	ro.SetMaxOpenConns(o.ReadConns)
	ro.SetMaxIdleConns(o.ReadConns)
	s.ro = ro
	return s, nil
}

func (s *Store) SchemaVersion() (int, error) {
	var v int
	err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

func (s *Store) migrate(o Options) error {
	target := len(Migrations)
	if o.MigrateTo > 0 {
		target = o.MigrateTo
	}
	for {
		v, err := s.SchemaVersion()
		if err != nil {
			return err
		}
		if v > len(Migrations) {
			return fmt.Errorf("database schema %d is newer than this binary (%d)", v, len(Migrations))
		}
		if v >= target {
			return nil
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(Migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if o.FailAfterMigration == v+1 {
			tx.Rollback()
			return fmt.Errorf("injected failure in migration %d", v+1)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func affected(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrConflict
	}
	return nil
}

// journal records a consequential change in the same transaction. Its seq is
// what the control plane reports to the independent audit sink, so a restored
// (older) database can be recognised: its high-water is below the sink's.
func journal(ctx context.Context, tx *sql.Tx, kind, ref string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO journal(at_ns,kind,ref) VALUES(?,?,?)`, time.Now().UnixNano(), kind, ref)
	return err
}

func (s *Store) CreateAssignment(ctx context.Context, a store.Assignment) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO assignments(id,state,version,body,priority) VALUES(?,?,1,?,?)`, a.ID, a.State, a.Body, a.Priority)
	if err != nil {
		return fmt.Errorf("%w: %v", store.ErrExists, err)
	}
	return nil
}

func (s *Store) Transition(ctx context.Context, id string, version int64, from, to string) (int64, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE assignments SET state=?, version=version+1 WHERE id=? AND version=? AND state=?`, to, id, version, from)); err != nil {
			return err
		}
		return journal(ctx, tx, "transition", id)
	})
	if err != nil {
		return 0, err
	}
	return version + 1, nil
}

func (s *Store) GetAssignment(ctx context.Context, id string) (store.Assignment, error) {
	var a store.Assignment
	err := s.ro.QueryRowContext(ctx, `SELECT id,state,version,body,priority FROM assignments WHERE id=?`, id).
		Scan(&a.ID, &a.State, &a.Version, &a.Body, &a.Priority)
	if errors.Is(err, sql.ErrNoRows) {
		return a, store.ErrNotFound
	}
	return a, err
}

func (s *Store) ListByState(ctx context.Context, state string) ([]store.Assignment, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT id,state,version,body,priority FROM assignments WHERE state=? ORDER BY id`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Assignment
	for rows.Next() {
		var a store.Assignment
		if err := rows.Scan(&a.ID, &a.State, &a.Version, &a.Body, &a.Priority); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) PutApproval(ctx context.Context, a store.Approval) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO approvals(id,fingerprint,expires_ns,status) VALUES(?,?,?,'pending')`,
		a.ID, a.Fingerprint, a.ExpiresAt.UnixNano())
	if err != nil {
		return fmt.Errorf("%w: %v", store.ErrExists, err)
	}
	return nil
}

func (s *Store) ConsumeApproval(ctx context.Context, id, fp, opID string, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx,
			`UPDATE approvals SET status='consumed', consumed_by=? WHERE id=? AND fingerprint=? AND status='pending' AND expires_ns>?`,
			opID, id, fp, now.UnixNano())); err != nil {
			return err
		}
		return journal(ctx, tx, "approval.consume", id)
	})
}

func (s *Store) RevokeApproval(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE approvals SET status='revoked' WHERE id=? AND status='pending'`, id)); err != nil {
			return err
		}
		return journal(ctx, tx, "approval.revoke", id)
	})
}

// Fences are epoch<<32 | counter: after a restore the epoch rises, so every
// new fence exceeds every fence issued before, including ones issued after
// the backup was taken.
func (s *Store) AcquireLease(ctx context.Context, aid, holder string, ttl time.Duration, now time.Time) (int64, error) {
	var fence int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var epoch int64
		if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='epoch'`).Scan(&epoch); err != nil {
			return err
		}
		var h string
		var f, exp int64
		err := tx.QueryRowContext(ctx, `SELECT holder,fence,expires_ns FROM leases WHERE assignment_id=?`, aid).Scan(&h, &f, &exp)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case h != holder && exp > now.UnixNano():
			return store.ErrConflict
		}
		fence = max(f+1, epoch<<32|1)
		if _, err = tx.ExecContext(ctx, `INSERT INTO leases(assignment_id,holder,fence,expires_ns) VALUES(?,?,?,?)
			ON CONFLICT(assignment_id) DO UPDATE SET holder=excluded.holder, fence=excluded.fence, expires_ns=excluded.expires_ns`,
			aid, holder, fence, now.Add(ttl).UnixNano()); err != nil {
			return err
		}
		return journal(ctx, tx, "lease", aid)
	})
	return fence, err
}

func (s *Store) RecordOperation(ctx context.Context, op store.Operation) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var aid, payload string
		err := tx.QueryRowContext(ctx, `SELECT assignment_id,payload FROM operations WHERE id=?`, op.ID).Scan(&aid, &payload)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err = tx.ExecContext(ctx, `INSERT INTO operations(id,assignment_id,payload,status) VALUES(?,?,?,'requested')`, op.ID, op.AssignmentID, op.Payload); err != nil {
				return err
			}
			return journal(ctx, tx, "operation.record", op.ID)
		case err != nil:
			return err
		case aid != op.AssignmentID || payload != op.Payload:
			return store.ErrExists
		}
		return nil // same operation recorded again: idempotent
	})
}

func (s *Store) CompleteOperation(ctx context.Context, id, result string, fence int64, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE operations SET status='done', result=?
			WHERE id=? AND status='requested' AND EXISTS (SELECT 1 FROM leases l
			  WHERE l.assignment_id=operations.assignment_id AND l.fence=? AND l.expires_ns>?)`,
			result, id, fence, now.UnixNano())); err != nil {
			return err
		}
		return journal(ctx, tx, "operation.complete", id)
	})
}

// ResolveUncertain settles an operation marked uncertain by restore
// recovery, after the broker has inspected the external state (S-12): it
// becomes done (the effect happened) or requested (it did not, and may be
// attempted again under policy). Requires the current live fence.
func (s *Store) ResolveUncertain(ctx context.Context, id string, happened bool, result string, fence int64, now time.Time) error {
	status := "requested"
	if happened {
		status = "done"
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE operations SET status=?, result=?
			WHERE id=? AND status='uncertain' AND EXISTS (SELECT 1 FROM leases l
			  WHERE l.assignment_id=operations.assignment_id AND l.fence=? AND l.expires_ns>?)`,
			status, result, id, fence, now.UnixNano())); err != nil {
			return err
		}
		return journal(ctx, tx, "operation.resolve", id)
	})
}

func (s *Store) GetOperation(ctx context.Context, id string) (store.Operation, error) {
	var op store.Operation
	err := s.ro.QueryRowContext(ctx, `SELECT id,assignment_id,payload,status,result FROM operations WHERE id=?`, id).
		Scan(&op.ID, &op.AssignmentID, &op.Payload, &op.Status, &op.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return op, store.ErrNotFound
	}
	return op, err
}

func (s *Store) AppendAudit(ctx context.Context, at time.Time, body string) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO audit(at_ns,body) VALUES(?,?)`, at.UnixNano(), body)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) AuditSince(ctx context.Context, seq int64, limit int) ([]store.AuditEvent, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT seq,at_ns,body FROM audit WHERE seq>? ORDER BY seq LIMIT ?`, seq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.AuditEvent
	for rows.Next() {
		var e store.AuditEvent
		var ns int64
		if err := rows.Scan(&e.Seq, &ns, &e.Body); err != nil {
			return nil, err
		}
		e.At = time.Unix(0, ns).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// Backup uses VACUUM INTO: a consistent, compacted copy taken inside a read
// transaction, safe while the database is in use (never a raw file copy).
// The copy is created owner-only.
func (s *Store) Backup(ctx context.Context, path string) error {
	old := umask(0o077)
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	umask(old)
	if err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// IntegrityCheck runs PRAGMA integrity_check and foreign_key_check.
func (s *Store) IntegrityCheck() error {
	var r string
	if err := s.db.QueryRow(`PRAGMA integrity_check`).Scan(&r); err != nil {
		return err
	}
	if r != "ok" {
		return fmt.Errorf("integrity_check: %s", r)
	}
	rows, err := s.db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("foreign_key_check: violations present")
	}
	return rows.Err()
}

func (s *Store) Close() error {
	var err error
	if s.ro != nil {
		err = s.ro.Close()
	}
	return errors.Join(err, s.db.Close())
}
