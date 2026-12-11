// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// JSON-RPC as ACP uses it: newline-delimited, on the engine's stdio and on
// the client's TCP connection alike.
type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

func (m msg) isRequest() bool      { return m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null" }
func (m msg) isNotification() bool { return m.Method != "" && !m.isRequest() }
func (m msg) isResponse() bool     { return m.Method == "" && len(m.ID) > 0 }

func encode(m msg) []byte {
	m.JSONRPC = "2.0"
	b, _ := json.Marshal(m)
	return append(b, '\n')
}

func rpcErr(code int, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"code": code, "message": text})
	return b
}

// Client methods the engine is allowed to see. Anything else is refused by
// the supervisor: session/set_mode would switch Goose from approve to auto,
// and the profile never changes during a session (D57, P4).
var clientMethods = []string{"initialize", "session/new", "session/load", "session/prompt", "session/list"}

type config struct {
	clientToken []byte        // the per-pod secret the session service presents
	servers     []mcpServer   // the profile's MCP servers (profile.go): the session's only tools
	workdir     string        // the engine's cwd, whatever the client asks
	permTimeout time.Duration // deny an unanswered approval after this
	turnIdle    time.Duration // cancel a turn with no engine traffic for this long (approval waits excluded)
	cancelGrace time.Duration // how long the engine must stay quiet after a recovery cancel
	helloWait   time.Duration // how long a new connection has to say hello
	version     string
}

type origin struct {
	conn     *clientConn // nil: the supervisor's own request
	clientID json.RawMessage
	method   string
	session  string
	recover  *interrupted // session/load of a session cut off mid-turn
}

type turn struct {
	id          int64
	session     string
	byUs        bool // the supervisor's recovery prompt
	lastTraffic time.Time
	cancelledAt time.Time // the watchdog's cancel
}

type permission struct {
	session  string
	raw      []byte // as sent to clients, options stripped
	allowed  map[string]bool
	rejectID string // an option that refuses (reject_once), "" to answer cancelled
	timer    *time.Timer
}

// clientConn writes through its own queue and goroutine, so a slow client
// never holds the supervisor's lock; one that falls too far behind is
// dropped (it can reattach and replay).
type clientConn struct {
	c      net.Conn
	authed bool
	out    chan []byte
	closed bool // guarded by sup.mu, like every send on out
}

func newClientConn(c net.Conn) *clientConn {
	cc := &clientConn{c: c, out: make(chan []byte, 4096)}
	go func() {
		w := bufio.NewWriter(c)
		for b := range cc.out {
			if _, err := w.Write(b); err != nil {
				break
			}
			if len(cc.out) == 0 {
				if err := w.Flush(); err != nil {
					break
				}
			}
		}
		c.Close()
		for range cc.out { // drain until closed
		}
	}()
	return cc
}

// closeLocked ends the writer; the caller holds sup.mu.
func (cc *clientConn) closeLocked() {
	if !cc.closed {
		cc.closed = true
		close(cc.out)
	}
}

type sup struct {
	cfg  config
	log  *slog.Logger
	ev   *eventLog
	prof *profile // nil in tests that don't need it
	now  func() time.Time
	http *http.Client
	exit func(reason string) // ends the process; the pod restarts and recovery runs

	mu         sync.Mutex
	engineQ    chan []byte // to the engine's stdin, written by one goroutine
	client     *clientConn
	workToken  string
	webToken   string // for servers marked webToken; only profiles that reach the web get one
	initResult json.RawMessage
	nextID     int64
	calls      map[int64]*origin
	perms      map[string]*permission // agent request id ->
	turns      map[string]*turn       // session id -> the running turn
	recovering map[string]bool
	cut        map[string]*interrupted // from the log at start
	ended      string
	lastAgent  map[string]time.Time // session id -> last engine traffic
}

func newSup(cfg config, ev *eventLog, st logState, engineIn io.Writer, log *slog.Logger) *sup {
	s := &sup{cfg: cfg, ev: ev, log: log, now: time.Now, http: &http.Client{Timeout: 15 * time.Second},
		exit:    func(string) {},
		engineQ: make(chan []byte, 4096), nextID: 1000,
		calls: map[int64]*origin{}, perms: map[string]*permission{}, turns: map[string]*turn{},
		recovering: map[string]bool{}, cut: st.interrupted, ended: st.ended, lastAgent: map[string]time.Time{}}
	// Writing to the engine under the lock could deadlock against the engine
	// writing to us; one goroutine does it instead.
	go func() {
		for b := range s.engineQ {
			if _, err := engineIn.Write(b); err != nil {
				s.log.Error("engine write", "err", err)
			}
		}
	}()
	return s
}

// ---------- the engine side ----------

func (s *sup) readEngine(r io.Reader) {
	br := bufio.NewReaderSize(r, 4<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			s.fromEngine(line)
		}
		if err != nil {
			return
		}
	}
}

func (s *sup) toEngineLocked(m msg, record bool) {
	b := encode(m)
	if record {
		s.ev.record("supervisor", b)
	}
	select {
	case s.engineQ <- b:
	default:
		s.log.Error("engine queue full; dropping a message")
	}
}

func (s *sup) fromEngine(line []byte) {
	var m msg
	if json.Unmarshal(line, &m) != nil {
		s.ev.record("agent", line)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ev.record("agent", line)
	if sid := sessionOf(m.Params); sid != "" {
		s.lastAgent[sid] = s.now()
		if t := s.turns[sid]; t != nil {
			t.lastTraffic = s.now()
		}
	}
	switch {
	case m.isResponse():
		s.engineResponseLocked(m)
	case m.Method == "session/request_permission" && m.isRequest():
		s.permissionLocked(m)
	case m.isRequest():
		// fs/*, terminal/*: the client said it has neither, and the
		// supervisor never lets one through.
		s.toEngineLocked(msg{ID: m.ID, Error: rpcErr(-32601, "not supported by this client")}, true)
	default:
		s.toClientLocked(line)
	}
}

func (s *sup) engineResponseLocked(m msg) {
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	o := s.calls[id]
	if err != nil || o == nil {
		s.log.Warn("unmatched engine response", "id", string(m.ID))
		return
	}
	delete(s.calls, id)
	switch o.method {
	case "initialize":
		if m.Error == nil {
			s.initResult = m.Result
		}
	case "session/new":
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(m.Result, &r) == nil && r.SessionID != "" {
			s.ev.event("session-new", map[string]any{"session": r.SessionID})
		}
	case "session/prompt":
		s.turnEndedLocked(o.session, m)
	}
	if o.conn != nil {
		s.toConnLocked(o.conn, encode(msg{ID: o.clientID, Result: m.Result, Error: m.Error}))
	}
	if o.method == "session/load" && o.recover != nil {
		if m.Error != nil {
			delete(s.recovering, o.session) // not loaded: nothing resumed; the next load tries again
		} else {
			s.startRecoveryLocked(o.recover)
		}
	}
}

// ---------- approvals ----------

func (s *sup) permissionLocked(m msg) {
	var p map[string]json.RawMessage
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	var opts []struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
	}
	_ = json.Unmarshal(p["options"], &opts)
	sid := sessionOf(m.Params)
	pm := &permission{session: sid, allowed: map[string]bool{}}
	kept := opts[:0]
	for _, o := range opts {
		// "Always" grants more than the request shows (the whole tool, for
		// every session); standing grants live only in the profile (D52).
		if o.Kind == "allow_always" || o.Kind == "reject_always" {
			continue
		}
		kept = append(kept, o)
		pm.allowed[o.OptionID] = true
		if o.Kind == "reject_once" {
			pm.rejectID = o.OptionID
		}
	}
	p["options"], _ = json.Marshal(kept)
	params, _ := json.Marshal(p)
	pm.raw = encode(msg{ID: m.ID, Method: m.Method, Params: params})
	key := string(m.ID)
	s.perms[key] = pm
	if s.recovering[sid] {
		s.denyLocked(key, "recovering: a request from the resumed turn")
		return
	}
	pm.timer = time.AfterFunc(s.cfg.permTimeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.denyLocked(key, "timeout")
	})
	s.toClientLocked(pm.raw)
}

func (s *sup) denyLocked(key, why string) {
	pm := s.perms[key]
	if pm == nil {
		return
	}
	delete(s.perms, key)
	if pm.timer != nil {
		pm.timer.Stop()
	}
	outcome := map[string]string{"outcome": "cancelled"}
	if pm.rejectID != "" {
		outcome = map[string]string{"outcome": "selected", "optionId": pm.rejectID}
	}
	res, _ := json.Marshal(map[string]any{"outcome": outcome})
	s.ev.event("permission-denied", map[string]any{"id": json.RawMessage(key), "session": pm.session, "why": why})
	s.toEngineLocked(msg{ID: json.RawMessage(key), Result: res}, true)
	s.notifyLocked("_supervisor/notice", map[string]any{"kind": "permission-denied", "id": json.RawMessage(key),
		"message": fmt.Sprintf("approval %s denied: %s", key, why)})
}

// answerLocked passes the client's answer on, unless it names an option the
// client was never offered (an "always", or a made-up id): that is a denial.
func (s *sup) answerLocked(m msg) {
	key := string(m.ID)
	pm := s.perms[key]
	if pm == nil {
		return // already answered or timed out
	}
	var r struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if json.Unmarshal(m.Result, &r) != nil || (r.Outcome.Outcome == "selected" && !pm.allowed[r.Outcome.OptionID]) ||
		(r.Outcome.Outcome != "selected" && r.Outcome.Outcome != "cancelled") {
		s.denyLocked(key, "answer named an option that wasn't offered")
		return
	}
	delete(s.perms, key)
	pm.timer.Stop()
	s.toEngineLocked(msg{ID: m.ID, Result: m.Result}, false)
}

// ---------- turns ----------

func (s *sup) turnEndedLocked(sid string, m msg) {
	t := s.turns[sid]
	delete(s.turns, sid)
	var r struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(m.Result, &r)
	s.ev.event("turn-end", map[string]any{"session": sid, "stopReason": r.StopReason, "byUs": t != nil && t.byUs})
	s.afterTurnLocked()
	s.notifyLocked("_supervisor/turn_ended", map[string]any{"sessionId": sid, "stopReason": r.StopReason})
}

// afterTurnLocked: prune the request logs, then check the engine's rules.
func (s *sup) afterTurnLocked() {
	if s.prof == nil {
		return
	}
	if n, err := s.prof.prune(); err != nil {
		s.log.Error("prune", "err", err)
	} else if n > 0 {
		s.ev.event("pruned", map[string]any{"files": n})
	}
	if err := s.prof.check(); err != nil {
		s.endLocked(err.Error())
	}
}

// endLocked ends the session for good: no more prompts, here or after a
// restart (the event is in the log). The session service retires the pod.
func (s *sup) endLocked(reason string) {
	if s.ended != "" {
		return
	}
	s.ended = reason
	s.ev.event("session-ended", map[string]any{"reason": reason})
	s.log.Error("session ended", "reason", reason)
	for sid := range s.turns {
		s.toEngineLocked(msg{Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": sid})}, true)
	}
	s.noticeLocked("session-ended", reason)
}

func (s *sup) startTurnLocked(id int64, sid string, byUs bool) {
	s.turns[sid] = &turn{id: id, session: sid, byUs: byUs, lastTraffic: s.now()}
	s.ev.event("turn-start", map[string]any{"session": sid, "id": id, "byUs": byUs})
}

// watchdog cancels a turn that has gone quiet (approval waits excluded) and,
// if the cancel doesn't end it, ends the process: the pod restarts and the
// turn is recovered like any other cut-off one.
func (s *sup) watchdog(ctx context.Context, every time.Duration) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		s.mu.Lock()
		now := s.now()
		for sid, t := range s.turns {
			if s.waitingOnApprovalLocked(sid) {
				t.lastTraffic = now
				continue
			}
			switch {
			case t.cancelledAt.IsZero() && now.Sub(t.lastTraffic) > s.cfg.turnIdle:
				t.cancelledAt = now
				s.ev.event("watchdog-cancel", map[string]any{"session": sid, "idle": now.Sub(t.lastTraffic).String()})
				s.toEngineLocked(msg{Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": sid})}, true)
				s.noticeLocked("watchdog", "turn cancelled: no engine activity for "+s.cfg.turnIdle.String())
			case !t.cancelledAt.IsZero() && now.Sub(t.cancelledAt) > time.Minute:
				s.ev.event("watchdog-exit", map[string]any{"session": sid})
				s.mu.Unlock()
				s.exit("engine didn't end a cancelled turn")
				return
			}
		}
		s.mu.Unlock()
	}
}

func (s *sup) waitingOnApprovalLocked(sid string) bool {
	for _, p := range s.perms {
		if p.session == sid {
			return true
		}
	}
	return false
}

// ---------- recovery ----------

// startRecoveryLocked runs once the engine has loaded a session whose last
// turn was cut off. Goose resumes such a turn by itself and can re-issue the
// call that was in flight (S4): cancel it at once, refuse its approval
// requests, and when the engine is quiet, start a turn of our own that says
// what happened.
func (s *sup) startRecoveryLocked(it *interrupted) {
	sid := it.Session
	s.recovering[sid] = true
	s.ev.event("recovery-start", map[string]any{"session": sid, "cutOff": it.Started, "lastTool": it.LastTool})
	s.toEngineLocked(msg{Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": sid})}, true)
	s.noticeLocked("recovery", "the last turn was cut off by a restart; cancelling what the engine resumed")
	deadline := s.now().Add(20 * s.cfg.cancelGrace)
	var wait func()
	wait = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.now().Sub(s.lastAgent[sid]) < s.cfg.cancelGrace && s.now().Before(deadline) {
			time.AfterFunc(s.cfg.cancelGrace, wait)
			return
		}
		delete(s.cut, sid)
		delete(s.recovering, sid)
		delete(s.turns, sid)
		s.ev.event("turn-abandoned", map[string]any{"session": sid})
		note := "[supervisor] Your previous turn was cut off at " + it.Started + " when this session's pod restarted. "
		if it.LastTool != "" {
			note += "The last tool call was: " + it.LastTool + ". It may or may not have completed. "
		}
		note += "Anything the engine resumed after the restart was cancelled. Check the current state (read the files) before redoing anything, and don't repeat a write without checking it is still needed. Then say briefly where things stand."
		id := s.nextIDLocked()
		s.calls[id] = &origin{method: "session/prompt", session: sid}
		s.startTurnLocked(id, sid, true)
		s.toEngineLocked(msg{ID: idJSON(id), Method: "session/prompt", Params: mustJSON(map[string]any{
			"sessionId": sid, "prompt": []map[string]string{{"type": "text", "text": note}}})}, true)
	}
	time.AfterFunc(s.cfg.cancelGrace, wait)
}

// ---------- the client side ----------

func (s *sup) serve(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.Warn("accept", "err", err)
			continue
		}
		go s.handleConn(c)
	}
}

func (s *sup) handleConn(c net.Conn) {
	cc := newClientConn(c)
	defer func() {
		s.mu.Lock()
		cc.closeLocked()
		if s.client == cc {
			s.client = nil
			s.ev.event("client-detach", nil)
		}
		s.mu.Unlock()
	}()
	_ = c.SetReadDeadline(time.Now().Add(s.cfg.helloWait))
	r := bufio.NewReaderSize(c, 4<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if !s.fromClient(cc, line) {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// fromClient handles one line; false closes the connection.
func (s *sup) fromClient(cc *clientConn, line []byte) bool {
	var m msg
	if json.Unmarshal(line, &m) != nil {
		return cc.authed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !cc.authed {
		return s.helloLocked(cc, m)
	}
	if s.client != cc {
		return false // replaced by a newer client
	}
	switch {
	case m.isResponse():
		s.ev.record("client", line)
		s.answerLocked(m)
	case m.isNotification():
		s.ev.record("client", line)
		if m.Method == "session/cancel" {
			s.toEngineLocked(msg{Method: m.Method, Params: m.Params}, false)
		}
	case m.isRequest():
		s.clientRequestLocked(cc, m, line)
	}
	return true
}

func (s *sup) helloLocked(cc *clientConn, m msg) bool {
	var p struct {
		Token     string `json:"token"`
		WorkToken string `json:"workToken"`
		WebToken  string `json:"webToken"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if m.Method != "_supervisor/hello" || !m.isRequest() ||
		subtle.ConstantTimeCompare([]byte(p.Token), s.cfg.clientToken) != 1 {
		s.ev.event("client-refused", map[string]any{"remote": cc.c.RemoteAddr().String()})
		s.log.Warn("client refused", "remote", cc.c.RemoteAddr().String())
		if m.isRequest() {
			s.toConnLocked(cc, encode(msg{ID: m.ID, Error: rpcErr(-32001, "unauthorized")}))
		}
		return false
	}
	_ = cc.c.SetReadDeadline(time.Time{})
	cc.authed = true
	if s.client != nil {
		s.client.closeLocked() // newest client wins
		s.client.c.Close()
	}
	s.client = cc
	if p.WorkToken != "" {
		s.workToken = p.WorkToken
	}
	if p.WebToken != "" {
		s.webToken = p.WebToken
	}
	s.ev.event("client-attach", map[string]any{"remote": cc.c.RemoteAddr().String(), "workToken": p.WorkToken != "", "webToken": p.WebToken != ""})
	cut := []string{}
	for sid := range s.cut {
		cut = append(cut, sid)
	}
	slices.Sort(cut)
	s.toConnLocked(cc, encode(msg{ID: m.ID, Result: mustJSON(map[string]any{
		"supervisor": s.cfg.version, "ended": s.ended, "interrupted": cut})}))
	for _, pm := range s.perms { // approvals that waited for a client
		s.toConnLocked(cc, pm.raw)
	}
	return true
}

func (s *sup) clientRequestLocked(cc *clientConn, m msg, line []byte) {
	reply := func(res any, err json.RawMessage) {
		var r json.RawMessage
		if err == nil {
			r = mustJSON(res)
		}
		s.toConnLocked(cc, encode(msg{ID: m.ID, Result: r, Error: err}))
	}
	switch m.Method {
	case "_supervisor/replay":
		s.ev.record("client", line)
		n := 0
		_ = s.ev.each(func(l []byte) {
			n++
			s.toConnLocked(cc, encode(msg{Method: "_supervisor/event", Params: json.RawMessage(trimNL(l))}))
		})
		reply(map[string]int{"events": n}, nil)
		return
	case "_supervisor/status":
		turns := []string{}
		for sid := range s.turns {
			turns = append(turns, sid)
		}
		reply(map[string]any{"ended": s.ended, "turns": turns, "pendingApprovals": len(s.perms)}, nil)
		return
	}
	if !slices.Contains(clientMethods, m.Method) {
		s.ev.record("client", line)
		reply(nil, rpcErr(-32601, m.Method+" is not available in this session"))
		return
	}
	sid := sessionOf(m.Params)
	o := &origin{conn: cc, clientID: m.ID, method: m.Method, session: sid}
	params := m.Params
	switch m.Method {
	case "initialize":
		s.ev.record("client", line)
		if s.initResult != nil {
			reply(s.initResult, nil)
			return
		}
		params = rewriteInitialize(params)
	case "session/new", "session/load":
		s.ev.record("client", redactParams(line))
		if s.ended != "" {
			reply(nil, rpcErr(-32002, "session ended: "+s.ended))
			return
		}
		if s.workToken == "" {
			reply(nil, rpcErr(-32002, "no work token: send one in _supervisor/hello"))
			return
		}
		for _, sv := range s.cfg.servers {
			tok := s.tokenFor(sv)
			if sv.WebToken && tok == "" {
				reply(nil, rpcErr(-32002, "no web token for "+sv.Name+": send one in _supervisor/hello"))
				return
			}
			if err := probeBroker(context.Background(), s.http, sv.URL, tok, sv.Tools); err != nil {
				s.ev.event("mcp-probe-failed", map[string]any{"server": sv.Name, "err": err.Error()})
				reply(nil, rpcErr(-32002, "not starting without "+sv.Name+": "+err.Error()))
				return
			}
		}
		params = s.rewriteSessionParams(params)
		if m.Method == "session/load" && s.cut[sid] != nil {
			// Goose resumes the cut-off turn, and asks to run its call
			// again, before it answers session/load: refuse from now.
			o.recover = s.cut[sid]
			s.recovering[sid] = true
			s.ev.event("recovery-armed", map[string]any{"session": sid})
		}
	case "session/prompt":
		s.ev.record("client", line)
		switch {
		case s.ended != "":
			reply(nil, rpcErr(-32002, "session ended: "+s.ended))
			return
		case s.recovering[sid] || s.cut[sid] != nil:
			reply(nil, rpcErr(-32003, "this session is recovering from a restart; wait for the supervisor's turn to end"))
			return
		case s.turns[sid] != nil:
			reply(nil, rpcErr(-32003, "a turn is already running in this session"))
			return
		}
	default:
		s.ev.record("client", line)
	}
	id := s.nextIDLocked()
	s.calls[id] = o
	if m.Method == "session/prompt" {
		s.startTurnLocked(id, sid, false)
	}
	fwd := msg{ID: idJSON(id), Method: m.Method, Params: params}
	if m.Method == "session/new" || m.Method == "session/load" {
		s.ev.record("supervisor", redactParams(encode(fwd)))
		s.toEngineLocked(fwd, false)
		return
	}
	s.toEngineLocked(fwd, false)
}

// tokenFor is the token a server of the profile takes, if any.
func (s *sup) tokenFor(sv mcpServer) string {
	switch {
	case sv.WorkToken:
		return s.workToken
	case sv.WebToken:
		return s.webToken
	}
	return ""
}

// rewriteSessionParams fixes the cwd and replaces the client's MCP servers
// with the profile's, each token only to the servers that take it.
func (s *sup) rewriteSessionParams(params json.RawMessage) json.RawMessage {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		p = map[string]json.RawMessage{}
	}
	p["cwd"] = mustJSON(s.cfg.workdir)
	servers := []map[string]any{}
	for _, sv := range s.cfg.servers {
		headers := []map[string]string{}
		if tok := s.tokenFor(sv); tok != "" {
			headers = append(headers, map[string]string{"name": "Authorization", "value": "Bearer " + tok})
		}
		servers = append(servers, map[string]any{"type": "http", "name": sv.Name, "url": sv.URL, "headers": headers})
	}
	p["mcpServers"] = mustJSON(servers)
	return mustJSON(p)
}

// rewriteInitialize tells the engine this client can't read or write files
// or run terminals for it: everything goes through MCP.
func rewriteInitialize(params json.RawMessage) json.RawMessage {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		p = map[string]json.RawMessage{}
	}
	p["clientCapabilities"] = mustJSON(map[string]any{
		"fs": map[string]bool{"readTextFile": false, "writeTextFile": false}, "terminal": false})
	return mustJSON(p)
}

// redactParams blanks MCP header values in a session/new or session/load line.
func redactParams(line []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return line
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(m["params"], &p) != nil {
		return line
	}
	var servers []map[string]json.RawMessage
	if json.Unmarshal(p["mcpServers"], &servers) == nil {
		for _, sv := range servers {
			var hs []map[string]string
			if json.Unmarshal(sv["headers"], &hs) == nil {
				for _, h := range hs {
					h["value"] = "[redacted]"
				}
				sv["headers"] = mustJSON(hs)
			}
			if _, ok := sv["env"]; ok {
				sv["env"] = json.RawMessage(`"[redacted]"`)
			}
		}
		p["mcpServers"] = mustJSON(servers)
	}
	m["params"] = mustJSON(p)
	return mustJSON(m)
}

// ---------- output ----------

func (s *sup) toConnLocked(cc *clientConn, b []byte) {
	if cc == nil || cc.closed {
		return
	}
	select {
	case cc.out <- b:
	default:
		s.log.Warn("client too slow; dropping it")
		cc.closeLocked()
		if s.client == cc {
			s.client = nil
		}
	}
}

func (s *sup) toClientLocked(b []byte) {
	if s.client != nil {
		if len(b) == 0 || b[len(b)-1] != '\n' {
			b = append(b, '\n')
		}
		s.toConnLocked(s.client, b)
	}
}

func (s *sup) notifyLocked(method string, params any) {
	b := encode(msg{Method: method, Params: mustJSON(params)})
	s.toClientLocked(b)
}

func (s *sup) noticeLocked(kind, text string) {
	s.notifyLocked("_supervisor/notice", map[string]string{"kind": kind, "message": text})
}

func (s *sup) nextIDLocked() int64 { s.nextID++; return s.nextID }

// ---------- helpers ----------

func sessionOf(params json.RawMessage) string {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(params, &p)
	return p.SessionID
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func idJSON(id int64) json.RawMessage { return json.RawMessage(strconv.FormatInt(id, 10)) }

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
