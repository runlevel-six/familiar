// SPDX-License-Identifier: Apache-2.0

// Package audit emits the control plane's enforcement-point audit events
// (design §6, S-13) as JSON lines on stdout, where log-keeper archives them
// out of Familiar's reach. Events have typed fields only: no free text from
// workers or models, no credentials, no prompts. The control plane's own
// SQLite history supplements this record; it never replaces it.
package audit

import (
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Event is one audited decision or effect. Every field is set by trusted
// code; values that originate elsewhere (resource ids, reasons) pass through
// Label, which keeps printable text only and bounds length.
type Event struct {
	Kind          string `json:"kind"`            // e.g. policy.activated, decision, approval.decided, effect.attempt
	Actor         string `json:"actor,omitempty"` // authenticated owner, service or execution id
	Assignment    string `json:"assignment,omitempty"`
	Execution     int64  `json:"execution,omitempty"` // fence
	Action        string `json:"action,omitempty"`
	Resource      string `json:"resource,omitempty"`
	Decision      string `json:"decision,omitempty"` // allow | require_approval | deny | defer
	PolicyVersion string `json:"policy_version,omitempty"`
	Approval      string `json:"approval,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Correlation   string `json:"correlation,omitempty"`
}

// Emitter writes events in order with a monotonically increasing sequence.
type Emitter struct {
	mu  sync.Mutex
	w   io.Writer
	seq int64
	now func() time.Time
}

func New(w io.Writer) *Emitter { return &Emitter{w: w, now: time.Now} }

const maxField = 256

// Label makes a value safe to log: printable runes only, no newlines or
// control/bidi characters, bounded length.
func Label(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= maxField {
			b.WriteString("…")
			break
		}
		if unicode.IsPrint(r) && !unicode.Is(unicode.Bidi_Control, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Emit writes one event; it returns the sequence number assigned.
func (e *Emitter) Emit(ev Event) int64 {
	for _, f := range []*string{&ev.Kind, &ev.Actor, &ev.Assignment, &ev.Action, &ev.Resource, &ev.Decision,
		&ev.PolicyVersion, &ev.Approval, &ev.Outcome, &ev.Reason, &ev.Correlation} {
		*f = Label(*f)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	line, _ := json.Marshal(struct {
		Time  string `json:"time"`
		Audit bool   `json:"audit"`
		Seq   int64  `json:"seq"`
		Event
	}{e.now().UTC().Format(time.RFC3339Nano), true, e.seq, ev})
	_, _ = e.w.Write(append(line, '\n'))
	return e.seq
}
