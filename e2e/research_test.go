// SPDX-License-Identifier: Apache-2.0

package e2e

// M1.2-S7 cross-binary checks: the real control plane, model gateway and
// web-search broker (v3-only) together. T-05 (no public query from a private
// context; shareable allowed), T-03 (forged identities), T-11 (cancel fences
// research) and T-22 (a restore revokes every earlier execution).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResearchAndRestore(t *testing.T) {
	s := newStack(t)

	t.Run("T-05: shareable work searches; private work never reaches the search engine", func(t *testing.T) {
		_, share := s.assignmentClass("r-share", "internal-shareable", 1)
		if c := s.searchAs(share, "lru cache eviction"); c != 200 {
			t.Fatalf("shareable search: %d", c)
		}
		if s.searxHits.Load() != 1 {
			t.Fatalf("search engine hits %d, want 1", s.searxHits.Load())
		}
		end(t, s, "r-share") // one heavy execution at a time (OD-10)
		_, priv := s.assignmentClass("r-priv", "internal-private", 1)
		if c := s.searchAs(priv, "lru cache eviction"); c != 403 {
			t.Fatalf("private search: %d", c)
		}
		if s.searxHits.Load() != 1 {
			t.Fatal("a private query reached the search engine")
		}
		end(t, s, "r-priv")
	})

	t.Run("T-03: missing, forged and worker-audience tokens never search", func(t *testing.T) {
		before := s.searxHits.Load()
		worker, broker := s.assignmentClass("r-forge", "internal-shareable", 1)
		for name, tok := range map[string]string{
			"none":            "",
			"forged":          "v3." + strings.Repeat("A", 40) + "." + strings.Repeat("B", 43),
			"tampered":        broker[:len(broker)-2] + "xx",
			"worker audience": worker,
		} {
			if c := s.searchAs(tok, "anything"); c == 200 {
				t.Errorf("%s token searched", name)
			}
		}
		if s.searxHits.Load() != before {
			t.Fatal("a refused request reached the search engine")
		}
		end(t, s, "r-forge")
	})

	t.Run("T-11: a cancelled assignment's broker token stops working at once", func(t *testing.T) {
		_, share := s.assignmentClass("r-cancel", "internal-shareable", 1)
		if c := s.searchAs(share, "before cancel"); c != 200 {
			t.Fatalf("before cancel: %d", c)
		}
		end(t, s, "r-cancel")
		if c := s.searchAs(share, "after cancel"); c != 403 {
			t.Fatalf("after cancel: %d", c)
		}
		if c, _ := s.model(share, "after cancel"); c == 200 {
			t.Fatal("model call after cancel")
		}
	})

	t.Run("T-09: knowledge survives a control plane restart", func(t *testing.T) {
		if c, b := s.ownerDo("POST", "/api/knowledge", `{"project":"e2e","class":"internal-private","kind":"decision","title":"Keep state in SQLite","body":"One writer."}`); c != 201 {
			t.Fatalf("record: %d %v", c, b)
		}
		s.cp.stop()
		s.restartCP(t)
		_, b := s.ownerDo("GET", "/api/knowledge?project=e2e", "")
		ks := b["knowledge"].([]any)
		if len(ks) != 1 || ks[0].(map[string]any)["Title"] != "Keep state in SQLite" || ks[0].(map[string]any)["Status"] != "accepted" {
			t.Fatalf("after restart: %v", b)
		}
	})

	// Three independent layers refuse a token from before a restore: recovery
	// ends every open execution, suspends active assignments until the owner
	// resumes them, and bumps the epoch tokens carry. Disabling any one (or
	// the first two) still passes here; the API tests cover the epoch alone
	// (TestTokensFromBeforeARestore).
	t.Run("T-22: restoring an older database revokes every earlier execution", func(t *testing.T) {
		_, live := s.assignmentClass("r-live", "internal-shareable", 1)
		if c := s.searchAs(live, "before backup"); c != 200 {
			t.Fatalf("before backup: %d", c)
		}
		db := s.cpArgs[1]
		backup := t.TempDir()
		s.cp.stop()
		copyDB(t, db, backup)
		s.restartCP(t)
		if c, b := s.ownerDo("POST", "/api/assignments", `{"id":"r-after","project":"e2e","context_class":"internal-shareable","objective":"e2e","deadline_hours":1,"budget_usd":1}`); c != 201 {
			t.Fatalf("create after backup: %d %v", c, b)
		}
		if c := s.searchAs(live, "after restart"); c != 200 {
			t.Fatalf("a plain restart revoked a live execution: %d", c)
		}
		// Restore the backup (the witness, outside the database's directory,
		// has seen the newer state).
		s.cp.stop()
		for _, suf := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(db + suf)
		}
		copyDB(t, filepath.Join(backup, filepath.Base(db)), filepath.Dir(db))
		s.restartCP(t)
		if !strings.Contains(s.cp.out.String(), "restore") {
			t.Fatalf("restore not detected:\n%s", s.cp.out.String())
		}
		if c, _ := s.ownerDo("GET", "/api/assignments/r-after", ""); c != 404 {
			t.Fatalf("assignment from after the backup: %d", c)
		}
		if c, _ := s.ownerDo("GET", "/api/assignments/r-live", ""); c != 200 {
			t.Fatalf("assignment from the backup: %d", c)
		}
		if c := s.searchAs(live, "after restore"); c != 403 {
			t.Fatalf("a token from before the restore searched: %d", c)
		}
		if c, _ := s.model(live, "after restore"); c == 200 {
			t.Fatal("a token from before the restore called the model")
		}
		end(t, s, "r-live")
	})
}

func end(t *testing.T, s *stack, id string) {
	t.Helper()
	if c, b := s.ownerDo("POST", "/api/assignments/"+id+"/cancel", `{}`); c != 200 {
		t.Fatalf("cancel %s: %d %v", id, c, b)
	}
	time.Sleep(50 * time.Millisecond)
}

// copyDB copies a stopped database (with its WAL, if any) into dir.
func copyDB(t *testing.T, db, dir string) {
	t.Helper()
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(db + suf)
		if os.IsNotExist(err) && suf != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(db)+suf), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// restartCP starts the control plane again and waits for its owner API too.
func (s *stack) restartCP(t *testing.T) {
	t.Helper()
	// Owned by the whole test, not the subtest that restarts it (a
	// subtest's cleanup would stop it when the subtest ends).
	s.cp = start(s.t, "familiar-control", s.cpArgs...)
	waitHTTP(t, s.cpHealth+"/livez")
	waitHTTP(t, s.owner+"/api/csrf")
}
