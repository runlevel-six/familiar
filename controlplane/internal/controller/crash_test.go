// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bufio"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	crashDirEnv = "E03_CRASH_DIR"
	crashN      = 30
)

// TestCrashWorker runs only in the child process. It drives crashN
// assignments to completion through the whole lifecycle, killing itself
// with SIGKILL at the dangerous points (and the parent kills it at random
// times too). Each start begins with Reconcile, as the real controller would.
func TestCrashWorker(t *testing.T) {
	dir := os.Getenv(crashDirEnv)
	if dir == "" {
		t.Skip("child process only")
	}
	c, err := Open(filepath.Join(dir, "ctrl.db"), Config{MaxHeavyRunning: 3, LeaseTTL: 150 * time.Millisecond, OriginLimit: 1000,
		RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond, Effects: testEffects})
	if err != nil {
		fmt.Println("ERR open", err)
		os.Exit(2)
	}
	c.Crash = func(point string) {
		if rand.Float64() < 0.08 {
			fmt.Println("CRASH", point)
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
	}
	b := newBroker(filepath.Join(dir, "external.log"))
	fail := func(what string, err error) {
		fmt.Println("ERR", what, err)
		os.Exit(3)
	}
	if _, err := c.Reconcile(bg, b); err != nil {
		fail("reconcile", err)
	}
	fences := map[string]int64{} // this process's executions
	for round := 0; ; round++ {
		if round > 5000 {
			fail("rounds", errors.New("no progress"))
		}
		allDone := true
		for i := range crashN {
			id := fmt.Sprintf("a%02d", i)
			a, err := c.Get(bg, id)
			if errors.Is(err, ErrNotFound) {
				s := spec(id)
				s.MaxAttempts = 10
				if err := c.Submit(bg, s); err != nil && !errors.Is(err, ErrConflict) {
					fail("submit", err)
				}
				allDone = false
				continue
			}
			if err != nil {
				fail("get", err)
			}
			st := State(a.State)
			if st.Terminal() {
				continue
			}
			allDone = false
			switch st {
			case Admitted:
				f, _, err := c.Start(bg, id, fmt.Sprintf("pid%d", os.Getpid()))
				if err != nil {
					fail("start", err)
				}
				fences[id] = f
			case Running:
				f, mine := fences[id]
				if !mine {
					continue // a previous process's worker: its lease will expire
				}
				if err := c.Heartbeat(bg, f); err != nil {
					delete(fences, id)
					continue
				}
				push, merge := id+"-push", id+"-merge"
				for _, e := range []Effect{
					{OpID: push, Kind: "forge.branch.push", Target: "repo:" + id},
					{OpID: merge, Kind: "forge.pull_request.merge", Target: "repo:" + id},
				} {
					if err := c.RecordEffect(bg, f, e); err != nil && !errors.Is(err, ErrFenced) {
						fail("record", err)
					}
				}
				if _, err := c.Dispatch(bg, b); err != nil {
					fail("dispatch", err)
				}
				ps, _, _, _ := c.OpStatus(bg, push)
				ms, _, _, _ := c.OpStatus(bg, merge)
				switch {
				case ps == "done" && ms == "done":
					if err := c.Finish(bg, f, Verifying, "effects done"); err != nil && !errors.Is(err, ErrFenced) {
						fail("finish", err)
					}
				case ps == "failed" || ms == "failed":
					if err := c.Finish(bg, f, Failed, "effect failed"); err != nil && !errors.Is(err, ErrFenced) {
						fail("finish", err)
					}
				}
			case Verifying:
				if err := c.Verified(bg, id, true, "ok"); err != nil {
					fail("verified", err)
				}
			}
		}
		if allDone {
			fmt.Println("ALLDONE")
			os.Exit(0)
		}
		if _, err := c.Tick(bg, admitAll); err != nil {
			fail("tick", err)
		}
		if _, err := c.Reconcile(bg, b); err != nil {
			fail("reconcile", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	restarts, crashes := 0, map[string]int{}
	for ; restarts < 400; restarts++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrashWorker$", "-test.count=1")
		cmd.Env = append(os.Environ(), crashDirEnv+"="+dir)
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// The parent also kills at random moments.
		killer := time.AfterFunc(time.Duration(50+rand.IntN(400))*time.Millisecond, func() { _ = cmd.Process.Kill() })
		done := false
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "ALLDONE":
				done = true
			case strings.HasPrefix(line, "CRASH "):
				crashes[strings.TrimPrefix(line, "CRASH ")]++
			case strings.HasPrefix(line, "ERR"):
				t.Fatalf("worker: %s", line)
			}
		}
		_ = cmd.Wait()
		killer.Stop()
		if done {
			break
		}
		if restarts > 0 && restarts%5 == 0 {
			crashes["parent-kill-or-other"]++
		}
	}
	t.Logf("restarts %d, self-kills %v", restarts, crashes)
	if restarts >= 400 {
		t.Fatal("never finished")
	}

	// Invariants, from a fresh process view.
	c, err := Open(filepath.Join(dir, "ctrl.db"), Config{Effects: testEffects})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	b := newBroker(filepath.Join(dir, "external.log"))
	performed := b.performed()
	for op, n := range performed {
		if n > 1 {
			t.Errorf("effect %s performed %d times", op, n)
		}
	}
	completed, failed := 0, 0
	for i := range crashN {
		id := fmt.Sprintf("a%02d", i)
		a, err := c.Get(bg, id)
		if err != nil {
			t.Fatal(err)
		}
		switch State(a.State) {
		case Completed:
			completed++
			for _, op := range []string{id + "-push", id + "-merge"} {
				if st, _, _, _ := c.OpStatus(bg, op); st != "done" || performed[op] != 1 {
					t.Errorf("%s completed but %s is %s, performed %d", id, op, st, performed[op])
				}
			}
		case Failed:
			failed++
			if performed[id+"-merge"] > 1 {
				t.Errorf("%s merge repeated", id)
			}
		default:
			t.Errorf("%s ended %s (%s)", id, a.State, a.Reason)
		}
	}
	var open int
	_ = c.db.QueryRow(`SELECT count(*) FROM operations WHERE status IN ('dispatched','uncertain','requested','needs_owner','conflict')`).Scan(&open)
	if open != 0 {
		t.Errorf("%d operations left unsettled", open)
	}
	var retried int
	_ = c.db.QueryRow(`SELECT count(*) FROM operations WHERE attempts>1`).Scan(&retried)
	t.Logf("completed %d, failed %d, effects performed %d, operations needing more than one attempt %d", completed, failed, len(performed), retried)
}
