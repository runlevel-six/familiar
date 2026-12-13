// SPDX-License-Identifier: Apache-2.0

// policy-check validates a policy document and evaluates scenarios against
// it with the control plane's own engine, before the document is activated
// (OD-2: validate before activation).
//
//	policy-check -policy policy.json [-scenarios scenarios.json]
//
// scenarios.json: [{"name", "want": "allow|deny|require_approval|defer",
// "request": <policy request as the control plane builds it>}]. Exit 1 if the
// document is invalid or any scenario's outcome differs from "want".
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

func main() {
	pol := flag.String("policy", "", "policy document")
	sc := flag.String("scenarios", "", "scenarios file (optional)")
	flag.Parse()
	doc, err := os.ReadFile(*pol)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	e := policy.NewEngine(pred.New(), policy.FailClosed)
	if err := e.Load(doc); err != nil {
		fmt.Println("INVALID:", err)
		os.Exit(1)
	}
	fmt.Println("valid:", e.Version(), "projects:", e.Projects())
	if *sc == "" {
		return
	}
	b, err := os.ReadFile(*sc)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var cases []struct {
		Name    string         `json:"name"`
		Want    policy.Outcome `json:"want"`
		Request policy.Request `json:"request"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		fmt.Fprintln(os.Stderr, "scenarios:", err)
		os.Exit(2)
	}
	fail := 0
	for _, c := range cases {
		r := c.Request
		d := e.Evaluate(&r)
		mark := "ok  "
		if d.Outcome != c.Want {
			mark, fail = "FAIL", fail+1
		}
		fmt.Printf("%s %-58s %-16s rule=%s reason=%s\n", mark, c.Name, d.Outcome, d.Rule, d.Reason)
	}
	if fail > 0 {
		fmt.Printf("%d of %d scenarios differ\n", fail, len(cases))
		os.Exit(1)
	}
	fmt.Printf("all %d scenarios as expected\n", len(cases))
}
