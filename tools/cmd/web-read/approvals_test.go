// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/webtoken"
)

func sess(profile, session, item string) webtoken.Claims {
	return webtoken.Claims{Session: session, Project: "platform-upkeep", Item: item, Profile: profile, Exp: time.Now().Add(time.Hour).Unix()}
}

func TestApprovalScopes(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	a, _ := loadApprovals("", []string{"go.dev"}, func() time.Time { return now })
	r1 := sess(webtoken.ProfileResearch, "s20261211-aaaaaaaa", "2026-12-11-cilium-routing")
	other := sess(webtoken.ProfileResearch, "s20261211-bbbbbbbb", "2026-12-11-something-else")
	sameItem := sess(webtoken.ProfileResearch, "s20261212-cccccccc", "2026-12-11-cilium-routing")

	if !a.allowed(kindSite, "go.dev", r1) {
		t.Error("standing site refused")
	}
	if a.allowed(kindSite, "docs.cilium.io", r1) {
		t.Fatal("unapproved site allowed")
	}

	// For this item: the item's sessions, not another item's.
	req, err := a.ask(kindSite, "docs.cilium.io", "the routing reference", r1)
	if err != nil || req.State != "pending" {
		t.Fatal(req, err)
	}
	if again, _ := a.ask(kindSite, "docs.cilium.io", "again", r1); again.ID != req.ID {
		t.Error("a second ask filed a second request")
	}
	if _, _, err := a.decide(req.ID, true, scopeItem, 0, ""); err == nil {
		t.Error("decided without saying who")
	}
	if _, ap, err := a.decide(req.ID, true, scopeItem, 0, "jason"); err != nil || ap.Project != "platform-upkeep" {
		t.Fatal(ap, err)
	}
	if !a.allowed(kindSite, "docs.cilium.io", r1) || !a.allowed(kindSite, "docs.cilium.io", sameItem) {
		t.Error("item approval not honoured")
	}
	if a.allowed(kindSite, "docs.cilium.io", other) {
		t.Error("item approval leaked to another item")
	}
	if _, _, err := a.decide(req.ID, false, "", 0, "jason"); err == nil {
		t.Error("decided twice")
	}

	// 24 hours: everyone in site mode, then it lapses.
	req2, _ := a.ask(kindSite, "cilium.io", "release notes", other)
	if _, _, err := a.decide(req2.ID, true, scopeDay, 0, "jason"); err != nil {
		t.Fatal(err)
	}
	if !a.allowed(kindSite, "cilium.io", r1) {
		t.Error("day approval not shared")
	}
	now = now.Add(25 * time.Hour)
	if a.allowed(kindSite, "cilium.io", r1) {
		t.Error("day approval outlived its day")
	}
	if !a.allowed(kindSite, "docs.cilium.io", r1) {
		t.Error("item approval lapsed early")
	}

	// N days, bounded.
	req3, _ := a.ask(kindSite, "github.com", "the changelog", r1)
	if _, _, err := a.decide(req3.ID, true, scopeDays, 91, "jason"); err == nil {
		t.Error("91 days accepted")
	}
	if _, ap, err := a.decide(req3.ID, true, scopeDays, 7, "jason"); err != nil || !ap.Expires.Equal(now.Add(7*24*time.Hour)) {
		t.Fatal(ap, err)
	}

	// Revoke ends it at once.
	_, active, _ := a.list("")
	for _, ap := range active {
		if ap.Target == "github.com" {
			if _, err := a.revoke(ap.ID, "jason"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if a.allowed(kindSite, "github.com", r1) {
		t.Error("revoked approval still honoured")
	}
}

// Site approvals and URL approvals never stand in for each other: a private
// design session reads only exact URLs Jase approved.
func TestModesDontMix(t *testing.T) {
	now := time.Now()
	a, _ := loadApprovals("", []string{"go.dev"}, func() time.Time { return now })
	design := sess(webtoken.ProfileDesign, "s20261211-dddddddd", "2026-12-11-cilium-routing")
	research := sess(webtoken.ProfileResearch, "s20261211-eeeeeeee", "2026-12-11-cilium-routing")
	if a.allowed(kindSite, "go.dev", design) || a.allowed(kindURL, "https://go.dev/", design) {
		t.Error("a standing site reached a design session")
	}
	r, _ := a.ask(kindSite, "docs.cilium.io", "x", research)
	_, _, _ = a.decide(r.ID, true, scopeDay, 0, "jason")
	if a.allowed(kindSite, "docs.cilium.io", design) || a.allowed(kindURL, "https://docs.cilium.io/", design) {
		t.Error("a site approval reached a design session")
	}
	u, _ := a.ask(kindURL, "https://docs.cilium.io/en/stable/network/", "routing modes", design)
	_, _, _ = a.decide(u.ID, true, scopeItem, 0, "jason")
	if !a.allowed(kindURL, "https://docs.cilium.io/en/stable/network/", design) {
		t.Error("approved URL refused")
	}
	if a.allowed(kindURL, "https://docs.cilium.io/en/stable/network/?q=1", design) || a.allowed(kindURL, "https://docs.cilium.io/", design) {
		t.Error("an approved URL stood in for another")
	}
	if a.allowed(kindURL, "https://docs.cilium.io/en/stable/network/", research) {
		t.Error("a URL approval reached a research session")
	}
}

func TestAskLimits(t *testing.T) {
	now := time.Now()
	a, _ := loadApprovals("", nil, func() time.Time { return now })
	c := sess(webtoken.ProfileResearch, "s20261211-ffffffff", "2026-12-11-cilium-routing")
	for i := range maxPendingPerSess {
		if _, err := a.ask(kindSite, "site"+string(rune('a'+i))+".example.com", "x", c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.ask(kindSite, "one-more.example.com", "x", c); !errors.Is(err, errTooManyPending) {
		t.Errorf("11th pending: %v", err)
	}
	// Declined: not asked again for a day.
	c2 := sess(webtoken.ProfileResearch, "s20261211-gggggggg", "2026-12-11-cilium-routing")
	r, _ := a.ask(kindSite, "spam.example.com", strings.Repeat("why ", 200), c2)
	if len(r.Reason) > maxReason+3 {
		t.Errorf("reason not capped: %d", len(r.Reason))
	}
	_, _, _ = a.decide(r.ID, false, "", 0, "jason")
	if _, err := a.ask(kindSite, "spam.example.com", "please", c2); !errors.Is(err, errDeclined) {
		t.Errorf("re-ask after decline: %v", err)
	}
	// Pending requests lapse after a day.
	now = now.Add(25 * time.Hour)
	if p, _, _ := a.list(""); len(p) != 0 {
		t.Errorf("%d pending after a day", len(p))
	}
}

func TestApprovalsPersist(t *testing.T) {
	f := t.TempDir() + "/approvals.json"
	now := time.Now()
	a, err := loadApprovals(f, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	c := sess(webtoken.ProfileResearch, "s20261211-hhhhhhhh", "2026-12-11-cilium-routing")
	r, _ := a.ask(kindSite, "docs.cilium.io", "x", c)
	_, _, _ = a.decide(r.ID, true, scopeItem, 0, "jason")
	b, err := loadApprovals(f, nil, func() time.Time { return now })
	if err != nil || !b.allowed(kindSite, "docs.cilium.io", c) {
		t.Fatalf("not persisted: %v", err)
	}
}
