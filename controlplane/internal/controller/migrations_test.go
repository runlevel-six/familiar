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

// Every deployed migration is frozen: forward-only migrations never re-run,
// so an edited one silently diverges from live databases (found in M1.2:
// migration 2 had been edited after deployment). Add a migration instead;
// pin it here once it has run on the site.
var frozenMigrations = map[int]string{
	2:  frozenMigration2,
	3:  "4ecf537571f3c1cb6da11316795342b6aa4bd6eee360430b7ea91bd81e9bad12", // v3-m1.2 (history)
	4:  "2ae8a234de10ff75f934d9115f00cfcf29b8377f34129f87ab4d289a151952ec", // v3-m1.2-907ad8a (failures)
	5:  "94db84fa7f3d92b9d68cece0a7a227c31ec6cad1ec8ac41102c1a324f71751ba", // v3-m1.2-907ad8a (spend)
	6:  "2f3c0fc6d1caacb9b5c539920a41f3b5649435ec66809f35caa6289d54b61578", // v3-m1.2-907ad8a (releases)
	7:  "6aaa0d54e36aa005fdb0eec34a0e6f753eb1eeb207d8ec3e7920a6f0e1635153", // v3-m1.3-e8ed5a6 (knowledge)
	8:  "d5d789a9915491cacf4cf4974021adc82d93be662fde535e4041cbab883c654b", // v3-m2.2-06ca46e (inventory)
	9:  "1e2278267cd1fad52b8c126ae26b391d78c1563e4868638c3a0c04a1fc87d4ef", // v3-m2.4-b3fdc67 (resource history)
	10: "9973e01c0c30527fcf6d31379b5a9417b0ab2878e2e7e89777367422f70dfbda", // v3-m2.3-6d7996e (endorsement)
	11: "88c739b82993e84b5f262b818ec63ce3961d1d45bf8c432750313f54fcacf3b3", // v3-m2.5-41cb7e9 (cluster recollection)
	12: "be521ecd071120f7a91e3ff580e668d17266fc15b9836a3981fd50f6a4e19c54", // v3-m2.5-312a437 (withdraw ended research)
	13: "3389e6ae1df9bdd6422c331d62ea34968f1fb29302a4405bafcec8ade5e61518", // M4.1, 395826c (alerts)
	14: "1439d2b5e50f609b469574027ba252e7625a977edcbe4d763cddd31c52d9ba16", // M3, d7ce357 (builds)
	15: "6d0b3e1bfdaa9f36057f86be7e3291256c6ccb54e33961bd95692feff549557d", // M3, d7ce357 (build runtime, no-PR)
	16: "3e0042a4259139f0608e1ee23ab70ac853f1bb9992fd0fe424501c9f73abaa4f", // M3, d7ce357 (build proposals)
	17: "415e635aa982e4eab65bad1176c9b03e0cdfb891d6825f9b828c2aab61fe6dd5", // M4.3, 82cbb95 (deployments)
	18: "c5a6580b20c2813ac8159eb7a9e6ab63392d092e1281a9aee9a37fbc4765a3f3", // M5.1, 82cbb95 (skills)
	19: "a096f36a5e765611b5ca53e59e42a8ae953440e5a6f4aaa7b8d7ab46d4bbdd86", // ui-b94b6e4 (build PR diffs), first ran 2026-12-14
	20: "dfab2dc4ccce46eb378acd38e95072684bc0967657ff146fce04c69f878d15fe", // rt-50f1f45 (diff descriptions), first ran 2026-12-14
}

func TestDeployedMigrationsFrozen(t *testing.T) {
	for v, want := range frozenMigrations {
		sum := sha256.Sum256([]byte(Migrations[v-2]))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("migration %d changed (sha256 %s): add a new migration instead", v, got)
		}
	}
}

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
