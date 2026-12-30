// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Responsibilities (M2.1): owner-defined recurring work from the policy
// document. Each period gets at most one assignment (the trigger's
// fingerprint names the period, so a restart can't double it), a period is
// skipped while the previous run is live, and a period missed by more than
// its catch-up window (downtime) is skipped, not replayed. A responsibility
// grants nothing: the assignment's actions are decided like any other's.

// catchUp is how late a period's run may still start.
func catchUp(every time.Duration) time.Duration { return min(every/2, 6*time.Hour) }

// period returns the start of the period that contains now.
func period(now time.Time, every, offset time.Duration) time.Time {
	n := now.UnixNano() - offset.Nanoseconds()
	k := n / every.Nanoseconds()
	if n < 0 && n%every.Nanoseconds() != 0 {
		k--
	}
	return time.Unix(0, k*every.Nanoseconds()+offset.Nanoseconds()).UTC()
}

// maxPark: how long scheduled work that stopped for the owner waits for them.
const maxPark = 72 * time.Hour

// ParkTime (controller.Config.ParkTime): a scheduled run waits for the owner
// at most three days or half its period, so it is out of the way before the
// next one is due. An alert check doesn't wait past its own deadline: it would
// hold back checks of new alerts.
func (s *Service) ParkTime(origin string) time.Duration {
	id, ok := strings.CutPrefix(origin, "responsibility:")
	if !ok || s.Policy == nil {
		return 0
	}
	r, ok := s.responsibility(id)
	if !ok || r.OnAlert != nil {
		return 0
	}
	every, _ := r.Period()
	return min(every/2, maxPark)
}

func respOrigin(r policy.Responsibility) string { return "responsibility:" + r.ID }

// schedule remembers the period each responsibility was last handled for,
// to keep the scheduler quiet between periods. The database is the
// authority: a restart forgets this, and the trigger deduplicates.
type schedule struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// first reports whether this is the first look at id's period start.
func (c *schedule) first(id string, start time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	if c.last[id].Equal(start) {
		return false
	}
	c.last[id] = start
	return true
}

func (c *schedule) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.last, id)
}

// RunResponsibilities creates the assignments that are due. The control
// plane's scheduler loop calls it on every pass.
func (s *Service) RunResponsibilities(ctx context.Context) {
	now := s.now()
	for _, r := range s.Policy.Responsibilities() {
		if r.Suspended || r.OnAlert != nil {
			continue // alert-triggered ones run from RunAlertResponsibilities
		}
		every, offset := r.Period()
		start := period(now, every, offset)
		if !s.sched.first(r.ID, start) {
			continue
		}
		id := r.ID + "-" + start.Format("20060102-1504")
		if now.Sub(start) > catchUp(every) {
			if _, err := s.Ctl.Get(ctx, id); err == nil {
				continue // it ran; the control plane only restarted since
			}
			// Usually the control plane was down when the period began.
			s.Audit.Emit(audit.Event{Kind: "responsibility.missed", Actor: "control-plane", Resource: respOrigin(r),
				PolicyVersion: s.Policy.Version(), Reason: "period began " + start.Format(time.RFC3339) + ", past its catch-up window; next period runs"})
			continue
		}
		_, _, err := s.triggerResponsibility(ctx, r, id, "resp:"+r.ID+":"+start.Format(time.RFC3339), every, "control-plane")
		// A passing failure (the database, a cancelled context) mustn't
		// lose the period: try again on the next pass. Refusals that would
		// repeat (policy, rate limit) and a live run keep it handled.
		if err != nil && !errors.Is(err, controller.ErrBusy) && !errors.Is(err, controller.ErrPolicy) && !errors.Is(err, controller.ErrRateLimited) {
			s.sched.forget(r.ID)
		}
	}
}

// triggerResponsibility creates one run; err is for the owner's request
// (the scheduler only audits).
func (s *Service) triggerResponsibility(ctx context.Context, r policy.Responsibility, id, fingerprint string, cooldown time.Duration, actor string, evidence ...controller.HistoryEntry) (string, bool, error) {
	model := r.Model
	if !s.modelOK(model) {
		s.Audit.Emit(audit.Event{Kind: "responsibility.refused", Actor: actor, Resource: respOrigin(r), PolicyVersion: s.Policy.Version(),
			Reason: "model " + model + " isn't offered here"})
		return "", false, fmt.Errorf("%w: model %s isn't offered here", controller.ErrPolicy, model)
	}
	attempts := r.MaxAttempts
	if attempts == 0 {
		attempts = 3
	}
	spec := controller.Spec{ID: id, Origin: respOrigin(r), Objective: r.Objective, Project: r.Project, Responsibility: r.ID,
		ContextClass: r.ContextClass, Scope: controller.Scope{Actions: r.Actions, Resources: r.Resources}, MaxAttempts: attempts,
		Deadline: time.Duration(r.DeadlineHours * float64(time.Hour)), BudgetUSD: r.BudgetUSD, Model: model, Exclusive: true, Evidence: evidence}
	got, created, err := s.Ctl.Trigger(ctx, fingerprint, cooldown, spec)
	switch {
	case errors.Is(err, controller.ErrBusy):
		s.Audit.Emit(audit.Event{Kind: "responsibility.skipped", Actor: actor, Resource: respOrigin(r), Assignment: got,
			PolicyVersion: s.Policy.Version(), Reason: "the previous run is still live"})
	case err != nil:
		s.Audit.Emit(audit.Event{Kind: "responsibility.refused", Actor: actor, Resource: respOrigin(r), PolicyVersion: s.Policy.Version(), Reason: err.Error()})
	case created:
		s.Audit.Emit(audit.Event{Kind: "assignment.created", Actor: actor, Assignment: got, Resource: "project:" + r.Project,
			PolicyVersion: s.Policy.Version(), Outcome: respOrigin(r)})
	}
	return got, created, err
}

func (s *Service) responsibility(id string) (policy.Responsibility, bool) {
	for _, r := range s.Policy.Responsibilities() {
		if r.ID == id {
			return r, true
		}
	}
	return policy.Responsibility{}, false
}

type runView struct {
	ID       string  `json:"id"`
	State    string  `json:"state"`
	Reason   string  `json:"reason"`
	Created  string  `json:"created"`
	SpentUSD float64 `json:"spent_usd"`
	HeldUSD  float64 `json:"held_usd"`
}

type responsibilityView struct {
	ID            string               `json:"id"`
	Project       string               `json:"project"`
	Objective     string               `json:"objective"`
	ContextClass  string               `json:"context_class"`
	Every         string               `json:"every"`
	Offset        string               `json:"offset"`
	BudgetUSD     float64              `json:"budget_usd"`
	DeadlineHours float64              `json:"deadline_hours"`
	Suspended     bool                 `json:"suspended"`
	OnAlert       *policy.AlertTrigger `json:"on_alert,omitempty"`
	NextRun       string               `json:"next_run,omitempty"`
	Runs          []runView            `json:"runs"`
}

func (s *Service) ownerResponsibilities(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/responsibilities", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		now := s.now()
		out := []responsibilityView{}
		for _, x := range s.Policy.Responsibilities() {
			v := responsibilityView{ID: x.ID, Project: x.Project, Objective: x.Objective, ContextClass: x.ContextClass, Every: x.Every,
				Offset: x.Offset, BudgetUSD: x.BudgetUSD, DeadlineHours: x.DeadlineHours, Suspended: x.Suspended, OnAlert: x.OnAlert, Runs: []runView{}}
			if !x.Suspended && x.OnAlert == nil {
				every, offset := x.Period()
				v.NextRun = period(now, every, offset).Add(every).Format(time.RFC3339)
			}
			runs, err := s.Ctl.RunsByOrigin(r.Context(), respOrigin(x), 5)
			if err != nil {
				fail(w, 500, "internal error")
				return
			}
			for _, run := range runs {
				v.Runs = append(v.Runs, runView{ID: run.ID, State: run.State, Reason: run.Reason, SpentUSD: run.SpentUSD, HeldUSD: run.HeldUSD,
					Created: time.Unix(0, run.CreatedNS).UTC().Format(time.RFC3339)})
			}
			out = append(out, v)
		}
		writeJSON(w, 200, map[string]any{"responsibilities": out, "policy_version": s.Policy.Version()})
	}))
	// The owner asks for a run now (a trigger of its own: once a minute at
	// most, never beside a live run).
	mux.HandleFunc("POST /api/responsibilities/{id}/run", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		x, ok := s.responsibility(r.PathValue("id"))
		switch {
		case !ok:
			fail(w, 404, "no such responsibility in the active policy")
			return
		case x.Suspended:
			fail(w, 409, "suspended in the policy")
			return
		case x.OnAlert != nil:
			fail(w, 409, "alert-triggered: it runs when a matching alert arrives")
			return
		}
		now := s.now().UTC()
		id, created, err := s.triggerResponsibility(r.Context(), x, x.ID+"-now-"+now.Format("20060102-150405"),
			"resp:"+x.ID+":owner:"+now.Truncate(time.Minute).Format(time.RFC3339), time.Minute, "owner:"+user)
		switch {
		case errors.Is(err, controller.ErrBusy), err == nil && !created:
			writeJSON(w, 409, map[string]string{"error": "the previous run is still live", "id": id})
		case errors.Is(err, controller.ErrRateLimited):
			fail(w, 429, "too many runs of this responsibility in the last hour")
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 400, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			writeJSON(w, 201, map[string]any{"id": id, "created": true})
		}
	}))
}
