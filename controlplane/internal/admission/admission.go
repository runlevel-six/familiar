// SPDX-License-Identifier: Apache-2.0

// Package admission is the control plane's minimum resource admission
// (design §8, R-13, S-11): before heavy work starts it checks the node's
// memory requests and use against thresholds from the owner's policy data,
// with read-only facts from the Kubernetes API and Prometheus. Unknown,
// stale or unreadable facts defer heavy work; nothing here can raise a
// quota, priority or another workload's allocation.
package admission

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Admission states, as the policy sees them (environment.admission).
const (
	Normal   = "normal"
	Pressure = "pressure"
	Degraded = "degraded" // node unhealthy (NotReady, memory or PID pressure)
	Stale    = "stale"    // facts missing, failing or too old
)

// Facts is one reading of the node.
type Facts struct {
	AllocatableBytes int64
	RequestedBytes   int64 // non-terminal pods' effective requests incl. pod overhead
	UsedFrac         float64
	SampleAge        time.Duration // age of the memory-use sample
	NodeHealthy      bool
	Unhealthy        string // which condition, when not healthy
	At               time.Time
}

func (f Facts) RequestedFrac() float64 {
	if f.AllocatableBytes <= 0 {
		return 1
	}
	return float64(f.RequestedBytes) / float64(f.AllocatableBytes)
}

type Source interface {
	Read(ctx context.Context) (Facts, error)
}

// Thresholds come from the policy's data registry (data.admission.*).
type Thresholds struct {
	MaxRequestedFrac, MaxUsedFrac float64
	MaxAge                        time.Duration
	// Over the requested-memory guard (owner, 2026-12-13): heavy work is
	// still admitted while measured use stays at or below OverRequestMaxUsed
	// and requests stay at or below HardMaxRequested (requests are
	// bookkeeping; use is what runs out). Zero: off (the guard is strict).
	OverRequestMaxUsed, HardMaxRequested float64
}

// overAllowed: requests above the guard are fine at this use and size.
func (t Thresholds) overAllowed(requested, used float64) bool {
	return t.OverRequestMaxUsed > 0 && t.HardMaxRequested > 0 && used <= t.OverRequestMaxUsed && requested <= t.HardMaxRequested
}

func ThresholdsFrom(e *policy.Engine) (Thresholds, bool) {
	r, ok1 := e.DataNumber("admission.max_memory_requested_frac")
	u, ok2 := e.DataNumber("admission.max_memory_used_frac")
	a, ok3 := e.DataNumber("admission.max_metrics_age_seconds")
	if !ok1 || !ok2 || !ok3 || r <= 0 || r > 1 || u <= 0 || u > 1 || a <= 0 {
		return Thresholds{}, false
	}
	t := Thresholds{MaxRequestedFrac: r, MaxUsedFrac: u, MaxAge: time.Duration(a * float64(time.Second))}
	// Optional, both or neither: admission above the requested-memory guard
	// while real use is low.
	ou, ok4 := e.DataNumber("admission.over_request_max_used_frac")
	hm, ok5 := e.DataNumber("admission.hard_max_requested_frac")
	if ok4 && ok5 && ou > 0 && ou <= u && hm >= r && hm <= 1 {
		t.OverRequestMaxUsed, t.HardMaxRequested = ou, hm
	}
	return t, true
}

type Admitter struct {
	Source     Source
	Thresholds func() (Thresholds, bool)
	// HeavyRequestBytes is what one heavy execution adds to the node's
	// requests (its template's memory request plus pod overhead).
	HeavyRequestBytes int64
	RetryAfter        time.Duration
	Now               func() time.Time
	// Pending returns memory the control plane has committed that the facts
	// may not show yet: heavy work admitted, or started since `since` (the
	// facts' sample time), which metrics lag behind. Nil means none.
	Pending func(since time.Time) int64

	mu      sync.Mutex
	last    Facts
	have    bool
	lastErr error
}

// Refresh reads the source once. A failed read keeps the last facts, which
// then age into Stale.
func (a *Admitter) Refresh(ctx context.Context) error {
	f, err := a.Source.Read(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastErr = err
	if err == nil {
		f.At = a.now()
		a.last, a.have = f, true
	}
	return err
}

func (a *Admitter) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// State evaluates the current facts against the thresholds.
func (a *Admitter) State() (state, reason string, f Facts) {
	a.mu.Lock()
	f, have := a.last, a.have
	a.mu.Unlock()
	t, ok := a.Thresholds()
	switch {
	case !ok:
		return Stale, "no admission thresholds in the active policy", f
	case !have:
		return Stale, "no resource facts yet", f
	}
	age := a.now().Sub(f.At) + f.SampleAge
	switch {
	case age > t.MaxAge:
		return Stale, fmt.Sprintf("resource facts %s old (max %s)", age.Round(time.Second), t.MaxAge), f
	case !f.NodeHealthy:
		return Degraded, "node condition " + f.Unhealthy, f
	case f.RequestedFrac() > t.MaxRequestedFrac && !t.overAllowed(f.RequestedFrac(), f.UsedFrac):
		return Pressure, fmt.Sprintf("memory requested %.1f%% > %.1f%%", 100*f.RequestedFrac(), 100*t.MaxRequestedFrac), f
	case f.UsedFrac > t.MaxUsedFrac:
		return Pressure, fmt.Sprintf("memory used %.1f%% > %.1f%%", 100*f.UsedFrac, 100*t.MaxUsedFrac), f
	}
	return Normal, "", f
}

// Environment is what policy decisions see (heavy actions need "normal").
func (a *Admitter) Environment() policy.Environment {
	st, _, f := a.State()
	env := policy.Environment{Admission: st}
	if f.AllocatableBytes > 0 {
		req, used := f.RequestedFrac(), f.UsedFrac
		age := (a.now().Sub(f.At) + f.SampleAge).Seconds()
		env.MemoryRequestedFrac, env.MemoryUsedFrac, env.MetricsAgeSeconds = &req, &used, &age
	}
	return env
}

// Admit is the controller's AdmitFunc. Light work (no sandbox) is admitted;
// heavy work only in the normal state and only if its own request still
// fits under the requested-memory threshold.
func (a *Admitter) Admit(_ string, heavy bool) (bool, time.Duration, string) {
	if !heavy {
		return true, 0, ""
	}
	retry := a.RetryAfter
	if retry <= 0 {
		retry = time.Minute
	}
	st, why, f := a.State()
	if st != Normal {
		return false, retry, st + ": " + why
	}
	t, _ := a.Thresholds()
	if a.HeavyRequestBytes <= 0 {
		return false, retry, "heavy execution size unknown"
	}
	var pending int64
	if a.Pending != nil {
		pending = a.Pending(f.At.Add(-f.SampleAge))
	}
	after := float64(f.RequestedBytes+pending+a.HeavyRequestBytes) / float64(f.AllocatableBytes)
	if after > t.MaxRequestedFrac && !t.overAllowed(after, f.UsedFrac) {
		if t.OverRequestMaxUsed > 0 {
			return false, retry, fmt.Sprintf("would raise memory requested to %.1f%% (max %.1f%%, or up to %.0f%% while use is at most %.0f%%; use is %.1f%%)",
				100*after, 100*t.MaxRequestedFrac, 100*t.HardMaxRequested, 100*t.OverRequestMaxUsed, 100*f.UsedFrac)
		}
		return false, retry, fmt.Sprintf("would raise memory requested to %.1f%% (max %.1f%%)", 100*after, 100*t.MaxRequestedFrac)
	}
	return true, 0, ""
}
