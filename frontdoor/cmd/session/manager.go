// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"
)

// podRunner is what the manager needs from the cluster (pods in
// production, a fake in tests).
type podRunner interface {
	ensure(ctx context.Context, id, profile, clientToken string) (string, error)
	stop(ctx context.Context, id string) error
	remove(ctx context.Context, id string) error
	running(ctx context.Context) ([]string, error)
	builds(ctx context.Context) (buildState, error)
}

// manager keeps one connection to each session's supervisor that is in use,
// records everything that comes over it in the store, and tells web clients
// watching that session. Only one session pod runs at a time (memory): a
// new one stops an idle one, or is refused while the other is busy. Sessions
// also yield to builds: none starts while a build step runs, and idle ones
// stop when a build step is waiting for a node.
type manager struct {
	st      *store
	pods    podRunner
	workKey []byte
	webKey  []byte // signs web tokens for profiles that reach the web (webProfiles); nil: none start
	dial    func(ctx context.Context, addr string) (net.Conn, error)
	now     func() time.Time
	log     *slog.Logger
	idle    time.Duration // stop a session pod after this long with nothing happening
	acpPort string

	mu   sync.Mutex
	live map[string]*live
	subs map[string]map[chan struct{}]struct{}
	busy map[string]bool // attaching
}

// live is one connected session.
type live struct {
	id      string
	conn    net.Conn
	out     chan []byte
	closed  bool
	nextID  int
	replies map[int]chan msg
	// Approval requests waiting for the owner: request id -> the request.
	approvals map[string]json.RawMessage
	turn      bool
	loading   bool // session/load replays the conversation, already in the store
	last      time.Time
}

type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

func newManager(st *store, p podRunner, workKey []byte, log *slog.Logger) *manager {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &manager{st: st, pods: p, workKey: workKey, log: log, now: time.Now, idle: 30 * time.Minute, acpPort: "8090",
		dial: func(ctx context.Context, addr string) (net.Conn, error) { return d.DialContext(ctx, "tcp", addr) },
		live: map[string]*live{}, subs: map[string]map[chan struct{}]struct{}{}, busy: map[string]bool{}}
}

// ---------- events and watchers ----------

func (m *manager) record(id string, v any) {
	b, ok := v.([]byte)
	if !ok {
		b, _ = json.Marshal(v)
	}
	if _, err := m.st.appendEvent(id, b); err != nil {
		m.log.Error("record", "session", id, "err", err)
		return
	}
	m.mu.Lock()
	for ch := range m.subs[id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	m.mu.Unlock()
}

func (m *manager) note(id, kind, text string) {
	m.record(id, msg{JSONRPC: "2.0", Method: "_sanctum/notice", Params: mustJSON(map[string]string{"kind": kind, "message": text})})
}

func (m *manager) subscribe(id string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	m.mu.Lock()
	if m.subs[id] == nil {
		m.subs[id] = map[chan struct{}]struct{}{}
	}
	m.subs[id][ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs[id], ch)
		m.mu.Unlock()
	}
}

// ---------- state for the pages ----------

type sessionState struct {
	Running   bool
	Starting  bool
	Turn      bool
	Approvals int
}

func (m *manager) state(id string) sessionState {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.live[id]
	if l == nil {
		return sessionState{Starting: m.busy[id]}
	}
	return sessionState{Running: true, Turn: l.turn, Approvals: len(l.approvals)}
}

// ---------- attaching ----------

var errBusy = errors.New("another session is in the middle of a turn or waiting for an approval; finish it first")

var errBuilding = errors.New("a build is running, and sessions wait for builds so they have the memory; nothing was sent. Try again when the build is done (a build takes up to an hour or so)")

// attach makes sure the session's pod runs and is connected, starting it if
// needed (and stopping another, idle one first).
func (m *manager) attach(ctx context.Context, id string) error {
	md, err := m.st.get(id)
	if err != nil {
		return err
	}
	if md.Ended {
		return errors.New("this session has ended")
	}
	m.mu.Lock()
	if l := m.live[id]; l != nil && !l.closed {
		m.mu.Unlock()
		return nil
	}
	if m.busy[id] {
		m.mu.Unlock()
		return errors.New("the session is starting; try again in a moment")
	}
	m.busy[id] = true
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.busy, id); m.mu.Unlock() }()

	if err := m.yieldToBuilds(ctx, id); err != nil {
		return err
	}
	if err := m.makeRoom(ctx, id); err != nil {
		return err
	}
	m.note(id, "starting", "starting the session's pod")
	ip, err := m.pods.ensure(ctx, id, md.Phase, md.ClientToken)
	if err != nil {
		m.note(id, "error", "the pod didn't start: "+err.Error())
		return err
	}
	var conn net.Conn
	for i := 0; ; i++ {
		conn, err = m.dial(ctx, net.JoinHostPort(ip, m.acpPort))
		if err == nil || i >= 10 || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("connecting to the session: %w", err)
	}
	l := &live{id: id, conn: conn, out: make(chan []byte, 256), replies: map[int]chan msg{},
		approvals: map[string]json.RawMessage{}, last: m.now()}
	go m.writer(l)
	go m.reader(l)
	if err := m.handshake(ctx, l, md); err != nil {
		m.disconnect(l)
		m.note(id, "error", "the session didn't start: "+err.Error())
		return err
	}
	m.mu.Lock()
	m.live[id] = l
	m.mu.Unlock()
	m.note(id, "ready", "connected")
	return nil
}

// makeRoom stops other running session pods, unless one is busy.
func (m *manager) makeRoom(ctx context.Context, id string) error {
	ids, err := m.pods.running(ctx)
	if err != nil {
		return err
	}
	for _, other := range ids {
		if other == id {
			continue
		}
		m.mu.Lock()
		l := m.live[other]
		busy := l != nil && (l.turn || len(l.approvals) > 0)
		m.mu.Unlock()
		if busy {
			return errBusy
		}
		if l != nil {
			m.disconnect(l)
		}
		m.note(other, "stopped", "stopped to make room for another session")
		if err := m.pods.stop(ctx, other); err != nil {
			return err
		}
	}
	return nil
}

// yieldToBuilds refuses to start a session's pod while a build step runs. A
// pod that runs already (the service restarted) is only reconnected. If the
// builds can't be read, the session starts: this is about memory, not access.
func (m *manager) yieldToBuilds(ctx context.Context, id string) error {
	ids, err := m.pods.running(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(ids, id) {
		return nil
	}
	b, err := m.pods.builds(ctx)
	if err != nil {
		m.log.Warn("reading the builder's pods; starting anyway", "err", err)
		return nil
	}
	if b.Active {
		return errBuilding
	}
	return nil
}

// makeRoomForBuild stops every session pod that isn't busy, when a build
// step's pod is waiting for a node.
func (m *manager) makeRoomForBuild(ctx context.Context) {
	b, err := m.pods.builds(ctx)
	if err != nil {
		m.log.Warn("reading the builder's pods", "err", err)
		return
	}
	if !b.Waiting {
		return
	}
	ids, err := m.pods.running(ctx)
	if err != nil {
		m.log.Error("listing session pods", "err", err)
		return
	}
	for _, id := range ids {
		m.mu.Lock()
		l := m.live[id]
		busy := m.busy[id] || (l != nil && (l.turn || len(l.approvals) > 0))
		m.mu.Unlock()
		if busy {
			continue
		}
		if l != nil {
			m.disconnect(l)
		}
		if err := m.pods.stop(ctx, id); err != nil {
			m.log.Error("stopping a session for a build", "session", id, "err", err)
			continue
		}
		m.log.Info("stopped a session for a build", "session", id)
		m.note(id, "stopped", "stopped to make room for a build waiting for memory; it starts again when you send a message after the build")
	}
}

func (m *manager) handshake(ctx context.Context, l *live, md *meta) error {
	tok, err := signWorkToken(m.workKey, workClaims{Session: md.ID, Project: md.Project, Item: md.Item,
		Profile: md.Phase, Exp: m.now().Add(12 * time.Hour).Unix()})
	if err != nil {
		return err
	}
	hello := map[string]string{"token": md.ClientToken, "workToken": tok}
	if webProfiles[md.Phase] {
		if len(m.webKey) == 0 {
			return errors.New("this service has no web-token key, so it can't start a " + md.Phase + " session")
		}
		wt, err := signWebToken(m.webKey, webClaims{Session: md.ID, Project: md.Project, Item: md.Item,
			Profile: md.Phase, Exp: m.now().Add(12 * time.Hour).Unix()})
		if err != nil {
			return err
		}
		hello["webToken"] = wt
	}
	if _, err := m.call(ctx, l, "_supervisor/hello", hello); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	if _, err := m.call(ctx, l, "initialize", map[string]any{"protocolVersion": 1,
		"clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": false, "writeTextFile": false}, "terminal": false},
		"clientInfo":         map[string]string{"name": "sanctum", "version": version}}); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if md.ACPSession == "" {
		res, err := m.call(ctx, l, "session/new", map[string]any{"cwd": "/data/work", "mcpServers": []any{}})
		if err != nil {
			return fmt.Errorf("session/new: %w", err)
		}
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(res, &r) != nil || r.SessionID == "" {
			return errors.New("session/new: no session id")
		}
		md.ACPSession = r.SessionID
		md.Activity = m.now()
		return m.st.save(md)
	}
	m.mu.Lock()
	l.loading = true
	m.mu.Unlock()
	_, err = m.call(ctx, l, "session/load", map[string]any{"sessionId": md.ACPSession, "cwd": "/data/work", "mcpServers": []any{}})
	m.mu.Lock()
	l.loading = false
	m.mu.Unlock()
	if err != nil {
		return fmt.Errorf("session/load: %w", err)
	}
	return nil
}

// call sends a request and waits for its answer.
func (m *manager) call(ctx context.Context, l *live, method string, params any) (json.RawMessage, error) {
	m.mu.Lock()
	l.nextID++
	id := l.nextID
	ch := make(chan msg, 1)
	l.replies[id] = ch
	m.sendLocked(l, msg{JSONRPC: "2.0", ID: json.RawMessage(strconv.Itoa(id)), Method: method, Params: mustJSON(params)})
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, errors.New("connection closed")
		}
		if r.Error != nil {
			var e struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(r.Error, &e)
			return nil, errors.New(e.Message)
		}
		return r.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *manager) sendLocked(l *live, v msg) {
	if l.closed {
		return
	}
	b, _ := json.Marshal(v)
	select {
	case l.out <- append(b, '\n'):
	default:
		m.log.Error("session queue full", "session", l.id)
	}
}

func (m *manager) writer(l *live) {
	w := bufio.NewWriter(l.conn)
	for b := range l.out {
		if _, err := w.Write(b); err != nil {
			break
		}
		if len(l.out) == 0 && w.Flush() != nil {
			break
		}
	}
	l.conn.Close()
}

func (m *manager) reader(l *live) {
	r := bufio.NewReaderSize(l.conn, 4<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 1 {
			m.incoming(l, line)
		}
		if err != nil {
			break
		}
	}
	m.disconnect(l)
}

func (m *manager) disconnect(l *live) {
	m.mu.Lock()
	if l.closed {
		m.mu.Unlock()
		return
	}
	l.closed = true
	close(l.out)
	for _, ch := range l.replies {
		close(ch)
	}
	l.replies = map[int]chan msg{}
	if m.live[l.id] == l {
		delete(m.live, l.id)
	}
	m.mu.Unlock()
	l.conn.Close()
	m.note(l.id, "disconnected", "the session's pod is not connected")
}

func (m *manager) incoming(l *live, line []byte) {
	var v msg
	if json.Unmarshal(line, &v) != nil {
		return
	}
	m.mu.Lock()
	l.last = m.now()
	if v.Method == "" && len(v.ID) > 0 { // an answer to one of ours
		id, _ := strconv.Atoi(string(v.ID))
		ch := l.replies[id]
		delete(l.replies, id)
		m.mu.Unlock()
		if ch != nil {
			ch <- v
		}
		return
	}
	switch v.Method {
	case "session/update":
		if l.loading { // the replay of what the store already holds
			m.mu.Unlock()
			return
		}
	case "session/request_permission":
		l.approvals[string(v.ID)] = line
	case "_supervisor/turn_ended":
		l.turn = false
	case "_supervisor/notice":
		var n struct {
			Kind string          `json:"kind"`
			ID   json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(v.Params, &n)
		if n.Kind == "permission-denied" { // timed out or refused by the supervisor
			delete(l.approvals, string(n.ID))
		}
	}
	m.mu.Unlock()
	m.record(l.id, line)
}

// ---------- what the owner does ----------

func (m *manager) prompt(ctx context.Context, id, user, text string, images []upload) error {
	if err := m.attach(ctx, id); err != nil {
		return err
	}
	md, err := m.st.get(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	l := m.live[id]
	if l == nil {
		m.mu.Unlock()
		return errors.New("the session is not connected")
	}
	if l.turn {
		m.mu.Unlock()
		return errors.New("a turn is already running")
	}
	l.turn = true
	l.last = m.now()
	l.nextID++
	rid := l.nextID
	ch := make(chan msg, 1)
	l.replies[rid] = ch
	blocks := []map[string]string{}
	if text != "" {
		blocks = append(blocks, map[string]string{"type": "text", "text": text})
	}
	names := []string{}
	for _, im := range images { // ACP image blocks: inline base64, never a URL (model-gate refuses those)
		blocks = append(blocks, map[string]string{"type": "image", "mimeType": im.MIME, "data": base64.StdEncoding.EncodeToString(im.Data)})
		names = append(names, im.Name)
	}
	m.sendLocked(l, msg{JSONRPC: "2.0", ID: json.RawMessage(strconv.Itoa(rid)), Method: "session/prompt",
		Params: mustJSON(map[string]any{"sessionId": md.ACPSession, "prompt": blocks})})
	m.mu.Unlock()
	// The transcript names the images; their bytes are files beside it.
	m.record(id, msg{JSONRPC: "2.0", Method: "_sanctum/prompt", Params: mustJSON(map[string]any{"user": user, "text": text, "images": names})})
	md.Activity = m.now()
	_ = m.st.save(md)
	go func() { // the answer comes when the turn ends
		r, ok := <-ch
		m.mu.Lock()
		l.turn = false
		m.mu.Unlock()
		if ok && r.Error != nil {
			var e struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(r.Error, &e)
			m.note(id, "error", "the prompt was refused: "+e.Message)
		}
	}()
	return nil
}

// answer passes the owner's choice on an approval to the supervisor.
func (m *manager) answer(id, user, reqID, option string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.live[id]
	if l == nil {
		return errors.New("the session is not connected; the approval will be asked again when it is")
	}
	raw, ok := l.approvals[reqID]
	if !ok {
		return errors.New("that approval is no longer waiting (answered, timed out or refused)")
	}
	var req struct {
		Params struct {
			Options []struct {
				OptionID string `json:"optionId"`
			} `json:"options"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &req)
	valid := false
	for _, o := range req.Params.Options {
		valid = valid || o.OptionID == option
	}
	if !valid {
		return errors.New("not one of the options offered")
	}
	delete(l.approvals, reqID)
	l.last = m.now()
	m.sendLocked(l, msg{JSONRPC: "2.0", ID: json.RawMessage(reqID),
		Result: mustJSON(map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": option}})})
	go m.record(id, msg{JSONRPC: "2.0", Method: "_sanctum/answer", Params: mustJSON(map[string]string{"user": user, "id": reqID, "option": option})})
	return nil
}

// cancel asks the supervisor to stop the running turn.
func (m *manager) cancel(id string) error {
	md, err := m.st.get(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.live[id]
	if l == nil {
		return errors.New("the session is not connected")
	}
	m.sendLocked(l, msg{JSONRPC: "2.0", Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": md.ACPSession})})
	return nil
}

// end stops the session for good: pod, volume and Secret go; the
// transcript stays until it expires.
func (m *manager) end(ctx context.Context, id, user string) error {
	md, err := m.st.get(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	l := m.live[id]
	m.mu.Unlock()
	if l != nil {
		m.disconnect(l)
	}
	if err := m.pods.remove(ctx, id); err != nil {
		return err
	}
	md.Ended = true
	md.Activity = m.now()
	if err := m.st.save(md); err != nil {
		return err
	}
	m.note(id, "ended", "session ended by "+user)
	return nil
}

// ---------- housekeeping ----------

// sweep stops idle session pods (at once if a build needs the room) and
// expires old transcripts.
func (m *manager) sweep(ctx context.Context, keep time.Duration) {
	m.makeRoomForBuild(ctx)
	m.mu.Lock()
	var idle []*live
	for _, l := range m.live {
		if !l.turn && len(l.approvals) == 0 && m.now().Sub(l.last) > m.idle {
			idle = append(idle, l)
		}
	}
	m.mu.Unlock()
	for _, l := range idle {
		m.disconnect(l)
		if err := m.pods.stop(ctx, l.id); err != nil {
			m.log.Error("stopping idle session", "session", l.id, "err", err)
			continue
		}
		m.note(l.id, "stopped", "stopped after "+m.idle.String()+" with nothing happening; it starts again when you send a message")
	}
	gone, err := m.st.expire(keep, m.now())
	if err != nil {
		m.log.Error("expire", "err", err)
	}
	for _, id := range gone {
		if err := m.pods.remove(ctx, id); err != nil {
			m.log.Error("removing an expired session", "session", id, "err", err)
		}
	}
}

// reconnect attaches to session pods that run already (after a restart of
// this service), so idle ones are stopped and approvals reach the owner.
func (m *manager) reconnect(ctx context.Context) {
	ids, err := m.pods.running(ctx)
	if err != nil {
		m.log.Error("listing session pods", "err", err)
		return
	}
	for _, id := range ids {
		if err := m.attach(ctx, id); err != nil {
			m.log.Error("reattaching", "session", id, "err", err)
		}
	}
}

// ---------- helpers ----------

func newID(now time.Time) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "s" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
