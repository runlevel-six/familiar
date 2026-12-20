// SPDX-License-Identifier: Apache-2.0

// restore-check is the restore drill (design S-19, T-22): it opens a restored
// copy of the control plane's database with the control plane's own opener
// (migrations, schema check) and runs its start-up recovery against a copy of
// the restore witness, exactly as familiar-control would at start. It reports
// what recovery did and what the copy holds. Run it only on copies: recovery
// writes to the database and the witness it is given.
//
//	restore-check -db <copy>/control.db -witness <copy of the witness>
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
)

var migrations = append([]string{
	`CREATE TABLE meta(key TEXT PRIMARY KEY, value INTEGER NOT NULL);`,
}, controller.Migrations...)

func main() {
	dbPath := flag.String("db", "", "a restored COPY of control.db")
	witness := flag.String("witness", "", "a COPY of the restore witness (empty: none, as after losing it)")
	flag.Parse()
	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: restore-check -db <copy of control.db> [-witness <copy of the witness>]")
		os.Exit(2)
	}
	for _, live := range []string{"/srv/familiar-v3/", "/var/lib/familiar/", "/srv/familiar-v3-witness/", "/var/lib/familiar-witness/"} {
		for _, p := range []string{*dbPath, *witness} {
			if a, _ := filepath.Abs(p); p != "" && strings.HasPrefix(a, live) {
				fmt.Fprintln(os.Stderr, "refusing a live path:", a)
				os.Exit(2)
			}
		}
	}
	out := map[string]any{}
	fail := func(step string, err error) {
		out["error"] = step + ": " + err.Error()
		_ = json.NewEncoder(os.Stdout).Encode(out)
		os.Exit(1)
	}
	d, err := db.Open(*dbPath, db.Options{Migrations: migrations})
	if err != nil {
		fail("open", err)
	}
	defer d.Close()
	var ic string
	if err := d.R.QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil {
		fail("integrity_check", err)
	}
	out["integrity_check"] = ic
	var schema int
	_ = d.R.QueryRow(`PRAGMA user_version`).Scan(&schema)
	out["user_version"] = schema
	out["migrations_known"] = len(migrations)
	counts := map[string]int64{}
	for _, t := range []string{"assignments", "history", "artifacts", "approvals", "builds", "knowledge", "deployments", "inventory_entities", "access_requests", "thread_proposals"} {
		var n int64
		if err := d.R.QueryRow(`SELECT count(*) FROM ` + t).Scan(&n); err == nil {
			counts[t] = n
		}
	}
	out["rows"] = counts
	ctl := controller.New(d, controller.Config{})
	if *witness != "" {
		ctl.Witness = controller.FileWitness{Path: *witness}
	} else {
		ctl.Witness = controller.FileWitness{Path: filepath.Join(filepath.Dir(*dbPath), "no-witness", "witness")}
	}
	rep, err := ctl.RecoverIfRestored(context.Background())
	if err != nil {
		fail("recover", err)
	}
	out["recovery"] = rep
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
