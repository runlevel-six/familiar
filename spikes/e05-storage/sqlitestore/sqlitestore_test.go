// SPDX-License-Identifier: Apache-2.0

package sqlitestore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
	"github.com/runlevel-six/familiar/spikes/e05-storage/storetest"
)

var drivers = map[string]string{"ncruces": "sqlite3", "modernc": "sqlite"}

func opener(driver string) storetest.Opener {
	return func(dir string) (store.Store, error) {
		return Open(filepath.Join(dir, "familiar.db"), Options{Driver: driver})
	}
}

func init() {
	storetest.Restore = func(backup, dir string) error {
		b, err := os.ReadFile(backup)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "familiar.db"), b, 0o600)
	}
}

func TestSuite(t *testing.T) {
	for name, d := range drivers {
		t.Run(name, func(t *testing.T) { storetest.Run(t, opener(d)) })
	}
}

func TestCrashHelperNcruces(t *testing.T) { storetest.CrashHelper(opener("sqlite3")) }
func TestCrashHelperModernc(t *testing.T) { storetest.CrashHelper(opener("sqlite")) }

func TestCrash(t *testing.T) {
	t.Run("ncruces", func(t *testing.T) { storetest.Crash(t, opener("sqlite3"), "TestCrashHelperNcruces", 300) })
	t.Run("modernc", func(t *testing.T) { storetest.Crash(t, opener("sqlite"), "TestCrashHelperModernc", 300) })
}

func TestMigration(t *testing.T) {
	for name, d := range drivers {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "familiar.db")
			s, err := Open(path, Options{Driver: d, MigrateTo: 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.CreateAssignment(context.Background(), store.Assignment{ID: "a1", State: "queued", Body: "{}"}); err == nil {
				t.Fatal("schema 1 has no priority column; insert should fail")
			}
			if _, err := s.db.Exec(`INSERT INTO assignments(id,state,version,body) VALUES('a1','queued',1,'{}')`); err != nil {
				t.Fatal(err)
			}
			s.Close()

			// Interrupted migration 2: rolled back, schema stays 1, data intact.
			if _, err := Open(path, Options{Driver: d, FailAfterMigration: 2}); err == nil || !strings.Contains(err.Error(), "injected") {
				t.Fatalf("expected injected failure, got %v", err)
			}
			s, err = Open(path, Options{Driver: d, MigrateTo: 1})
			if err != nil {
				t.Fatal(err)
			}
			if v, _ := s.SchemaVersion(); v != 1 {
				t.Fatalf("schema %d after failed migration", v)
			}
			s.Close()

			// Rerun: completes; old row gets the default.
			s, err = Open(path, Options{Driver: d})
			if err != nil {
				t.Fatal(err)
			}
			if v, _ := s.SchemaVersion(); v != len(Migrations) {
				t.Fatalf("schema %d", v)
			}
			a, err := s.GetAssignment(context.Background(), "a1")
			if err != nil || a.Priority != 0 || a.State != "queued" {
				t.Fatalf("%v %+v", err, a)
			}
			// A newer schema than the binary knows is refused, not "downgraded".
			if _, err := s.db.Exec(`PRAGMA user_version = 99`); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if _, err := Open(path, Options{Driver: d}); err == nil || !strings.Contains(err.Error(), "newer") {
				t.Fatalf("newer schema: %v", err)
			}
		})
	}
}
