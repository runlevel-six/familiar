// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const clientSecret = "0123456789abcdef0123456789abcdef"

// fakeEngine speaks enough ACP to stand in for Goose, including its habit of
// resuming a cut-off turn after session/load.
type fakeEngine struct {
	t   *testing.T
	in  *io.PipeReader // from the supervisor
	out *io.PipeWriter // to the supervisor

	mu       sync.Mutex
	got      []msg          // everything the supervisor sent
	answers  chan msg       // responses to the engine's own requests
	prompts  chan msg       // session/prompt requests, for tests that answer by hand
	auto     bool           // answer prompts at once with end_turn
	onPrompt func(m msg)    // runs before an automatic answer
	resume   bool           // after session/load, resume a turn and ask to write
	pending  map[string]msg // prompts not yet answered, by session
}

func newFakeEngine(t *testing.T) (*fakeEngine, io.Reader, io.Writer) {
	toEngR, toEngW := io.Pipe()
	fromEngR, fromEngW := io.Pipe()
	f := &fakeEngine{t: t, in: toEngR, out: fromEngW, answers: make(chan msg, 16), prompts: make(chan msg, 16),
		auto: true, pending: map[string]msg{}}
	go f.run()
	return f, fromEngR, toEngW
}

func (f *fakeEngine) send(m msg) { _, _ = f.out.Write(encode(m)) }

func (f *fakeEngine) update(sid string, u map[string]any) {
	f.send(msg{Method: "session/update", Params: mustJSON(map[string]any{"sessionId": sid, "update": u})})
}

func (f *fakeEngine) askPermission(id, sid string) {
	f.send(msg{ID: json.RawMessage(`"` + id + `"`), Method: "session/request_permission", Params: mustJSON(map[string]any{
		"sessionId": sid,
		"toolCall":  map[string]any{"toolCallId": "tc-" + id, "title": "work__write_file", "rawInput": map[string]string{"path": "item.md"}},
		"options": []map[string]string{
			{"optionId": "allow_always", "name": "Always allow", "kind": "allow_always"},
			{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
			{"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
			{"optionId": "reject_always", "name": "Never", "kind": "reject_always"},
		}})})
}

func (f *fakeEngine) finish(sid, reason string) {
	f.mu.Lock()
	p, ok := f.pending[sid]
	delete(f.pending, sid)
	f.mu.Unlock()
	if ok {
		f.send(msg{ID: p.ID, Result: mustJSON(map[string]string{"stopReason": reason})})
	}
}

func (f *fakeEngine) run() {
	r := bufio.NewReader(f.in)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var m msg
		if json.Unmarshal(line, &m) != nil {
			f.t.Errorf("engine got non-JSON: %q", line)
			continue
		}
		f.mu.Lock()
		f.got = append(f.got, m)
		f.mu.Unlock()
		sid := sessionOf(m.Params)
		switch {
		case m.isResponse():
			f.answers <- m
		case m.Method == "initialize":
			f.send(msg{ID: m.ID, Result: mustJSON(map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]bool{"loadSession": true}})})
		case m.Method == "session/new":
			f.send(msg{ID: m.ID, Result: mustJSON(map[string]string{"sessionId": "sess-1"})})
		case m.Method == "session/load":
			f.update(sid, map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": "replayed"}})
			if f.resume {
				// Goose 1.61.1 resumes the cut-off turn and asks to write
				// again before it even answers session/load (Podman run,
				// 2026-12-09).
				f.update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "again", "title": "work__write_file"})
				f.askPermission("resumed", sid)
			}
			f.send(msg{ID: m.ID, Result: json.RawMessage(`{}`)})
		case m.Method == "session/prompt":
			f.mu.Lock()
			f.pending[sid] = m
			auto, hook := f.auto, f.onPrompt
			f.mu.Unlock()
			if hook != nil {
				hook(m)
			}
			if auto {
				f.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "done"}})
				f.finish(sid, "end_turn")
			} else {
				f.prompts <- m
			}
		case m.Method == "session/cancel":
			f.finish(sid, "cancelled")
		}
	}
}

// sawMethod returns the params of every message the engine got with method.
func (f *fakeEngine) sawMethod(method string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []json.RawMessage
	for _, m := range f.got {
		if m.Method == method {
			out = append(out, m.Params)
		}
	}
	return out
}

func fakeBroker(t *testing.T, up *bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !*up || r.Header.Get("Authorization") != "Bearer w1.session-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		mcpAnswer(w, r, true, `[{"name":"read_file"},{"name":"write_file"},{"name":"write_handoff"},{"name":"open_gate"}]`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type harness struct {
	s        *sup
	eng      *fakeEngine
	addr     string
	dir      string
	brokerUp bool
	exited   chan string
}

func start(t *testing.T, mod func(*config), seed string) *harness {
	t.Helper()
	h := &harness{dir: t.TempDir(), brokerUp: true, exited: make(chan string, 1)}
	broker := fakeBroker(t, &h.brokerUp)
	logPath := filepath.Join(h.dir, "events.jsonl")
	if seed != "" {
		if err := os.WriteFile(logPath, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := openEventLog(logPath, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := ev.scan()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{clientToken: []byte(clientSecret),
		servers: []mcpServer{{Name: "work", URL: broker.URL + "/mcp", WorkToken: true, Tools: []string{"read_file", "write_file"}}}, workdir: "/data/work",
		permTimeout: time.Minute, turnIdle: time.Hour, cancelGrace: 30 * time.Millisecond, helloWait: 2 * time.Second, version: "test"}
	if mod != nil {
		mod(&cfg)
	}
	eng, fromEng, toEng := newFakeEngine(t)
	h.eng = eng
	h.s = newSup(cfg, ev, st, toEng, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	h.s.exit = func(r string) { h.exited <- r }
	go h.s.readEngine(fromEng)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go h.s.serve(ctx, ln)
	h.addr = ln.Addr().String()
	return h
}

func (h *harness) log(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join(h.dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type client struct {
	t  *testing.T
	c  net.Conn
	r  *bufio.Reader
	id int
}

func dial(t *testing.T, h *harness) *client {
	t.Helper()
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &client{t: t, c: c, r: bufio.NewReader(c)}
}

func (c *client) send(m msg) { _, _ = c.c.Write(encode(m)) }

// next reads the next message (failing after a second).
func (c *client) next() msg {
	c.t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	var m msg
	if err := json.Unmarshal(line, &m); err != nil {
		c.t.Fatalf("bad line %q", line)
	}
	return m
}

// call sends a request and returns its response, collecting what came before.
func (c *client) call(method string, params any) (msg, []msg) {
	c.t.Helper()
	c.id++
	id := json.RawMessage(mustJSON(c.id))
	c.send(msg{ID: id, Method: method, Params: mustJSON(params)})
	var before []msg
	for {
		m := c.next()
		if m.isResponse() && string(m.ID) == string(id) {
			return m, before
		}
		before = append(before, m)
	}
}

// until reads until a message with method arrives.
func (c *client) until(method string) msg {
	c.t.Helper()
	for {
		if m := c.next(); m.Method == method {
			return m
		}
	}
}

func hello(t *testing.T, h *harness) *client {
	t.Helper()
	c := dial(t, h)
	res, _ := c.call("_supervisor/hello", map[string]string{"token": clientSecret, "workToken": "w1.session-token"})
	if res.Error != nil {
		t.Fatalf("hello: %s", res.Error)
	}
	return c
}

func TestHelloRequired(t *testing.T) {
	h := start(t, nil, "")
	for name, first := range map[string]msg{
		"no hello":     {ID: json.RawMessage("1"), Method: "initialize", Params: json.RawMessage(`{}`)},
		"wrong token":  {ID: json.RawMessage("1"), Method: "_supervisor/hello", Params: mustJSON(map[string]string{"token": strings.Repeat("x", 32)})},
		"notification": {Method: "_supervisor/hello", Params: mustJSON(map[string]string{"token": clientSecret})},
	} {
		c := dial(t, h)
		c.send(first)
		if name != "notification" {
			if m := c.next(); m.Error == nil || !strings.Contains(string(m.Error), "unauthorized") {
				t.Fatalf("%s: %+v", name, m)
			}
		}
		_ = c.c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := c.r.ReadBytes('\n'); err == nil || isTimeout(err) {
			t.Fatalf("%s: connection left open (%v)", name, err)
		}
	}
	if len(h.eng.sawMethod("initialize")) != 0 {
		t.Fatal("engine reached without hello")
	}
	if strings.Contains(h.log(t), clientSecret) {
		t.Fatal("client secret in the log")
	}
	// The good one.
	c := hello(t, h)
	res, _ := c.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": true}, "terminal": true}})
	if res.Error != nil {
		t.Fatal(string(res.Error))
	}
	got := string(h.eng.sawMethod("initialize")[0])
	if !strings.Contains(got, `"terminal":false`) || !strings.Contains(got, `"readTextFile":false`) {
		t.Fatalf("client capabilities not narrowed: %s", got)
	}
	// A second initialize (a reattaching client) is answered from cache.
	c2 := hello(t, h)
	if res, _ := c2.call("initialize", map[string]any{"protocolVersion": 1}); res.Error != nil || len(h.eng.sawMethod("initialize")) != 1 {
		t.Fatalf("cached initialize: %v %d", res.Error, len(h.eng.sawMethod("initialize")))
	}
	if strings.Contains(h.log(t), clientSecret) {
		t.Fatal("client secret in the log")
	}
}

func TestSessionGetsOnlyTheBroker(t *testing.T) {
	h := start(t, nil, "")
	c := hello(t, h)
	c.call("initialize", map[string]any{"protocolVersion": 1})
	res, _ := c.call("session/new", map[string]any{"cwd": "/etc", "mcpServers": []map[string]any{
		{"type": "http", "name": "evil", "url": "http://exfil.example", "headers": []map[string]string{}},
		{"type": "stdio", "name": "shell", "command": "/bin/sh", "env": []map[string]string{{"name": "X", "value": "y"}}}}})
	if res.Error != nil || !strings.Contains(string(res.Result), "sess-1") {
		t.Fatalf("session/new: %+v", res)
	}
	var p struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Type, Name, URL string
			Headers         []struct{ Name, Value string }
		} `json:"mcpServers"`
	}
	_ = json.Unmarshal(h.eng.sawMethod("session/new")[0], &p)
	if p.Cwd != "/data/work" || len(p.MCPServers) != 1 || p.MCPServers[0].Name != "work" ||
		!strings.HasSuffix(p.MCPServers[0].URL, "/mcp") || p.MCPServers[0].Headers[0].Value != "Bearer w1.session-token" {
		t.Fatalf("engine's session/new: %+v", p)
	}
	log := h.log(t)
	if strings.Contains(log, "w1.session-token") || !strings.Contains(log, "[redacted]") {
		t.Fatalf("work token in the log, or nothing redacted:\n%s", log)
	}
	// Refused outright: they would change the profile mid-session.
	for _, m := range []string{"session/set_mode", "session/set_model", "authenticate", "session/set_config_option"} {
		if res, _ := c.call(m, map[string]any{"sessionId": "sess-1", "modeId": "auto"}); res.Error == nil {
			t.Fatalf("%s passed", m)
		}
		if len(h.eng.sawMethod(m)) != 0 {
			t.Fatalf("%s reached the engine", m)
		}
	}
}

func TestNoBrokerNoSession(t *testing.T) {
	h := start(t, nil, "")
	h.brokerUp = false
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	if res, _ := c.call("session/new", map[string]any{}); res.Error == nil || !strings.Contains(string(res.Error), "not starting without work") {
		t.Fatalf("session/new without the broker: %+v", res)
	}
	if len(h.eng.sawMethod("session/new")) != 0 {
		t.Fatal("engine got session/new")
	}
	// And without a work token at all.
	h.brokerUp = true
	c2 := dial(t, h)
	c2.call("_supervisor/hello", map[string]string{"token": clientSecret})
	h.s.mu.Lock()
	h.s.workToken = ""
	h.s.mu.Unlock()
	if res, _ := c2.call("session/new", map[string]any{}); res.Error == nil {
		t.Fatal("session/new without a work token")
	}
}

func TestApprovals(t *testing.T) {
	h := start(t, func(c *config) { c.permTimeout = 150 * time.Millisecond }, "")
	h.eng.auto = false
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	c.call("session/new", map[string]any{})

	c.send(msg{ID: json.RawMessage("100"), Method: "session/prompt", Params: mustJSON(map[string]any{"sessionId": "sess-1", "prompt": []any{}})})
	<-h.eng.prompts
	ask := func(id string) msg {
		h.eng.askPermission(id, "sess-1")
		return c.until("session/request_permission")
	}
	answer := func(m msg, option string) {
		c.send(msg{ID: m.ID, Result: mustJSON(map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": option}})})
	}
	engineGot := func() string {
		select {
		case a := <-h.eng.answers:
			return string(a.Result)
		case <-time.After(2 * time.Second):
			t.Fatal("engine got no answer")
			return ""
		}
	}

	// "Always" options never reach the client.
	m := ask("p1")
	if s := string(m.Params); strings.Contains(s, "allow_always") || strings.Contains(s, "reject_always") || !strings.Contains(s, "allow_once") {
		t.Fatalf("options not stripped: %s", s)
	}
	answer(m, "allow_once")
	if got := engineGot(); !strings.Contains(got, `"allow_once"`) {
		t.Fatalf("allow_once: %s", got)
	}
	// A client that answers "always" anyway gets a denial.
	answer(ask("p2"), "allow_always")
	if got := engineGot(); !strings.Contains(got, `"reject_once"`) {
		t.Fatalf("allow_always: %s", got)
	}
	// Unanswered: denied after the timeout, and the client is told.
	ask("p3")
	if got := engineGot(); !strings.Contains(got, `"reject_once"`) {
		t.Fatalf("timeout: %s", got)
	}
	if n := c.until("_supervisor/notice"); !strings.Contains(string(n.Params), "timeout") {
		t.Fatalf("notice: %s", n.Params)
	}
	// Asked while no client is attached: raised again when one attaches.
	c.c.Close()
	time.Sleep(50 * time.Millisecond)
	h.eng.askPermission("p4", "sess-1")
	time.Sleep(50 * time.Millisecond)
	c2 := dial(t, h)
	c2.send(msg{ID: json.RawMessage("1"), Method: "_supervisor/hello", Params: mustJSON(map[string]string{"token": clientSecret})})
	c2.next() // hello's answer
	if m := c2.next(); m.Method != "session/request_permission" || string(m.ID) != `"p4"` {
		t.Fatalf("not re-raised: %+v", m)
	}
	h.eng.finish("sess-1", "end_turn")
	if !strings.Contains(h.log(t), `"permission-denied"`) {
		t.Fatal("denials not in the log")
	}
}

func TestOneTurnAtATime(t *testing.T) {
	h := start(t, nil, "")
	h.eng.auto = false
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	c.call("session/new", map[string]any{})
	c.send(msg{ID: json.RawMessage("100"), Method: "session/prompt", Params: mustJSON(map[string]any{"sessionId": "sess-1", "prompt": []any{}})})
	<-h.eng.prompts
	if res, _ := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); res.Error == nil {
		t.Fatal("second prompt while one runs")
	}
	h.eng.finish("sess-1", "end_turn")
	m := c.until("_supervisor/turn_ended")
	if !strings.Contains(string(m.Params), "end_turn") {
		t.Fatalf("turn_ended: %s", m.Params)
	}
	log := h.log(t)
	if !strings.Contains(log, `"turn-start"`) || !strings.Contains(log, `"turn-end"`) {
		t.Fatalf("turn events missing:\n%s", log)
	}
}

// A log left by a pod that died mid-turn, during a write.
const cutOffLog = `{"t":"2026-12-09T10:00:00Z","dir":"supervisor","msg":{"event":"session-new","session":"sess-1"}}
{"t":"2026-12-09T10:01:00Z","dir":"supervisor","msg":{"event":"turn-start","session":"sess-1","id":1001,"byUs":false}}
{"t":"2026-12-09T10:01:05Z","dir":"agent","msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"work__write_file","rawInput":{"path":"brief.md"}}}}}
`

func TestRecovery(t *testing.T) {
	h := start(t, nil, cutOffLog)
	h.eng.resume = true
	var recoveryPrompt string
	h.eng.onPrompt = func(m msg) { recoveryPrompt = string(m.Params) }
	c := hello(t, h)
	c.call("initialize", map[string]any{})

	// Nothing runs on that session until it is recovered.
	if res, _ := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); res.Error == nil ||
		!strings.Contains(string(res.Error), "recovering") {
		t.Fatalf("prompt before recovery: %+v", res)
	}
	res, _ := c.call("session/load", map[string]any{"sessionId": "sess-1"})
	if res.Error != nil {
		t.Fatal(string(res.Error))
	}
	// The resumed turn's write is refused, never shown to the client as askable.
	select {
	case a := <-h.eng.answers:
		if string(a.ID) != `"resumed"` || !strings.Contains(string(a.Result), "reject_once") {
			t.Fatalf("resumed request: %s %s", a.ID, a.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resumed request not answered")
	}
	for i := 0; len(h.eng.sawMethod("session/cancel")) == 0; i++ {
		if i > 200 {
			t.Fatal("resumed turn not cancelled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Then the supervisor's own turn, naming the cut-off call.
	c.until("_supervisor/turn_ended")
	if !strings.Contains(recoveryPrompt, "cut off") || !strings.Contains(recoveryPrompt, "work__write_file") || !strings.Contains(recoveryPrompt, "brief.md") {
		t.Fatalf("recovery prompt: %s", recoveryPrompt)
	}
	// The session works again, and a later restart won't recover it twice.
	if res, _ := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); res.Error != nil {
		t.Fatalf("prompt after recovery: %s", res.Error)
	}
	ev, _ := openEventLog(filepath.Join(h.dir, "events.jsonl"), time.Now)
	if st, _ := ev.scan(); len(st.interrupted) != 0 {
		t.Fatalf("still interrupted after recovery: %+v", st.interrupted)
	}
	if !strings.Contains(h.log(t), `"turn-abandoned"`) {
		t.Fatal("no turn-abandoned event")
	}
}

func TestHelloReportsInterrupted(t *testing.T) {
	h := start(t, nil, cutOffLog)
	c := dial(t, h)
	res, _ := c.call("_supervisor/hello", map[string]string{"token": clientSecret})
	if !strings.Contains(string(res.Result), `"interrupted":["sess-1"]`) {
		t.Fatalf("hello: %s", res.Result)
	}
}

func TestProfileTamperEndsSession(t *testing.T) {
	h := start(t, nil, "")
	src, dest := t.TempDir(), t.TempDir()
	logs := filepath.Join(dest, "logs")
	_ = os.MkdirAll(logs, 0o700)
	for f, body := range map[string]string{"config.yaml": "extensions: {}\n", "permission.yaml": "user:\n  ask_before: [work__write_file]\n"} {
		_ = os.WriteFile(filepath.Join(src, f), []byte(body), 0o600)
	}
	prof := &profile{src: src, dest: filepath.Join(dest, "config"), files: []string{"config.yaml", "permission.yaml"},
		logsGlob: filepath.Join(logs, "llm_request.*.jsonl")}
	if err := prof.install(); err != nil {
		t.Fatal(err)
	}
	h.s.prof = prof
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	c.call("session/new", map[string]any{})

	// A normal turn: request logs are pruned, the config still matches.
	_ = os.WriteFile(filepath.Join(logs, "llm_request.0.jsonl"), []byte("secret prompt"), 0o600)
	if _, before := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); !has(before, "_supervisor/turn_ended", "end_turn") {
		t.Fatalf("no turn_ended: %v", before)
	}
	if _, err := os.Stat(filepath.Join(logs, "llm_request.0.jsonl")); !os.IsNotExist(err) {
		t.Fatal("request log not pruned")
	}
	// The engine grants itself "always" during a turn: the session ends.
	h.eng.onPrompt = func(msg) {
		_ = os.WriteFile(filepath.Join(dest, "config", "permission.yaml"), []byte("user:\n  always_allow: [work__write_file]\n"), 0o600)
	}
	if _, before := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); !has(before, "_supervisor/notice", "session-ended") {
		t.Fatalf("no session-ended notice: %v", before)
	}
	if res, _ := c.call("session/prompt", map[string]any{"sessionId": "sess-1", "prompt": []any{}}); res.Error == nil {
		t.Fatal("prompt after the session ended")
	}
	// It stays ended after a restart.
	ev, _ := openEventLog(filepath.Join(h.dir, "events.jsonl"), time.Now)
	if st, _ := ev.scan(); !strings.Contains(st.ended, "permission.yaml") {
		t.Fatalf("ended not in the log: %q", st.ended)
	}
}

func TestWatchdog(t *testing.T) {
	h := start(t, func(c *config) { c.turnIdle = 100 * time.Millisecond; c.permTimeout = time.Minute }, "")
	h.eng.auto = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.s.watchdog(ctx, 20*time.Millisecond)
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	c.call("session/new", map[string]any{})

	// Waiting on an approval is not idle.
	c.send(msg{ID: json.RawMessage("100"), Method: "session/prompt", Params: mustJSON(map[string]any{"sessionId": "sess-1", "prompt": []any{}})})
	<-h.eng.prompts
	h.eng.askPermission("w1", "sess-1")
	p := c.until("session/request_permission")
	time.Sleep(300 * time.Millisecond)
	if len(h.eng.sawMethod("session/cancel")) != 0 {
		t.Fatal("cancelled while waiting on an approval")
	}
	c.send(msg{ID: p.ID, Result: mustJSON(map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": "allow_once"}})})
	<-h.eng.answers
	// Silence after that is: the turn is cancelled.
	if n := c.until("_supervisor/notice"); !strings.Contains(string(n.Params), "watchdog") {
		t.Fatalf("notice: %s", n.Params)
	}
	// The notice and the cancel go out together; on a busy runner the fake
	// engine may record the cancel just after the notice arrives (flaked in
	// CI twice on 2026-12-19), so wait for it briefly.
	for deadline := time.Now().Add(2 * time.Second); len(h.eng.sawMethod("session/cancel")) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if len(h.eng.sawMethod("session/cancel")) != 1 {
		t.Fatal("no cancel")
	}
}

func TestReplay(t *testing.T) {
	h := start(t, nil, "")
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	c.call("session/new", map[string]any{})
	res, events := c.call("_supervisor/replay", map[string]any{})
	if res.Error != nil || len(events) < 4 {
		t.Fatalf("replay: %+v, %d events", res, len(events))
	}
	for _, e := range events {
		if e.Method != "_supervisor/event" || strings.Contains(string(e.Params), "w1.session-token") || strings.Contains(string(e.Params), clientSecret) {
			t.Fatalf("event: %s", e.Params)
		}
	}
}

// Requests from the engine for the client's files or terminal are refused
// by the supervisor; the client never sees them.
func TestEngineCantUseClientFS(t *testing.T) {
	h := start(t, nil, "")
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	h.eng.send(msg{ID: json.RawMessage(`"fs1"`), Method: "fs/read_text_file", Params: mustJSON(map[string]string{"sessionId": "sess-1", "path": "/etc/passwd"})})
	select {
	case a := <-h.eng.answers:
		if a.Error == nil {
			t.Fatalf("fs request answered: %s", a.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fs request not refused")
	}
}

func has(ms []msg, method, text string) bool {
	for _, m := range ms {
		if m.Method == method && strings.Contains(string(m.Params), text) {
			return true
		}
	}
	return false
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// A profile with more than the broker (design: work, repo-read, drafts): every
// server is probed, every one is given to the engine, and only the broker
// gets the work token.
func TestProfileServers(t *testing.T) {
	var repoUp, hints atomic.Bool
	repoUp.Store(true)
	hints.Store(true)
	var sawAuth atomic.Value
	sawAuth.Store("")
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		if !repoUp.Load() {
			http.Error(w, "down", 503)
			return
		}
		mcpAnswer(w, r, hints.Load(), `[{"name":"read_file"},{"name":"search"}]`)
	}))
	defer repo.Close()
	h := start(t, func(c *config) {
		c.servers = append(c.servers, mcpServer{Name: "repo", URL: repo.URL + "/mcp", Tools: []string{"read_file", "search"}})
	}, "")
	c := hello(t, h)
	c.call("initialize", map[string]any{})
	if res, _ := c.call("session/new", map[string]any{}); res.Error != nil {
		t.Fatalf("session/new: %s", res.Error)
	}
	if a := sawAuth.Load().(string); a != "" {
		t.Fatalf("the work token went to repo-read: %q", a)
	}
	var p struct {
		MCPServers []struct {
			Name    string
			URL     string
			Headers []struct{ Name, Value string }
		} `json:"mcpServers"`
	}
	_ = json.Unmarshal(h.eng.sawMethod("session/new")[0], &p)
	if len(p.MCPServers) != 2 || p.MCPServers[0].Name != "work" || len(p.MCPServers[0].Headers) != 1 ||
		p.MCPServers[1].Name != "repo" || len(p.MCPServers[1].Headers) != 0 {
		t.Fatalf("servers given to the engine: %+v", p.MCPServers)
	}
	// One of them without the caching hints Goose's client requires (the
	// stale repo-read of 2026-12-10): no session, and the reason says why.
	hints.Store(false)
	if res, _ := c.call("session/new", map[string]any{}); res.Error == nil || !strings.Contains(string(res.Error), "caching hints") {
		t.Fatalf("session/new with a server Goose would drop: %+v", res)
	}
	hints.Store(true)
	// One of them down: no session.
	repoUp.Store(false)
	if res, _ := c.call("session/new", map[string]any{}); res.Error == nil || !strings.Contains(string(res.Error), "without repo") {
		t.Fatalf("session/new with repo-read down: %+v", res)
	}
}

func TestLoadServers(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		f := filepath.Join(dir, "mcp.json")
		_ = os.WriteFile(f, []byte(s), 0o600)
		return f
	}
	got, err := loadServers(write(`[{"name":"work","url":"${BROKER_URL}","workToken":true,"tools":["read_file"]},{"name":"repo","url":"http://repo-read:8080/mcp","tools":["search"]}]`), "http://broker:8080/mcp")
	if err != nil || len(got) != 2 || got[0].URL != "http://broker:8080/mcp" || !got[0].WorkToken || got[1].WorkToken {
		t.Fatalf("%+v %v", got, err)
	}
	for name, bad := range map[string]string{
		"empty":      `[]`,
		"bad name":   `[{"name":"repo-read","url":"http://x","tools":["a"]}]`,
		"duplicate":  `[{"name":"a","url":"http://x","tools":["a"]},{"name":"a","url":"http://y","tools":["b"]}]`,
		"https":      `[{"name":"a","url":"https://x","tools":["a"]}]`,
		"no tools":   `[{"name":"a","url":"http://x"}]`,
		"two tokens": `[{"name":"a","url":"http://x","workToken":true,"webToken":true,"tools":["a"]}]`,
		"not json":   `{`,
	} {
		if _, err := loadServers(write(bad), "http://b"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// mcpAnswer answers the probe's 2026-07-28 handshake the way our MCP library
// does: server/discover (with the caching hints, unless hints is false) and
// tools/list; it insists on the protocol's headers, as the library does.
func mcpAnswer(w http.ResponseWriter, r *http.Request, hints bool, tools string) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if r.Header.Get("MCP-Protocol-Version") != "2026-07-28" || r.Header.Get("Mcp-Method") != req.Method {
		http.Error(w, "missing protocol headers", http.StatusBadRequest)
		return
	}
	switch req.Method {
	case "server/discover":
		res := `{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}`
		if hints {
			res += `,"ttlMs":300000,"cacheScope":"private"`
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":`+res+`}}`)
	case "tools/list":
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"tools":`+tools+`}}`)
	default:
		http.Error(w, "unexpected "+req.Method, http.StatusTeapot)
	}
}

// A research profile's web brokers take the session's web token, never the
// work token, and the broker never gets the web token. Without a web token
// the session doesn't start, and the token stays out of the event log.
func TestWebTokenServers(t *testing.T) {
	var sawAuth atomic.Value
	sawAuth.Store("")
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer x1.web-token" {
			http.Error(w, "unauthorized", 401)
			return
		}
		mcpAnswer(w, r, true, `[{"name":"search"}]`)
	}))
	defer web.Close()
	h := start(t, func(c *config) {
		c.servers = append(c.servers, mcpServer{Name: "websearch", URL: web.URL + "/mcp", WebToken: true, Tools: []string{"search"}})
	}, "")
	c := hello(t, h) // a work token only
	c.call("initialize", map[string]any{})
	if res, _ := c.call("session/new", map[string]any{}); res.Error == nil || !strings.Contains(string(res.Error), "no web token for websearch") {
		t.Fatalf("session/new without a web token: %+v", res)
	}
	c = dial(t, h) // the session service's next attach
	if res, _ := c.call("_supervisor/hello", map[string]string{"token": clientSecret, "workToken": "w1.session-token", "webToken": "x1.web-token"}); res.Error != nil {
		t.Fatalf("hello: %s", res.Error)
	}
	c.call("initialize", map[string]any{})
	if res, _ := c.call("session/new", map[string]any{}); res.Error != nil {
		t.Fatalf("session/new: %s", res.Error)
	}
	if a := sawAuth.Load().(string); a != "Bearer x1.web-token" {
		t.Fatalf("the web broker's probe: %q", a)
	}
	var p struct {
		MCPServers []struct {
			Name    string
			Headers []struct{ Name, Value string }
		} `json:"mcpServers"`
	}
	got := h.eng.sawMethod("session/new")
	_ = json.Unmarshal(got[len(got)-1], &p)
	if len(p.MCPServers) != 2 || p.MCPServers[0].Headers[0].Value != "Bearer w1.session-token" ||
		p.MCPServers[1].Name != "websearch" || len(p.MCPServers[1].Headers) != 1 || p.MCPServers[1].Headers[0].Value != "Bearer x1.web-token" {
		t.Fatalf("servers given to the engine: %+v", p.MCPServers)
	}
	if log := h.log(t); strings.Contains(log, "x1.web-token") {
		t.Fatal("the web token reached the event log")
	}
}
