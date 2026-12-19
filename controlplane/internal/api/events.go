// SPDX-License-Identifier: Apache-2.0

package api

// Live conversation (M1.4, ADR-0007): workers post drafts of the reply as the
// model writes it; the owner follows a conversation over Server-Sent Events.
// History stays the record: drafts are in memory only, replaced by the
// worker's final entry, and lost on restart (the next turn writes again).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

const maxDraft = 64 << 10

type draft struct {
	Text  string `json:"text"`
	Tool  string `json:"tool,omitempty"` // the tool being called, if any
	Fence int64  `json:"-"`
	Rev   int64  `json:"rev"`
}

// hub wakes event streams when something changes for an assignment.
type hub struct {
	mu     sync.Mutex
	wake   map[string]chan struct{}
	drafts map[string]draft
	rev    int64
}

func (h *hub) waitCh(id string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.wake == nil {
		h.wake = map[string]chan struct{}{}
	}
	c, ok := h.wake[id]
	if !ok {
		c = make(chan struct{})
		h.wake[id] = c
	}
	return c
}

func (h *hub) notify(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.wake[id]; ok {
		close(c)
		delete(h.wake, id)
	}
}

func (h *hub) setDraft(id string, d draft) {
	h.mu.Lock()
	if h.drafts == nil {
		h.drafts = map[string]draft{}
	}
	h.rev++
	d.Rev = h.rev
	h.drafts[id] = d
	h.mu.Unlock()
	h.notify(id)
}

func (h *hub) clearDraft(id string) {
	h.mu.Lock()
	_, had := h.drafts[id]
	delete(h.drafts, id)
	h.mu.Unlock()
	if had {
		h.notify(id)
	}
}

func (h *hub) draftOf(id string) (draft, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, ok := h.drafts[id]
	return d, ok
}

// changed is called after any API change to an assignment.
func (s *Service) changed(id string) { s.events.notify(id) }

// workerDraft: POST /w/draft {text, tool?}: the reply so far (replaces the
// previous draft). Only the live execution's own assignment.
func (s *Service) workerDraft(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	var in struct {
		Text string `json:"text"`
		Tool string `json:"tool"`
	}
	if !decodeLimit(w, r, &in, maxDraft+1024) {
		return
	}
	if len(in.Text) > maxDraft || len(in.Tool) > 64 || !utf8.ValidString(in.Text+in.Tool) {
		fail(w, 400, "draft: text up to 64 KiB, tool name up to 64 bytes")
		return
	}
	s.events.setDraft(wc.claims.Assignment, draft{Text: in.Text, Tool: in.Tool, Fence: wc.claims.Fence})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type stateEvent struct {
	State   string  `json:"state"`
	Reason  string  `json:"reason"`
	Class   string  `json:"class"`
	Model   string  `json:"model"`
	Spent   float64 `json:"spent_usd"`
	Held    float64 `json:"held_usd"` // part of Spent still reserved for a call in progress
	Budget  float64 `json:"budget_usd"`
	Project string  `json:"project"`
	// ADR-0022 §2: work time used and its limit, in whole minutes (0 limit:
	// none), and when the approval's lifetime lapses.
	WorkUsedMin  int64 `json:"work_used_min"`
	WorkLimitMin int64 `json:"work_limit_min"`
	ExpiresNS    int64 `json:"expires_ns"`
}

// ownerEvents: GET /api/assignments/{id}/events (SSE). Events: "entry"
// (history, id = seq: reconnect with Last-Event-ID or ?after=), "state",
// "draft" (the reply being written; empty text when it is gone).
func (s *Service) ownerEvents(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("id")
	if _, err := s.Ctl.Get(r.Context(), id); err != nil {
		fail(w, 404, "no such assignment")
		return
	}
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if q := r.URL.Query().Get("after"); q != "" {
		after, _ = strconv.ParseInt(q, 10, 64)
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	send := func(event, eid string, v any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		b, _ := json.Marshal(v)
		if eid != "" {
			if _, err := fmt.Fprintf(w, "id: %s\n", eid); err != nil {
				return false
			}
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	var lastState stateEvent
	var lastDraft int64 = -1
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	deadline := time.Now().Add(30 * time.Minute) // the browser reconnects
	for time.Now().Before(deadline) {
		wake := s.events.waitCh(id)
		for {
			h, err := s.Ctl.History(r.Context(), id, after, 100)
			if err != nil {
				return
			}
			for _, e := range h {
				if !send("entry", strconv.FormatInt(e.Seq, 10), e) {
					return
				}
				after = e.Seq
			}
			if len(h) < 100 {
				break
			}
		}
		a, err := s.Ctl.Get(r.Context(), id)
		if err != nil {
			return
		}
		st := stateEvent{State: a.State, Reason: a.Reason, Class: a.ContextClass, Model: a.Model, Spent: a.SpentUSD, Held: a.HeldUSD, Budget: a.BudgetUSD, Project: a.Project,
			WorkUsedMin: a.WorkUsedNS / int64(time.Minute), WorkLimitMin: a.WorkLimitNS / int64(time.Minute), ExpiresNS: a.DeadlineNS}
		if st != lastState {
			if !send("state", "", st) {
				return
			}
			lastState = st
		}
		d, ok := s.events.draftOf(id)
		switch {
		case ok && d.Rev != lastDraft:
			if !send("draft", "", d) {
				return
			}
			lastDraft = d.Rev
		case !ok && lastDraft != 0 && lastDraft != -1:
			if !send("draft", "", draft{}) {
				return
			}
			lastDraft = 0
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-time.After(3 * time.Second): // state changes made by the controller's loop
		case <-keepalive.C:
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
