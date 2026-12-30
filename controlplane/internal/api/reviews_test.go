// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

// ADR-0027: a candidate comes with its review; the owner sees it in full and
// the pull request, which may be public, only its counts.
func TestACandidatesReview(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", createBuild, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	hdr := map[string]string{"Authorization": "Bearer " + toks.Worker}
	commit := strings.Repeat("a", 40)
	if c, _ := e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `","review":{"status":"done","findings":[{"severity":"dire","kind":"bug","file":"a","title":"t","detail":"d"}]}}`, hdr}); c != 400 {
		t.Fatalf("an unknown severity was taken: %d", c)
	}
	if c, b := e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `","review":{"status":"done","sent_back":1,"findings":[{"severity":"high","kind":"security","file":"a.go","line":3,"title":"SECRET HOLE","detail":"d"}]}}`, hdr}); c != 200 {
		t.Fatalf("candidate: %d %v", c, b)
	}
	c, b := e.do(e.owner, req{"GET", "/api/assignments/b-1/build", "", e.ownerHdr()})
	r, _ := b["review"].(map[string]any)
	if c != 200 || r == nil || r["sent_back"] != 1.0 || len(r["findings"].([]any)) != 1 {
		t.Fatalf("%d %v", c, b["review"])
	}
	ctx := context.Background()
	a, _ := e.svc.Ctl.Get(ctx, "b-1")
	bl, _ := e.svc.Ctl.GetBuild(ctx, "b-1")
	repo, _ := e.svc.Policy.Repo("app-a")
	repo.SignOff = "Owner <o@example.com>"
	rv, _ := e.svc.Ctl.ReviewOf(ctx, "b-1", commit)
	body := e.svc.proposal(a, bl, repo, rv).Body
	if !strings.Contains(body, "reported 1 finding,") || strings.Contains(body, "SECRET HOLE") || !strings.HasSuffix(body, "Signed-off-by: Owner <o@example.com>\n") {
		t.Fatalf("body:\n%s", body)
	}
	for want, r := range map[string]*controller.Review{"No automatic review ran": nil, "didn't finish": {Status: "failed", Reason: "X"},
		"only documentation changed": {Status: "skipped", Reason: "only documentation changed"}, "was needed": {Status: "skipped", Reason: "@everyone"},
		"found nothing": {Status: "done"}} {
		if got := reviewLine(r); !strings.Contains(got, want) || strings.Contains(got, "@") {
			t.Errorf("%q: %q", want, got)
		}
	}
}

func TestMonthStart(t *testing.T) {
	at := func(m time.Month, d int) time.Time { return time.Date(2027, m, d, 12, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		now  time.Time
		day  int
		want string
	}{{at(1, 5), 1, "2027-01-01"}, {at(1, 5), 14, "2026-12-14"}, {at(1, 14), 14, "2027-01-14"}, {at(3, 1), 31, "2027-02-28"}, {at(3, 1), 0, "2027-03-01"}} {
		if got := monthStart(c.now, c.day).Format("2006-01-02"); got != c.want {
			t.Errorf("%v day %d: %s, want %s", c.now, c.day, got, c.want)
		}
	}
}

func TestSpendView(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	e.svc.MonthlyUSD = 100
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", createBuild, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	e.startBoth(t, "b-1", "tmpl-reasoning")
	ctx := context.Background()
	fence := int64(1)
	if err := e.svc.Ctl.ReserveOp(ctx, fence, "op-1", "gate", 0.5); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Ctl.ReserveOp(ctx, fence, "op-2", "gate", 0.25); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Ctl.SettleOp(ctx, "op-1", "gate", 0.1); err != nil {
		t.Fatal(err)
	}
	c, b := e.do(e.owner, req{"GET", "/api/spend", "", e.ownerHdr()})
	if got, _ := b["spent_usd"].(float64); c != 200 || got < 0.349 || got > 0.351 || b["budget_usd"] != 100.0 {
		t.Fatalf("%d %v", c, b)
	}
	if c, _ := e.do(e.owner, req{"GET", "/api/spend", "", nil}); c == 200 {
		t.Fatal("open to anyone")
	}
}

func TestIsRelease(t *testing.T) {
	for s, want := range map[string]bool{"Release v1.8.0: side by side": true, "Deploy App v2.": true, "Prepare release v0.16.0": true, "Prepare the release": true,
		"Add a release page": false, "Deployment docs": false} {
		if controller.IsRelease(s) != want {
			t.Errorf("%q", s)
		}
	}
}
