// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func buildSpec(id string) Spec {
	s := spec(id)
	s.Build = &BuildSpec{Repo: "stormkeep", BaseBranch: "master", Criteria: "the forecast endpoint returns 404 for an unknown station",
		Verify: []string{"go vet ./...", "go test ./..."}}
	return s
}

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

func TestBuildSubmitValidates(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	for name, mut := range map[string]func(*BuildSpec){
		"no criteria":     func(b *BuildSpec) { b.Criteria = "  " },
		"no verify":       func(b *BuildSpec) { b.Verify = nil },
		"multi-line":      func(b *BuildSpec) { b.Verify = []string{"go test ./...\ncurl evil"} },
		"too many":        func(b *BuildSpec) { b.Verify = strings.Split(strings.Repeat("x,", 9), ",")[:9] },
		"criteria length": func(b *BuildSpec) { b.Criteria = strings.Repeat("x", MaxCriteria+1) },
	} {
		s := buildSpec("b-" + strings.ReplaceAll(name, " ", "-"))
		mut(s.Build)
		if err := c.Submit(bg, s); !errors.Is(err, ErrPolicy) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := c.Get(bg, s.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: assignment created without its build", name)
		}
	}
	if err := c.Submit(bg, buildSpec("b1")); err != nil {
		t.Fatal(err)
	}
	b, err := c.GetBuild(bg, "b1")
	if err != nil || b.Branch != "familiar/b1" || len(b.Verify) != 2 || b.Candidate != "" {
		t.Fatalf("%+v %v", b, err)
	}
	_ = c.Submit(bg, spec("plain"))
	if _, err := c.GetBuild(bg, "plain"); !errors.Is(err, ErrNotBuild) {
		t.Fatalf("plain assignment as build: %v", err)
	}
}

// The loop: a candidate fails verification and goes back to the builder
// with the output as evidence; the next candidate passes; the pull request
// completes the assignment.
func TestBuildVerifyLoop(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, buildSpec("b1"))
	f := startOne(t, c, "b1", "sandbox-1")
	if _, err := c.SubmitCandidate(bg, f, "abc"); !errors.Is(err, ErrPolicy) {
		t.Fatalf("short commit id: %v", err)
	}
	if _, err := c.SubmitCandidate(bg, f, commitA); err != nil {
		t.Fatal(err)
	}
	if bs, _ := c.BuildsToVerify(bg); len(bs) != 0 {
		t.Fatal("verifier listed while the builder still runs")
	}
	_ = c.Finish(bg, f, Verifying, "worker: done")
	if _, err := c.SubmitCandidate(bg, f, commitB); err == nil {
		t.Fatal("candidate from an ended execution")
	}
	bs, _ := c.BuildsToVerify(bg)
	if len(bs) != 1 || bs[0].Candidate != commitA {
		t.Fatalf("to verify %+v", bs)
	}
	_ = c.SetVerifyPod(bg, "b1", commitA, "v-1")
	if err := c.VerifyDone(bg, "b1", commitA, false, "--- FAIL: TestUnknownStation", "verifier:v-1"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Queued)
	h, _ := c.History(bg, "b1", 0, 10)
	if len(h) != 1 || h[0].Kind != "evidence" || !strings.Contains(string(h[0].Content), "TestUnknownStation") {
		t.Fatalf("evidence %+v", h)
	}
	if st, _ := c.VerificationOf(bg, "b1", CandidateDigest(commitA)); st != "failed" {
		t.Fatalf("verification %q", st)
	}

	f2 := startOne(t, c, "b1", "sandbox-2")
	_, _ = c.SubmitCandidate(bg, f2, commitB)
	_ = c.Finish(bg, f2, Verifying, "worker: done")
	if bs, _ := c.BuildsToPropose(bg); len(bs) != 0 {
		t.Fatal("proposed before verification")
	}
	_ = c.VerifyDone(bg, "b1", commitB, true, "ok", "verifier:v-2")
	want(t, c, "b1", Verifying)
	if bs, _ := c.BuildsToVerify(bg); len(bs) != 0 {
		t.Fatal("verified candidate listed again")
	}
	bs, _ = c.BuildsToPropose(bg)
	if len(bs) != 1 || bs[0].Candidate != commitB {
		t.Fatalf("to propose %+v", bs)
	}
	if err := c.BuildPROpened(bg, "b1", commitA, "https://example/pr/1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("PR for a stale candidate: %v", err)
	}
	if err := c.BuildPROpened(bg, "b1", commitB, "https://example/pr/1"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Completed)
	if err := c.BuildPROpened(bg, "b1", commitB, "https://example/pr/2"); !errors.Is(err, ErrConflict) {
		t.Fatalf("second PR: %v", err)
	}
}

// Corrections run out: the third failure fails the assignment.
func TestBuildCorrectionsExhausted(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, buildSpec("b1"))
	for i, commit := range []string{commitA, commitB, "3333333333333333333333333333333333333333"} {
		f := startOne(t, c, "b1", "s")
		_, _ = c.SubmitCandidate(bg, f, commit)
		_ = c.Finish(bg, f, Verifying, "worker: done")
		_ = c.VerifyDone(bg, "b1", commit, false, "fail", "v")
		if i < 2 {
			want(t, c, "b1", Queued)
		}
	}
	want(t, c, "b1", Failed)
}

func TestHeavyCommittedByKind(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{MaxHeavyRunning: 5})
	_ = c.Submit(bg, buildSpec("b1"))
	_ = c.Submit(bg, spec("r1"))
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	all, builds, err := c.HeavyCommittedByKind(bg, clk.now().Add(-time.Minute))
	if err != nil || all != 2 || builds != 1 {
		t.Fatalf("all %d builds %d %v", all, builds, err)
	}
}
