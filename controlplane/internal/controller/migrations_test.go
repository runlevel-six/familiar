// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"crypto/sha256"
	"fmt"
	"time"

	"encoding/hex"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
	"testing"
)

// Migration 2 is what the first deployment created (2026-12-12). Editing it
// would leave deployed databases without the change (migrations only run
// forward): this happened once (the history table, found in the cluster),
// so it is pinned. Add a new migration to controller.Migrations instead.
func TestMigration2Frozen(t *testing.T) {
	sum := sha256.Sum256([]byte(Migrations[0]))
	if got := hex.EncodeToString(sum[:]); got != frozenMigration2 {
		t.Fatalf("migration 2 changed (sha256 %s): add a new migration instead", got)
	}
}

// sha256 of migration 2 as deployed in v3-m1.1-1c24689.
const frozenMigration2 = "2235923f09a01c9baf6011853b217f3493358634f706d2a6ffb929ef2d8a5443"

// A database the first deployment created (migration 2 only) gains the
// history table when the current binary opens it.
func TestUpgradeFromFirstDeployment(t *testing.T) {
	path := t.TempDir() + "/c.db"
	old, err := db.Open(path, db.Options{Migrations: Migrations[:1]})
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	c, err := Open(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.Submit(bg, spec("a1"))
	if _, err := c.OwnerMessage(bg, "a1", "owner", []byte(`{"text":"hi"}`), DefaultHistoryLimits); err != nil {
		t.Fatalf("history after upgrade: %v", err)
	}
}

// Conversation turns are executions that end normally; they don't use up
// max_attempts. Lost executions still do.
func TestTurnsAreNotRetries(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	s := spec("talk")
	s.MaxAttempts = 2
	_ = c.Submit(bg, s)
	for turn := 1; turn <= 4; turn++ {
		f := startOne(t, c, "talk", fmt.Sprintf("w-%d", turn))
		if err := c.Finish(bg, f, Blocked, "worker: needs_owner"); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if _, err := c.OwnerMessage(bg, "talk", "owner", []byte(`{"text":"next"}`), DefaultHistoryLimits); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
	}
	// Two lost executions exhaust it.
	for i := 0; i < 2; i++ {
		startOne(t, c, "talk", fmt.Sprintf("lost-%d", i))
		clk.add(3 * time.Minute)
		if _, err := c.Tick(bg, admitAll); err != nil {
			t.Fatal(err)
		}
		clk.add(time.Hour) // past any backoff
	}
	if st := state(t, c, "talk"); st != Failed {
		t.Fatalf("after two lost executions: %s", st)
	}
}
