// SPDX-License-Identifier: Apache-2.0

// e03bench runs N full assignment lifecycles (submit, admit, start,
// checkpoint, record + dispatch two effects, finish, verify) and reports
// the rate, transactions per lifecycle and RSS.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/spikes/e03-exec/ctrl"
)

type broker struct{}

func (broker) Execute(context.Context, ctrl.Op) (string, error) { return "ok", nil }
func (broker) Inspect(context.Context, ctrl.Op) (ctrl.Verdict, error) {
	return ctrl.Verdict{Outcome: ctrl.Applied}, nil
}

func rssMiB() float64 {
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		p, _ := strconv.ParseFloat(strings.Fields(string(b))[1], 64)
		return p * float64(os.Getpagesize()) / (1 << 20)
	}
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return float64(ru.Maxrss) / (1 << 20)
	}
	return float64(ru.Maxrss) / 1024
}

func main() {
	dir := flag.String("dir", "", "empty directory")
	n := flag.Int("n", 1000, "lifecycles")
	flag.Parse()
	ctx := context.Background()
	c, err := ctrl.Open(filepath.Join(*dir, "ctrl.db"), ctrl.Config{MaxHeavyRunning: 1, Effects: map[string]ctrl.EffectPolicy{"forge.branch.push": {Retry: ctrl.RetryIdempotent, MaxAttempts: 3}, "forge.pull_request.create": {Retry: ctrl.RetryIfProvenNotApplied, MaxAttempts: 3}}})
	if err != nil {
		panic(err)
	}
	admit := func(string, bool) (bool, time.Duration, string) { return true, 0, "" }
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	start := time.Now()
	for i := range *n {
		id := fmt.Sprint("a", i)
		must(c.Submit(ctx, ctrl.Spec{ID: id, Origin: "owner", MaxAttempts: 3, Deadline: time.Hour, BudgetUSD: 1}))
		_, err := c.Tick(ctx, admit)
		must(err)
		f, _, err := c.Start(ctx, id, "w")
		must(err)
		must(c.Checkpoint(ctx, f, fmt.Sprintf("sha256:%064x", i)))
		must(c.RecordEffect(ctx, f, ctrl.Effect{OpID: id + "-1", Kind: "forge.branch.push", Target: "repo:x"}))
		must(c.RecordEffect(ctx, f, ctrl.Effect{OpID: id + "-2", Kind: "forge.pull_request.create", Target: "repo:x"}))
		_, err = c.Dispatch(ctx, broker{})
		must(err)
		must(c.Finish(ctx, f, ctrl.Verifying, "done"))
		must(c.Verified(ctx, id, true, "ok"))
	}
	el := time.Since(start)
	fmt.Printf("lifecycles=%d in %v: %.1f/s, %.2f ms each; rss=%.1fMiB\n", *n, el.Round(time.Millisecond),
		float64(*n)/el.Seconds(), el.Seconds()*1000/float64(*n), rssMiB())
}
