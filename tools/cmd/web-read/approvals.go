// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/runlevel-six/familiar/tools/internal/webtoken"
)

// What can be approved: a site (a host, for research and design-public
// sessions) or one exact URL (for private design sessions, which hold
// private data: Jase sees the whole URL, since a query string could carry
// something out).
const (
	kindSite = "site"
	kindURL  = "url"
)

// How long an approval holds (Jase, 2026-12-11: item + time).
const (
	scopeDay  = "day"  // 24 hours, any session of the same mode
	scopeDays = "days" // N days (1–90), any session of the same mode
	scopeItem = "item" // sessions on the same project item, up to maxItemDays
)

const (
	maxItemDays        = 90
	maxPendingPerSess  = 10
	pendingLifetime    = 24 * time.Hour
	declinedRemembered = 24 * time.Hour // a declined request isn't re-asked for a day
	maxReason          = 300
)

type request struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target"` // host, or normalized URL
	Reason    string    `json:"reason"`
	Session   string    `json:"session"`
	Project   string    `json:"project"`
	Item      string    `json:"item"`
	Profile   string    `json:"profile"`
	At        time.Time `json:"at"`
	State     string    `json:"state"` // pending, approved, declined
	DecidedBy string    `json:"decided_by,omitempty"`
	DecidedAt time.Time `json:"decided_at,omitzero"`
}

type approval struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	Scope     string    `json:"scope"`
	Project   string    `json:"project,omitempty"` // item scope
	Item      string    `json:"item,omitempty"`    // item scope
	Expires   time.Time `json:"expires"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	Request   string    `json:"request,omitempty"`
	Revoked   bool      `json:"revoked,omitempty"`
	RevokedBy string    `json:"revoked_by,omitempty"`
	RevokedAt time.Time `json:"revoked_at,omitzero"`
}

type stateFile struct {
	Requests  []*request  `json:"requests"`
	Approvals []*approval `json:"approvals"`
}

// approvals keeps requests and approvals, in memory and (when file is set)
// in one JSON file, rewritten whole and renamed into place on every change.
type approvals struct {
	mu       sync.Mutex
	file     string
	now      func() time.Time
	standing []string // hosts approved for good (site overlay)
	st       stateFile
}

func loadApprovals(file string, standing []string, now func() time.Time) (*approvals, error) {
	a := &approvals{file: file, standing: standing, now: now}
	if file == "" {
		return a, nil
	}
	b, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return a, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &a.st); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return a, nil
}

func (a *approvals) saveLocked() error {
	if a.file == "" {
		return nil
	}
	b, err := json.MarshalIndent(a.st, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(a.file), ".approvals-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), a.file)
}

// pruneLocked drops lapsed pending requests, old decided ones and expired
// approvals, so the file stays small.
func (a *approvals) pruneLocked() {
	now := a.now()
	a.st.Requests = slices.DeleteFunc(a.st.Requests, func(r *request) bool {
		if r.State == "pending" {
			return now.Sub(r.At) > pendingLifetime
		}
		return now.Sub(r.DecidedAt) > 7*24*time.Hour
	})
	a.st.Approvals = slices.DeleteFunc(a.st.Approvals, func(ap *approval) bool {
		return now.After(ap.Expires.Add(7 * 24 * time.Hour))
	})
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func cleanReason(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if len(s) > maxReason {
		cut := maxReason
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// modeKind is what a profile may ask for and use.
func modeKind(profile string) string {
	if profile == webtoken.ProfileDesign {
		return kindURL
	}
	return kindSite
}

// allowed reports whether a session may read target (a host for kindSite,
// a normalized URL for kindURL).
func (a *approvals) allowed(kind, target string, c webtoken.Claims) bool {
	if kind != modeKind(c.Profile) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if kind == kindSite && slices.Contains(a.standing, target) {
		return true
	}
	now := a.now()
	for _, ap := range a.st.Approvals {
		if ap.Revoked || ap.Kind != kind || ap.Target != target || !now.Before(ap.Expires) {
			continue
		}
		if ap.Scope == scopeItem && (ap.Project != c.Project || ap.Item != c.Item) {
			continue
		}
		return true
	}
	return false
}

// usable lists the sites (or URLs) a session can read now.
func (a *approvals) usable(c webtoken.Claims) []map[string]any {
	kind := modeKind(c.Profile)
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []map[string]any
	if kind == kindSite {
		for _, s := range a.standing {
			out = append(out, map[string]any{"target": s, "until": "permanent"})
		}
	}
	now := a.now()
	for _, ap := range a.st.Approvals {
		if ap.Revoked || ap.Kind != kind || !now.Before(ap.Expires) ||
			(ap.Scope == scopeItem && (ap.Project != c.Project || ap.Item != c.Item)) {
			continue
		}
		out = append(out, map[string]any{"target": ap.Target, "until": ap.Expires.UTC().Format(time.RFC3339), "scope": ap.Scope})
	}
	return out
}

var (
	errTooManyPending = errors.New("too many requests waiting")
	errDeclined       = errors.New("declined")
)

// ask files a request, or returns the one already pending for the same
// thing on the same item. A request Jase declined in the last day is not
// filed again.
func (a *approvals) ask(kind, target, reason string, c webtoken.Claims) (*request, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked()
	now := a.now()
	pending := 0
	for _, r := range a.st.Requests {
		if r.Kind == kind && r.Target == target && r.Project == c.Project && r.Item == c.Item {
			switch {
			case r.State == "pending":
				return r, nil
			case r.State == "declined" && now.Sub(r.DecidedAt) < declinedRemembered:
				return r, errDeclined
			}
		}
		if r.State == "pending" && r.Session == c.Session {
			pending++
		}
	}
	if pending >= maxPendingPerSess {
		return nil, errTooManyPending
	}
	r := &request{ID: newID(), Kind: kind, Target: target, Reason: cleanReason(reason), Session: c.Session,
		Project: c.Project, Item: c.Item, Profile: c.Profile, At: now, State: "pending"}
	a.st.Requests = append(a.st.Requests, r)
	if err := a.saveLocked(); err != nil {
		a.st.Requests = a.st.Requests[:len(a.st.Requests)-1]
		return nil, err
	}
	return r, nil
}

// decide approves (with a scope) or declines a pending request.
func (a *approvals) decide(id string, approve bool, scope string, days int, by string) (*request, *approval, error) {
	if by == "" {
		return nil, nil, errors.New("who decided is required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked()
	var r *request
	for _, x := range a.st.Requests {
		if x.ID == id {
			r = x
		}
	}
	if r == nil {
		return nil, nil, errors.New("no such request (it may have lapsed after 24 hours)")
	}
	if r.State != "pending" {
		return r, nil, fmt.Errorf("already %s", r.State)
	}
	now := a.now()
	var ap *approval
	if approve {
		ap = &approval{ID: newID(), Kind: r.Kind, Target: r.Target, Scope: scope, By: by, At: now, Request: r.ID}
		switch scope {
		case scopeDay:
			ap.Expires = now.Add(24 * time.Hour)
		case scopeDays:
			if days < 1 || days > maxItemDays {
				return nil, nil, fmt.Errorf("days: 1 to %d", maxItemDays)
			}
			ap.Expires = now.Add(time.Duration(days) * 24 * time.Hour)
		case scopeItem:
			ap.Project, ap.Item = r.Project, r.Item
			ap.Expires = now.Add(maxItemDays * 24 * time.Hour)
		default:
			return nil, nil, fmt.Errorf("scope: %s, %s or %s", scopeDay, scopeDays, scopeItem)
		}
	}
	old := *r
	r.State, r.DecidedBy, r.DecidedAt = map[bool]string{true: "approved", false: "declined"}[approve], by, now
	if ap != nil {
		a.st.Approvals = append(a.st.Approvals, ap)
	}
	if err := a.saveLocked(); err != nil {
		*r = old
		if ap != nil {
			a.st.Approvals = a.st.Approvals[:len(a.st.Approvals)-1]
		}
		return nil, nil, err
	}
	return r, ap, nil
}

// revoke ends an approval now.
func (a *approvals) revoke(id, by string) (*approval, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, ap := range a.st.Approvals {
		if ap.ID == id {
			if ap.Revoked {
				return ap, nil
			}
			ap.Revoked, ap.RevokedBy, ap.RevokedAt = true, by, a.now()
			if err := a.saveLocked(); err != nil {
				ap.Revoked, ap.RevokedBy, ap.RevokedAt = false, "", time.Time{}
				return nil, err
			}
			return ap, nil
		}
	}
	return nil, errors.New("no such approval")
}

// list returns pending requests (optionally only one session's) and the
// approvals in force, for the owner's view.
func (a *approvals) list(session string) (pending []request, active []approval, standing []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked()
	now := a.now()
	for _, r := range a.st.Requests {
		if r.State == "pending" && (session == "" || r.Session == session) {
			pending = append(pending, *r)
		}
	}
	for _, ap := range a.st.Approvals {
		if !ap.Revoked && now.Before(ap.Expires) {
			active = append(active, *ap)
		}
	}
	return pending, active, slices.Clone(a.standing)
}

// requestState returns a request as it stands (for the model to check).
func (a *approvals) requestState(id, session string) (*request, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.st.Requests {
		if r.ID == id && r.Session == session {
			c := *r
			return &c, true
		}
	}
	return nil, false
}
