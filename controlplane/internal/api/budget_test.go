// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// A call that doesn't fit the budget parks the conversation for the owner
// (its worker fenced) instead of failing it; raising the budget resumes it.
func TestBudgetExhaustionParksAndRaiseResumes(t *testing.T) {
	e, tok := spendEnv(t, "0.1")
	var killed []string
	e.svc.Terminate = func(k []string) { killed = append(killed, k...) }
	ctx := context.Background()
	if _, d := e.decide(t, gateKey, modelCall(tok, "op-big", 0.16)); d.Outcome != policy.Deny {
		t.Fatalf("over-budget call: %+v", d)
	}
	a, _ := e.svc.Ctl.Get(ctx, "talk-1")
	if a.State != "suspended" || !strings.HasPrefix(a.Reason, "budget: the next call needs up to $0.16; $0.10 of $0.10 left") {
		t.Fatalf("after the refusal: %s %q", a.State, a.Reason)
	}
	if len(killed) != 1 {
		t.Fatalf("worker not stopped: %v", killed)
	}
	if _, d := e.decide(t, gateKey, modelCall(tok, "op-small", 0.01)); d.Outcome != policy.Deny {
		t.Fatalf("the parked execution still acts: %+v", d)
	}
	// The owner's message waits; it doesn't restart a suspended conversation.
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/talk-1/messages", `{"text":"still there?"}`, e.ownerHdr()}); c != 201 {
		t.Fatal("message", c)
	}
	if a, _ = e.svc.Ctl.Get(ctx, "talk-1"); a.State != "suspended" {
		t.Fatalf("message restarted it: %s", a.State)
	}
	raise := func(body string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/assignments/talk-1/budget", body, e.ownerHdr()})
	}
	for _, bad := range []string{`{"budget_usd":0.1}`, `{"budget_usd":0.05}`, `{"budget_usd":101}`, `{"budget_usd":-1}`} {
		if c, _ := raise(bad); c != 409 {
			t.Errorf("%s: %d", bad, c)
		}
	}
	// Workers and brokers can't raise budgets.
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/talk-1/budget", `{"budget_usd":5}`, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}}); c == 200 {
		t.Fatal("execution token raised a budget")
	}
	c, out := raise(`{"budget_usd":1}`)
	if c != 200 || out["resumed"] != true {
		t.Fatalf("raise: %d %v", c, out)
	}
	if a, _ = e.svc.Ctl.Get(ctx, "talk-1"); a.State != "queued" || a.BudgetUSD != 1 {
		t.Fatalf("after raising: %s $%v", a.State, a.BudgetUSD)
	}
	// Raising a running or waiting conversation just raises it.
	if c, out = raise(`{"budget_usd":2}`); c != 200 || out["resumed"] != false {
		t.Fatalf("second raise: %d %v", c, out)
	}
	e.do(e.owner, req{"POST", "/api/assignments/talk-1/cancel", `{}`, e.ownerHdr()})
	if c, _ = raise(`{"budget_usd":3}`); c != 409 {
		t.Fatalf("raised an ended conversation: %d", c)
	}
}

// Only a budget suspension resumes on a raise; other suspensions stay.
func TestRaiseDoesNotResumeOtherSuspensions(t *testing.T) {
	e, _ := spendEnv(t, "1")
	ctx := context.Background()
	if _, err := e.svc.Ctl.Suspend(ctx, "talk-1", "safety: paused by the owner"); err != nil {
		t.Fatal(err)
	}
	c, out := e.do(e.owner, req{"POST", "/api/assignments/talk-1/budget", `{"budget_usd":5}`, e.ownerHdr()})
	if c != 200 || out["resumed"] != false {
		t.Fatalf("%d %v", c, out)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "talk-1"); a.State != "suspended" {
		t.Fatalf("resumed a safety suspension: %s", a.State)
	}
}

// Give it more time (ADR-0022 §2): the owner only, within (0, 72] hours, and
// only for work that has a work-time limit (a conversation has none).
func TestWorkTimeEndpoint(t *testing.T) {
	e, tok := spendEnv(t, "1")
	more := func(body string, hdr map[string]string) int {
		c, _ := e.do(e.owner, req{"POST", "/api/assignments/talk-1/worktime", body, hdr})
		return c
	}
	for _, bad := range []string{`{"hours":0}`, `{"hours":-1}`, `{"hours":73}`} {
		if c := more(bad, e.ownerHdr()); c != 400 {
			t.Errorf("%s: %d", bad, c)
		}
	}
	if c := more(`{"hours":12}`, e.ownerHdr()); c != 409 {
		t.Fatalf("a conversation got a work time: %d", c)
	}
	if c := more(`{"hours":12}`, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}); c == 200 || c == 409 {
		t.Fatalf("an execution token reached the work-time endpoint: %d", c)
	}
}

// ADR-0023 §2: the owner having a conversation open is recorded on the
// server, so "since you were last here" is the same on every device.
func TestSeen(t *testing.T) {
	e, _ := spendEnv(t, "1")
	if a, _ := e.svc.Ctl.Get(context.Background(), "talk-1"); a.SeenNS != 0 {
		t.Fatalf("seen before any visit: %d", a.SeenNS)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/talk-1/seen", `{}`, e.ownerHdr()}); c != 204 {
		t.Fatalf("seen: %d", c)
	}
	if a, _ := e.svc.Ctl.Get(context.Background(), "talk-1"); a.SeenNS == 0 {
		t.Fatal("not recorded")
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/nope/seen", `{}`, e.ownerHdr()}); c != 404 {
		t.Fatalf("unknown: %d", c)
	}
}

// Ending a conversation reads as ended, not cancelled (owner, 2026-12-19).
func TestEndingAConversation(t *testing.T) {
	e, _ := spendEnv(t, "1")
	if err := e.svc.Ctl.Submit(context.Background(), controller.Spec{ID: "chat-1", Origin: "owner:jase", Responsibility: ConversationResponsibility,
		MaxAttempts: 3, Deadline: time.Hour, BudgetUSD: 1}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"chat-1": "ended by the owner", "talk-1": "cancelled by owner"} {
		if c, _ := e.do(e.owner, req{"POST", "/api/assignments/" + id + "/cancel", `{}`, e.ownerHdr()}); c != 200 {
			t.Fatalf("end %s: %d", id, c)
		}
		if a, _ := e.svc.Ctl.Get(context.Background(), id); a.State != "cancelled" || a.Reason != want {
			t.Fatalf("%s: %s %q, want %q", id, a.State, a.Reason, want)
		}
	}
}
