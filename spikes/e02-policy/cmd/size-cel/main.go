// SPDX-License-Identifier: Apache-2.0

// size-cel loads a policy from stdin and evaluates one request: used only to
// measure binary size and dependencies for E-02.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/runlevel-six/familiar/spikes/e02-policy/celcond"
	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
)

func backend() policy.Backend {
	b, err := celcond.New(10_000)
	if err != nil {
		panic(err)
	}
	return b
}

func main() {
	src, _ := io.ReadAll(os.Stdin)
	e := policy.NewEngine(backend(), policy.FailClosed)
	if err := e.Load(src); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println(e.Evaluate(&policy.Request{}).Outcome)
}
