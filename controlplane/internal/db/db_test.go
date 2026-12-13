// SPDX-License-Identifier: Apache-2.0

package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var migrations = []string{
	`CREATE TABLE parent(id TEXT PRIMARY KEY);
	 CREATE TABLE child(id TEXT PRIMARY KEY, parent TEXT NOT NULL REFERENCES parent(id));`,
	`ALTER TABLE child ADD COLUMN note TEXT NOT NULL DEFAULT '';`,
}

func TestSettingsModesAndForeignKeys(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "state")
	d, err := Open(filepath.Join(dir, "cp.db"), Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, _ := d.SchemaVersion(); v != 2 {
		t.Fatalf("schema %d", v)
	}
	for q, want := range map[string]string{`PRAGMA journal_mode`: "wal", `PRAGMA synchronous`: "2", `PRAGMA foreign_keys`: "1", `PRAGMA auto_vacuum`: "2", `PRAGMA temp_store`: "2"} {
		var got string
		if err := d.W.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q (%v), want %q", q, got, err, want)
		}
	}
	var qo int
	if err := d.R.QueryRow(`PRAGMA query_only`).Scan(&qo); err != nil || qo != 1 {
		t.Fatalf("readers not query_only: %d %v", qo, err)
	}
	if _, err := d.W.Exec(`INSERT INTO child(id,parent) VALUES('c','missing')`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("orphan accepted: %v", err)
	}
	if _, err := d.R.Exec(`INSERT INTO parent VALUES('x')`); err == nil {
		t.Fatal("reader wrote")
	}
	_, _ = d.W.Exec(`INSERT INTO parent VALUES('p')`)
	_ = d.Backup(context.Background(), filepath.Join(dir, "backup.db"))
	for _, f := range []string{"cp.db", "cp.db-wal", "cp.db-shm", "backup.db"} {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, err, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir %v", fi.Mode().Perm())
	}
	if err := d.IntegrityCheck(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsAreTransactionalAndForwardOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cp.db")
	d, err := Open(path, Options{Migrations: migrations[:1]})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	bad := append(append([]string{}, migrations[0]), `ALTER TABLE child ADD COLUMN x TEXT; SELECT no_such_function();`)
	if _, err := Open(path, Options{Migrations: bad}); err == nil {
		t.Fatal("failing migration accepted")
	}
	d, _ = Open(path, Options{Migrations: migrations[:1]})
	if v, _ := d.SchemaVersion(); v != 1 {
		t.Fatalf("failed migration left schema %d", v)
	}
	// The half-applied ALTER was rolled back too.
	if _, err := d.W.Exec(`SELECT x FROM child`); err == nil {
		t.Fatal("partial migration persisted")
	}
	d.Close()
	d, _ = Open(path, Options{Migrations: migrations})
	_, _ = d.W.Exec(`PRAGMA user_version = 9`)
	d.Close()
	if _, err := Open(path, Options{Migrations: migrations}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer schema: %v", err)
	}
}

// ADR-0004 decision 4: migrating an existing database leaves a copy of it as
// it was first.
func TestCopyBeforeMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	d, err := Open(path, Options{Migrations: []string{`CREATE TABLE a(x INTEGER); INSERT INTO a VALUES(1);`}})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(path + ".pre-migration-v0"); err == nil {
		t.Fatal("a new database got a pre-migration copy")
	}
	d, err = Open(path, Options{Migrations: []string{`CREATE TABLE a(x INTEGER); INSERT INTO a VALUES(1);`, `ALTER TABLE a ADD COLUMN y INTEGER;`}})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	bak := path + ".pre-migration-v1"
	st, err := os.Stat(bak)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("copy: %v %v", st, err)
	}
	old, err := Open(bak, Options{Migrations: []string{`CREATE TABLE a(x INTEGER); INSERT INTO a VALUES(1);`}})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if v, _ := old.SchemaVersion(); v != 1 {
		t.Fatalf("copy is at version %d, want 1", v)
	}
}
