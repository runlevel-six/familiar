// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"crypto/sha256"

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
