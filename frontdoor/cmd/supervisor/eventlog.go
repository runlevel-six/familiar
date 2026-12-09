// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// eventLog is the append-only record of everything that crossed the
// supervisor, on the session's data volume: the basis for replay to a
// reattaching client and for crash recovery. Secrets never reach it: the
// hello is logged without its params, and injected MCP headers are redacted
// before a message is recorded.
type eventLog struct {
	f   *os.File
	now func() time.Time
}

func openEventLog(path string, now func() time.Time) (*eventLog, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return &eventLog{f: f, now: now}, nil
}

// record appends one line: time, direction (client, agent, supervisor) and
// the message, kept as JSON when it is JSON.
func (l *eventLog) record(dir string, raw []byte) {
	raw = []byte(strings.TrimSpace(string(raw)))
	if !json.Valid(raw) {
		b, _ := json.Marshal(string(raw))
		raw = b
	}
	fmt.Fprintf(l.f, `{"t":%q,"dir":%q,"msg":%s}`+"\n", l.now().UTC().Format(time.RFC3339Nano), dir, raw)
}

// event records a supervisor event.
func (l *eventLog) event(kind string, fields map[string]any) {
	m := map[string]any{"event": kind}
	for k, v := range fields {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	l.record("supervisor", b)
}

// each calls fn for every line of the log, from the start.
func (l *eventLog) each(fn func(line []byte)) error {
	f, err := os.Open(l.f.Name())
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			fn(line)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// interrupted is what the log says about a turn that never ended: the
// pod died while it ran.
type interrupted struct {
	Session  string `json:"session"`
	Started  string `json:"started"`
	LastTool string `json:"lastTool,omitempty"` // title and input of the last tool call seen
}

// logState is what a fresh supervisor learns from the log of the one before.
type logState struct {
	interrupted map[string]*interrupted // session id ->
	ended       string                  // why the session was ended, if it was
}

// scan reads the whole log. A turn opens with a turn-start event and closes
// with turn-end or turn-abandoned; one still open was cut off.
func (l *eventLog) scan() (logState, error) {
	st := logState{interrupted: map[string]*interrupted{}}
	err := l.each(func(line []byte) {
		var e struct {
			T   string `json:"t"`
			Dir string `json:"dir"`
			Msg struct {
				Event   string `json:"event"`
				Session string `json:"session"`
				Reason  string `json:"reason"`
				Method  string `json:"method"`
				Params  struct {
					SessionID string          `json:"sessionId"`
					Update    json.RawMessage `json:"update"`
				} `json:"params"`
			} `json:"msg"`
		}
		if json.Unmarshal(line, &e) != nil {
			return
		}
		m := e.Msg
		switch {
		case e.Dir == "supervisor" && m.Event == "turn-start":
			st.interrupted[m.Session] = &interrupted{Session: m.Session, Started: e.T}
		case e.Dir == "supervisor" && (m.Event == "turn-end" || m.Event == "turn-abandoned"):
			delete(st.interrupted, m.Session)
		case e.Dir == "supervisor" && m.Event == "session-ended":
			st.ended = m.Reason
		case e.Dir == "agent" && m.Method == "session/update":
			if it := st.interrupted[m.Params.SessionID]; it != nil {
				if t := toolCallSummary(m.Params.Update); t != "" {
					it.LastTool = t
				}
			}
		}
	})
	return st, err
}

// toolCallSummary describes a tool_call update ("" for other updates).
func toolCallSummary(update json.RawMessage) string {
	var u struct {
		Kind     string          `json:"sessionUpdate"`
		Title    string          `json:"title"`
		RawInput json.RawMessage `json:"rawInput"`
	}
	if json.Unmarshal(update, &u) != nil || u.Kind != "tool_call" {
		return ""
	}
	s := u.Title
	if len(u.RawInput) > 0 {
		in := string(u.RawInput)
		if len(in) > 300 {
			in = in[:300] + "…"
		}
		s += " " + in
	}
	return s
}
