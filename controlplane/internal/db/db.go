// SPDX-License-Identifier: Apache-2.0

// Package db opens the control plane's SQLite database with ADR-0004's
// settings, tested in spikes/e05-storage: WAL, synchronous=FULL, foreign
// keys on every connection, temp files in memory, incremental auto-vacuum
// (set first), a bounded WAL, one writer with BEGIN IMMEDIATE and a small
// read-only pool, owner-only files, transactional numbered migrations.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	_ "github.com/ncruces/go-sqlite3/driver"
)

type Options struct {
	// Migrations[i] takes user_version i to i+1, in one transaction.
	Migrations []string
	ReadConns  int // default 2
	// MaxPageCount caps the database (tests); 0 = unlimited.
	MaxPageCount int
}

type DB struct {
	Path string
	W    *sql.DB // the only writer: one connection
	R    *sql.DB // query_only readers
}

func dsn(path string, o Options, readOnly bool) string {
	q := url.Values{}
	for _, p := range []string{
		"auto_vacuum(incremental)", // first: only effective before the file is initialised
		"journal_mode(wal)",
		"synchronous(full)",
		"busy_timeout(5000)",
		"foreign_keys(on)",
		"temp_store(memory)",
		"wal_autocheckpoint(1000)",
		"journal_size_limit(4194304)",
	} {
		q.Add("_pragma", p)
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

// Open creates or opens the database and applies pending migrations. A
// database with a newer schema than this binary knows is refused.
func Open(path string, o Options) (*DB, error) {
	if o.ReadConns == 0 {
		o.ReadConns = 2
	}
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
	w, err := sql.Open("sqlite3", dsn(path, o, false))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	d := &DB{Path: path, W: w}
	if err := d.migrate(o.Migrations); err != nil {
		w.Close()
		return nil, err
	}
	// The driver creates -wal/-shm with the process umask; the control
	// plane runs with umask 077 and fixes them here too.
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+s, 0o600); err != nil && !os.IsNotExist(err) {
			w.Close()
			return nil, err
		}
	}
	r, err := sql.Open("sqlite3", dsn(path, o, true))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(o.ReadConns)
	r.SetMaxIdleConns(o.ReadConns)
	d.R = r
	return d, nil
}

func (d *DB) SchemaVersion() (int, error) {
	var v int
	err := d.W.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

func (d *DB) migrate(ms []string) error {
	for {
		v, err := d.SchemaVersion()
		if err != nil {
			return err
		}
		if v > len(ms) {
			return fmt.Errorf("database schema %d is newer than this binary (%d)", v, len(ms))
		}
		if v == len(ms) {
			return nil
		}
		// ADR-0004 decision 4: a copy before migrating an existing database,
		// beside it on the same volume (a local rollback point; the nightly
		// host backup copies the database itself). No copy, no migration.
		if v > 0 {
			bak := fmt.Sprintf("%s.pre-migration-v%d", d.Path, v)
			_ = os.Remove(bak) // VACUUM INTO refuses an existing file; a failed earlier attempt may have left one
			if err := d.Backup(context.Background(), bak); err != nil {
				return fmt.Errorf("copy before migration %d: %w", v+1, err)
			}
		}
		tx, err := d.W.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ms[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
}

// Tx runs f in one write transaction.
func (d *DB) Tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Backup writes a consistent copy with VACUUM INTO, owner-only.
func (d *DB) Backup(ctx context.Context, path string) error {
	old := syscall.Umask(0o077)
	_, err := d.W.ExecContext(ctx, `VACUUM INTO ?`, path)
	syscall.Umask(old)
	if err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// IntegrityCheck runs integrity_check and foreign_key_check.
func (d *DB) IntegrityCheck() error {
	var r string
	if err := d.W.QueryRow(`PRAGMA integrity_check`).Scan(&r); err != nil {
		return err
	}
	if r != "ok" {
		return fmt.Errorf("integrity_check: %s", r)
	}
	rows, err := d.W.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("foreign_key_check: violations present")
	}
	return rows.Err()
}

// Stats is exported as storage metrics.
type Stats struct {
	PageSize, Pages, FreePages, DBBytes, WALBytes int64
}

func (d *DB) Stats() (Stats, error) {
	var st Stats
	for q, dst := range map[string]*int64{`PRAGMA page_size`: &st.PageSize, `PRAGMA page_count`: &st.Pages, `PRAGMA freelist_count`: &st.FreePages} {
		if err := d.W.QueryRow(q).Scan(dst); err != nil {
			return st, err
		}
	}
	if fi, err := os.Stat(d.Path); err == nil {
		st.DBBytes = fi.Size()
	}
	if fi, err := os.Stat(d.Path + "-wal"); err == nil {
		st.WALBytes = fi.Size()
	}
	return st, nil
}

func (d *DB) Close() error {
	var err error
	if d.R != nil {
		err = d.R.Close()
	}
	return errors.Join(err, d.W.Close())
}
