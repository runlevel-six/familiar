// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The token made by tools/internal/worktoken (the broker's verifier) for
// these claims and key: signing here must give exactly the same bytes.
func TestWorkTokenMatchesBroker(t *testing.T) {
	const want = "w1.eyJzZXNzaW9uIjoiczIwMjYxMjA5LXZlY3RvciIsInByb2plY3QiOiJzdG9ybWtlZXAtdXBrZWVwIiwiaXRlbSI6IjIwMjYtMTItMDktZmlyc3QiLCJwcm9maWxlIjoicGxhbiIsImV4cCI6MjAwMDAwMDAwMH0.edaq4On6oO7sCad-wqAEvyzQw1roOSxHhvsmjxbs5yY"
	got, err := signWorkToken([]byte(strings.Repeat("k", 32)), workClaims{Session: "s20261209-vector", Project: "stormkeep-upkeep",
		Item: "2026-12-09-first", Profile: "plan", Exp: 2000000000})
	if err != nil || got != want {
		t.Fatalf("token differs from the broker's:\n got %s\nwant %s", got, want)
	}
}

// ---------- fakes ----------

// fakeSup is a session pod's supervisor, as far as the service can tell.
type fakeSup struct {
	t        *testing.T
	ln       net.Listener
	mu       sync.Mutex
	got      []msg
	hellos   []map[string]string
	conn     net.Conn
	answers  chan msg // what the service answered, for the test
	release  chan msg // ends the running turn
	sessions int
}

func newFakeSup(t *testing.T) *fakeSup {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSup{t: t, ln: ln, answers: make(chan msg, 8), release: make(chan msg, 8)}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conn = c
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSup) send(m msg) {
	m.JSONRPC = "2.0"
	b, _ := json.Marshal(m)
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	_, _ = c.Write(append(b, '\n'))
}

func (f *fakeSup) update(sid, text string) {
	f.send(msg{Method: "session/update", Params: mustJSON(map[string]any{"sessionId": sid,
		"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": text}}})})
}

func (f *fakeSup) serve(c net.Conn) {
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var m msg
		_ = json.Unmarshal(line, &m)
		f.mu.Lock()
		f.got = append(f.got, m)
		f.mu.Unlock()
		reply := func(res any) { f.send(msg{ID: m.ID, Result: mustJSON(res)}) }
		switch m.Method {
		case "_supervisor/hello":
			var p map[string]string
			_ = json.Unmarshal(m.Params, &p)
			f.mu.Lock()
			f.hellos = append(f.hellos, p)
			f.mu.Unlock()
			reply(map[string]any{"supervisor": "fake"})
		case "initialize":
			reply(map[string]any{"protocolVersion": 1})
		case "session/new":
			f.mu.Lock()
			f.sessions++
			n := f.sessions
			f.mu.Unlock()
			reply(map[string]string{"sessionId": fmt.Sprintf("acp-%d", n)})
		case "session/load":
			f.update("acp-1", "REPLAYED") // the conversation again: must not be stored twice
			reply(map[string]any{})
		case "session/prompt":
			sid := sessionOf(m.Params)
			f.update(sid, "Thinking. ")
			f.send(msg{ID: json.RawMessage(`"perm-1"`), Method: "session/request_permission", Params: mustJSON(map[string]any{
				"sessionId": sid, "toolCall": map[string]any{"title": "work: write file", "rawInput": map[string]string{"path": "item.md", "content": "# Item"}},
				"options": []map[string]string{{"optionId": "allow_once", "kind": "allow_once"}, {"optionId": "reject_once", "kind": "reject_once"}}})})
			go func(id json.RawMessage) { // the turn ends once the approval is answered
				<-f.release
				f.update(sid, "Done.")
				f.send(msg{Method: "_supervisor/turn_ended", Params: mustJSON(map[string]string{"sessionId": sid, "stopReason": "end_turn"})})
				f.send(msg{ID: id, Result: mustJSON(map[string]string{"stopReason": "end_turn"})})
			}(m.ID)
		case "":
			f.answers <- m
			f.release <- m
		}
	}
}

func sessionOf(params json.RawMessage) string {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(params, &p)
	return p.SessionID
}

type fakePods struct {
	profiles map[string]string // session -> the profile its pod was made for
	mu       sync.Mutex
	addr     string
	up       map[string]bool
	started  []string
	stopped  []string
	removed  []string
	build    buildState
}

func (p *fakePods) ensure(_ context.Context, id, profile, tok string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.profiles == nil {
		p.profiles = map[string]string{}
	}
	p.profiles[id] = profile
	if tok == "" {
		return "", fmt.Errorf("no client token")
	}
	p.up[id] = true
	p.started = append(p.started, id)
	host, _, _ := net.SplitHostPort(p.addr)
	return host, nil
}
func (p *fakePods) stop(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.up, id)
	p.stopped = append(p.stopped, id)
	return nil
}
func (p *fakePods) remove(ctx context.Context, id string) error {
	_ = p.stop(ctx, id)
	p.mu.Lock()
	p.removed = append(p.removed, id)
	p.mu.Unlock()
	return nil
}
func (p *fakePods) builds(context.Context) (buildState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.build, nil
}
func (p *fakePods) running(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for id := range p.up {
		ids = append(ids, id)
	}
	return ids, nil
}

type fakeGitea struct {
	mu     sync.Mutex
	branch string
	head   string
	merged []map[string]any
	// addToMain: files made on sanctum/ branches, their PRs and merges.
	created      map[string]map[string]any // path -> the create request
	pulls        []map[string]any
	merges       []map[string]any
	reportCommit string
}

func (g *fakeGitea) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	const repo = "/api/v1/repos/work/stormkeep-upkeep"
	switch p := strings.TrimPrefix(r.URL.Path, repo); {
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/contents/"):
		path := strings.TrimPrefix(p, "/contents/")
		if g.created == nil {
			g.created = map[string]map[string]any{}
		}
		if _, ok := g.created[path]; ok {
			http.Error(w, "exists", http.StatusUnprocessableEntity)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.created[path] = in
		fmt.Fprintf(w, `{"commit":{"sha":"c%03d"}}`, len(g.created))
		return
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/contents/") && g.created[strings.TrimSuffix(strings.TrimPrefix(p, "/contents/"), "?ref=main")] != nil:
		_, _ = io.WriteString(w, `{"type":"file"}`)
		return
	case r.Method == http.MethodPost && p == "/pulls":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.pulls = append(g.pulls, in)
		fmt.Fprintf(w, `{"number":%d}`, 100+len(g.pulls))
		return
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/pulls/1") && strings.HasSuffix(p, "/merge"):
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["pr"] = p
		g.merges = append(g.merges, in)
		return
	case p == "/commits":
		if r.URL.Query().Get("path") == "items/2026-12-09-docs/research/report.md" {
			fmt.Fprintf(w, `[{"sha":%q}]`, g.reportCommit)
			return
		}
		_, _ = io.WriteString(w, `[]`)
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/contents/items/2026-12-09-docs"):
		_, _ = io.WriteString(w, `[{"name":"item.md","path":"x","type":"file","size":10},{"name":"design","path":"x","type":"dir"}]`)
	case strings.HasSuffix(r.URL.Path, "/contents/items/2026-12-09-docs/design"):
		_, _ = io.WriteString(w, `[{"name":"sun.md","path":"x","type":"file","size":20}]`)
	case strings.HasSuffix(r.URL.Path, "/raw/items/2026-12-09-docs/research/report.md"):
		_, _ = io.WriteString(w, "# Report\n\nSource: https://docs.cilium.io/\n")
	case strings.HasSuffix(r.URL.Path, "/raw/items/2026-12-09-docs/design/sun.md"):
		_, _ = io.WriteString(w, "# Sun\n\n<script>alert(1)</script>\n")
	case strings.Contains(r.URL.Path, "/contents/items/") && strings.Contains(r.URL.Path, "/promoted/"):
		http.NotFound(w, r)
	case strings.Contains(r.URL.Path, "/raw/"):
		http.NotFound(w, r)
	case strings.HasSuffix(r.URL.Path, "/contents/items/2026-12-09-newer/item.md"):
		_, _ = io.WriteString(w, `{"type":"file","name":"item.md"}`)
	case strings.HasSuffix(r.URL.Path, "/contents/items/2026-12-09-newer/brief.md"):
		_, _ = io.WriteString(w, `{"type":"file","name":"brief.md"}`)
	case strings.Contains(r.URL.Path, "/contents/items/") && (strings.HasSuffix(r.URL.Path, "/item.md") || strings.HasSuffix(r.URL.Path, "/brief.md")):
		http.NotFound(w, r)
	case strings.HasSuffix(r.URL.Path, "/contents/items"):
		_, _ = io.WriteString(w, `[{"name":"2026-12-01-older","type":"dir"},{"name":"2026-12-09-newer","type":"dir"},{"name":"README.md","type":"file"}]`)
	case strings.HasSuffix(r.URL.Path, "/pulls") && r.Method == http.MethodGet:
		state := "open"
		if len(g.merged) > 0 {
			state = "closed"
		}
		fmt.Fprintf(w, `[{"number":7,"title":"item: plan","body":"Summary <script>x</script>","state":%q,"merged":%v,"html_url":"https://git.test/7","head":{"ref":"session/%s","sha":%q}}]`,
			state, len(g.merged) > 0, g.branch, g.head)
	case strings.HasSuffix(r.URL.Path, "/pulls/7.diff"):
		_, _ = io.WriteString(w, "diff --git a/items/x/item.md b/items/x/item.md\n+++ b/items/x/item.md\n@@ -0,0 +1 @@\n+<b>hello</b>\n")
	case strings.HasSuffix(r.URL.Path, "/pulls/7/merge"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.merged = append(g.merged, body)
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
	}
}

// ---------- harness ----------

type harness struct {
	t   *testing.T
	m   *manager
	wb  *web
	srv *httptest.Server
	sup *fakeSup
	pod *fakePods
	git *fakeGitea
}

func start(t *testing.T) *harness {
	t.Helper()
	sup := newFakeSup(t)
	st, err := newStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pod := &fakePods{addr: sup.ln.Addr().String(), up: map[string]bool{}}
	m := newManager(st, pod, []byte(strings.Repeat("k", 32)), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	_, port, _ := net.SplitHostPort(sup.ln.Addr().String())
	m.acpPort = port
	git := &fakeGitea{head: "abc123"}
	gs := httptest.NewServer(git)
	t.Cleanup(gs.Close)
	tmpl := template.Must(template.ParseFS(assets, "templates/*.html"))
	wb := &web{m: m, g: &gitea{base: gs.URL, org: "work", token: "t", http: gs.Client()}, owner: "jason",
		origin: "https://sanctum.test", csrfKey: []byte("key"), projects: []string{"stormkeep-upkeep"},
		log: m.log, tmpl: tmpl, keep: 90 * 24 * time.Hour}
	srv := httptest.NewServer(wb.handler())
	t.Cleanup(srv.Close)
	return &harness{t: t, m: m, wb: wb, srv: srv, sup: sup, pod: pod, git: git}
}

func (h *harness) req(method, path, user string, form url.Values, hdr map[string]string) *http.Response {
	h.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, _ := http.NewRequest(method, h.srv.URL+path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if user != "" {
		r.Header.Set("Remote-User", user)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func (h *harness) post(path string, form url.Values) *http.Response {
	scope := "start"
	if strings.HasPrefix(path, "/s/") {
		scope = strings.SplitN(strings.TrimPrefix(path, "/s/"), "/", 2)[0]
	}
	form.Set("csrf", h.wb.csrf("jason", scope))
	return h.req(http.MethodPost, path, "jason", form, map[string]string{"Origin": "https://sanctum.test"})
}

func body(r *http.Response) string {
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return string(b)
}

// waitFor polls until cond holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (h *harness) transcript(id string) string {
	var b strings.Builder
	_ = h.m.st.events(id, 0, func(_ int, l []byte) { b.Write(l); b.WriteByte('\n') })
	return b.String()
}

// ---------- tests ----------

func TestAccess(t *testing.T) {
	h := start(t)
	if r := h.req("GET", "/healthz", "", nil, nil); r.StatusCode != 200 {
		t.Fatalf("healthz: %d", r.StatusCode)
	}
	// Icons without a user (Authelia passes icon paths); nothing else.
	for _, p := range []string{"/favicon.ico", "/apple-touch-icon.png", "/apple-touch-icon-precomposed.png"} {
		if r := h.req("GET", p, "", nil, nil); r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d %s", p, r.StatusCode, r.Header.Get("Content-Type"))
		}
	}
	for _, p := range []string{"/static/app.js", "/static/icon-180.png", "/favicon.ico/../"} {
		if r := h.req("GET", p, "", nil, nil); r.StatusCode != 403 {
			t.Errorf("%s without a user: %d", p, r.StatusCode)
		}
	}
	for name, user := range map[string]string{"nobody": "", "someone else": "mallory"} {
		if r := h.req("GET", "/", user, nil, nil); r.StatusCode != 403 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	r := h.req("GET", "/", "jason", nil, nil)
	if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("home: %d %v", r.StatusCode, r.Header)
	}
	if !strings.Contains(body(r), "stormkeep-upkeep") {
		t.Fatal("projects not offered")
	}
	form := url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"x-test"}, "phase": {"plan"}}
	// No Origin, a foreign Origin, a bad token: refused, nothing created.
	for name, hdr := range map[string]map[string]string{"no origin": {}, "foreign": {"Origin": "https://evil.test"}} {
		f := url.Values{}
		for k, v := range form {
			f[k] = v
		}
		f.Set("csrf", h.wb.csrf("jason", "start"))
		if r := h.req("POST", "/start", "jason", f, hdr); r.StatusCode != 403 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	f := url.Values{"csrf": {"nope"}}
	if r := h.req("POST", "/start", "jason", f, map[string]string{"Origin": "https://sanctum.test"}); r.StatusCode != 403 {
		t.Errorf("bad csrf: %d", r.StatusCode)
	}
	if all, _ := h.m.st.list(); len(all) != 0 {
		t.Fatal("a refused POST created a session")
	}
	// Bad inputs.
	for name, f := range map[string]url.Values{
		"unknown project":   {"project": {"platform"}, "item": {"new"}, "slug": {"x"}, "phase": {"plan"}},
		"no phase":          {"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"x"}},
		"other phase":       {"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"x"}, "phase": {"deploy"}},
		"design new item":   {"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"x"}, "phase": {"design"}},
		"design no item.md": {"project": {"stormkeep-upkeep"}, "item": {"2026-12-01-older"}, "phase": {"design"}},
		"bad slug":          {"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"../x"}, "phase": {"plan"}},
		"bad item":          {"project": {"stormkeep-upkeep"}, "item": {"../../etc"}, "phase": {"plan"}},
	} {
		if r := h.post("/start", f); r.StatusCode != 400 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	// Items come from the work repo, newest first, directories only.
	r = h.req("GET", "/items?project=stormkeep-upkeep", "jason", nil, map[string]string{"Accept": "application/json"})
	if b := body(r); !strings.Contains(b, `["2026-12-09-newer","2026-12-01-older"]`) {
		t.Fatalf("items: %s", b)
	}
}

func TestSessionEndToEnd(t *testing.T) {
	h := start(t)
	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"first-try"}, "phase": {"plan"}, "message": {"Draft the item."}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d %s", r.StatusCode, body(r))
	}
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	md, err := h.m.st.get(id)
	if err != nil || !strings.HasSuffix(md.Item, "-first-try") || md.Phase != "plan" {
		t.Fatalf("meta: %+v %v", md, err)
	}
	// The pod starts, the hello carries a work token for this session, and the prompt runs.
	waitFor(t, "an approval", func() bool { return h.m.state(id).Approvals == 1 })
	h.sup.mu.Lock()
	hello := h.sup.hellos[0]
	h.sup.mu.Unlock()
	if hello["token"] != md.ClientToken || !strings.HasPrefix(hello["workToken"], "w1.") {
		t.Fatalf("hello: %v", hello)
	}
	// The session page carries its CSRF token; the transcript streams.
	if b := body(h.req("GET", "/s/"+id, "jason", nil, nil)); !strings.Contains(b, h.wb.csrf("jason", id)) {
		t.Fatal("session page lacks its CSRF token")
	}
	// Answering: an option that wasn't offered is refused; allow_once goes through.
	if r := h.post("/s/"+id+"/answer", url.Values{"req": {`"perm-1"`}, "option": {"allow_always"}}); r.StatusCode != 409 {
		t.Fatalf("made-up option: %d", r.StatusCode)
	}
	if r := h.post("/s/"+id+"/answer", url.Values{"req": {`"perm-1"`}, "option": {"allow_once"}}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("answer: %d %s", r.StatusCode, body(r))
	}
	select {
	case a := <-h.sup.answers:
		if !strings.Contains(string(a.Result), "allow_once") {
			t.Fatalf("answer sent: %s", a.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("answer not sent")
	}
	waitFor(t, "the turn to end", func() bool { return !h.m.state(id).Turn && strings.Contains(h.transcript(id), "Done.") })
	tr := h.transcript(id)
	for _, want := range []string{`"_sanctum/prompt"`, `Draft the item.`, `"session/request_permission"`, `"_sanctum/answer"`, `Thinking. `, `"_supervisor/turn_ended"`} {
		if !strings.Contains(tr, want) {
			t.Fatalf("transcript lacks %s:\n%s", want, tr)
		}
	}
	// The transcript over SSE: every stored line, numbered.
	resp := h.req("GET", "/s/"+id+"/events", "jason", nil, nil)
	sc := bufio.NewScanner(resp.Body)
	seen := 0
	deadline := time.AfterFunc(2*time.Second, func() { resp.Body.Close() })
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") {
			seen++
		}
		if strings.Contains(sc.Text(), "turn_ended") {
			break
		}
	}
	deadline.Stop()
	resp.Body.Close()
	if seen < 6 {
		t.Fatalf("SSE gave %d events", seen)
	}

	// Disconnected (pod restart), then the next message reattaches with session/load,
	// whose replay must not be stored again.
	h.m.mu.Lock()
	l := h.m.live[id]
	h.m.mu.Unlock()
	h.m.disconnect(l)
	h.post("/s/"+id+"/prompt", url.Values{"text": {"And the brief."}})
	waitFor(t, "a second approval", func() bool { return h.m.state(id).Approvals == 1 })
	if strings.Contains(h.transcript(id), "REPLAYED") {
		t.Fatal("the load's replay was stored")
	}
	h.sup.mu.Lock()
	loads := 0
	for _, m := range h.sup.got {
		if m.Method == "session/load" && sessionOf(m.Params) == "acp-1" {
			loads++
		}
	}
	h.sup.mu.Unlock()
	if loads != 1 {
		t.Fatalf("session/load sent %d times", loads)
	}
	// Busy: another session can't take the one pod.
	r = h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-09-newer"}, "phase": {"plan"}})
	other := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the refusal", func() bool { return strings.Contains(h.transcript(other), "finish it first") })
	// Once idle it can: the first is stopped to make room.
	h.sup.release <- msg{}
	waitFor(t, "the turn to end", func() bool { return !h.m.state(id).Turn })
	h.m.mu.Lock()
	for _, l := range h.m.live {
		l.approvals = map[string]json.RawMessage{}
	}
	h.m.mu.Unlock()
	if err := h.m.attach(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	h.pod.mu.Lock()
	stopped := append([]string(nil), h.pod.stopped...)
	h.pod.mu.Unlock()
	if len(stopped) != 1 || stopped[0] != id || !strings.Contains(h.transcript(id), "make room") {
		t.Fatalf("stopped %v", stopped)
	}
	// Idle sweep: nothing happening for longer than idle -> pod stopped.
	h.m.idle = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	h.m.sweep(context.Background(), 90*24*time.Hour)
	if h.m.state(other).Running || !strings.Contains(h.transcript(other), "nothing happening") {
		t.Fatal("idle session not stopped")
	}
	// End: everything in the cluster removed, the transcript kept.
	h.post("/s/"+id+"/end", url.Values{})
	if md, _ := h.m.st.get(id); !md.Ended {
		t.Fatal("not ended")
	}
	if r := h.post("/s/"+id+"/prompt", url.Values{"text": {"more"}}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("prompt after end: %d", r.StatusCode)
	}
	waitFor(t, "the refusal after end", func() bool { return strings.Contains(h.transcript(id), "this session has ended") })
}

func TestGateAndMerge(t *testing.T) {
	h := start(t)
	md := &meta{ID: "s20261209-120000-abcd", Project: "stormkeep-upkeep", Item: "2026-12-09-x", Phase: "plan",
		Created: time.Now(), Activity: time.Now(), ClientToken: "t"}
	if err := h.m.st.create(md); err != nil {
		t.Fatal(err)
	}
	h.git.branch = md.ID
	b := body(h.req("GET", "/s/"+md.ID+"/gate", "jason", nil, nil))
	// Everything escaped: the PR body and the diff are text, never HTML.
	if strings.Contains(b, "<script>x</script>") || strings.Contains(b, "<b>hello</b>") || !strings.Contains(b, "&lt;b&gt;hello&lt;/b&gt;") {
		t.Fatalf("gate page not escaped:\n%s", b)
	}
	if !strings.Contains(b, `name="head" value="abc123"`) {
		t.Fatal("merge form lacks the reviewed head")
	}
	// The branch moved since the owner looked: refused.
	if r := h.post("/s/"+md.ID+"/merge", url.Values{"number": {"7"}, "head": {"older"}}); r.StatusCode != 409 {
		t.Fatalf("stale head: %d", r.StatusCode)
	}
	if r := h.post("/s/"+md.ID+"/merge", url.Values{"number": {"7"}, "head": {"abc123"}}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("merge: %d %s", r.StatusCode, body(r))
	}
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	if len(h.git.merged) != 1 || h.git.merged[0]["head_commit_id"] != "abc123" || !strings.Contains(fmt.Sprint(h.git.merged[0]["merge_message_field"]), "by jason") {
		t.Fatalf("merge request: %v", h.git.merged)
	}
}

// The pod the service makes must pass 62-sessions-admission.yaml: the values
// that policy pins are checked here against the pod and the policy file.
func TestPodMatchesAdmissionPolicy(t *testing.T) {
	cfg := podConfig{namespace: "familiar-sessions", image: "ghcr.io/runlevel-six/familiar-session@sha256:abc",
		brokerURL: "http://work-repo.familiar-tools.svc.cluster.local:8080/mcp", modelGate: "http://model-gate.familiar-system.svc.cluster.local",
		storageClass: "ceph-block", storage: "1Gi"}
	pod := cfg.pod("s20261209-120000-abcd", "plan")
	// Every profile has a model, and it's one its model-gate role allows.
	gate, gateErr := os.ReadFile("../../../deploy/familiar/10-model-gate.yaml")
	for prof, model := range profileModels {
		if gateErr != nil { // deploy/ isn't in the image build's context
			break
		}
		if _, ok := profilePorts[prof]; !ok {
			t.Errorf("%s has a model but no port", prof)
		}
		i := strings.Index(string(gate), `"name": "`+prof+`"`)
		j := strings.Index(string(gate)[max(i, 0):], `"models":`)
		if i < 0 || j < 0 || !strings.Contains(string(gate)[i+j:i+j+120], `"`+model+`"`) {
			t.Errorf("model-gate's %s role doesn't list %s", prof, model)
		}
	}
	for prof := range profilePorts {
		if profileModels[prof] == "" {
			t.Errorf("%s has no model", prof)
		}
	}
	b, _ := json.Marshal(pod)
	var p struct {
		Metadata struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			RuntimeClassName   string `json:"runtimeClassName"`
			ServiceAccountName string `json:"serviceAccountName"`
			Automount          bool   `json:"automountServiceAccountToken"`
			Containers         []struct {
				Args []string `json:"args"`
				Env  []struct{ Name, Value string }
			} `json:"containers"`
			Volumes []map[string]json.RawMessage `json:"volumes"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range p.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	policy, err := os.ReadFile("../../../deploy/familiar/62-sessions-admission.yaml")
	if err != nil {
		t.Skip("deploy/v2/familiar not present")
	}
	pol := string(policy)
	for _, want := range []string{"'http://model-gate.familiar-system.svc.cluster.local:'", "'8086'", "'8087'", "'8085'", env["BROKER_URL"],
		"'/profiles/' + variables.profile", "['plan', 'design', 'research']", "'session-' + variables.profile", "'approve'", "'kata'",
		"['--', '/usr/local/bin/goose', 'acp']", "'ceph-block'"} {
		if !strings.Contains(pol, want) {
			t.Errorf("policy doesn't pin %q", want)
		}
	}
	switch {
	case p.Metadata.Name != "session-s20261209-120000-abcd" || p.Metadata.Labels["familiar/session"] != "s20261209-120000-abcd" ||
		p.Metadata.Labels["familiar/profile"] != "plan" || p.Metadata.Labels["app.kubernetes.io/name"] != "session":
		t.Errorf("name/labels: %s %v", p.Metadata.Name, p.Metadata.Labels)
	case p.Spec.RuntimeClassName != "kata" || p.Spec.ServiceAccountName != "session-plan" || p.Spec.Automount:
		t.Errorf("spec: %+v", p.Spec)
	case strings.Join(p.Spec.Containers[0].Args, " ") != "-- /usr/local/bin/goose acp" || env["GOOSE_MODE"] != "approve":
		t.Errorf("container: %v %v", p.Spec.Containers[0].Args, env)
	}
	if len(p.Spec.Volumes) != 3 {
		t.Errorf("volumes: %v", p.Spec.Volumes)
	}
}

// A second submit (double tap, resend) never acts twice.
func TestRepeatSubmits(t *testing.T) {
	h := start(t)
	// Start: the same form twice makes one session.
	form := url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"2026-12-09-sun-dot"}, "phase": {"plan"}, "token": {"tok-1"}}
	r1 := h.post("/start", form)
	r2 := h.post("/start", form)
	if r1.Header.Get("Location") == "" || r1.Header.Get("Location") != r2.Header.Get("Location") {
		t.Fatalf("two sessions: %q %q", r1.Header.Get("Location"), r2.Header.Get("Location"))
	}
	all, _ := h.m.st.list()
	if len(all) != 1 {
		t.Fatalf("%d sessions", len(all))
	}
	// A date typed into the short name isn't doubled.
	if !regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-sun-dot$`).MatchString(all[0].Item) {
		t.Fatalf("item %q", all[0].Item)
	}
	id := all[0].ID
	waitFor(t, "the session to start", func() bool { return h.m.state(id).Running })

	// Merge: two at once, one merge; both answers are success.
	h.git.branch = id
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- h.post("/s/"+id+"/merge", url.Values{"number": {"7"}, "head": {"abc123"}}).StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusSeeOther {
			t.Fatalf("merge answer %d", c)
		}
	}
	h.git.mu.Lock()
	merges := len(h.git.merged)
	h.git.mu.Unlock()
	if merges != 1 {
		t.Fatalf("merged %d times", merges)
	}
	// End twice: the second is a no-op.
	for range 2 {
		if r := h.post("/s/"+id+"/end", url.Values{}); r.StatusCode != http.StatusSeeOther {
			t.Fatalf("end: %d", r.StatusCode)
		}
	}
	if n := strings.Count(h.transcript(id), `"kind":"ended"`); n != 1 {
		t.Fatalf("ended %d times", n)
	}
}

// ---------- images (D70) ----------

func testPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, h/2, color.RGBA{255, 200, 0, 255})
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// A JPEG with an EXIF segment holding a made-up GPS position.
func testJPEGWithEXIF() []byte {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 20, 10)), nil)
	raw := b.Bytes()
	exif := append([]byte("Exif\x00\x00"), []byte("GPSLatitude 41.8781 GPSLongitude -87.6298")...)
	seg := append([]byte{0xFF, 0xE1, byte((len(exif) + 2) >> 8), byte(len(exif) + 2)}, exif...)
	return append(append(append([]byte{}, raw[:2]...), seg...), raw[2:]...)
}

func (h *harness) upload(id, text string, files map[string][]byte) *http.Response {
	h.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf", h.wb.csrf("jason", id))
	_ = mw.WriteField("text", text)
	for name, data := range files {
		fw, _ := mw.CreateFormFile("images", name)
		_, _ = fw.Write(data)
	}
	_ = mw.Close()
	r, _ := http.NewRequest("POST", h.srv.URL+"/s/"+id+"/prompt", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Remote-User", "jason")
	r.Header.Set("Origin", "https://sanctum.test")
	r.Header.Set("X-Requested-With", "fetch")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func TestImageUploads(t *testing.T) {
	h := start(t)
	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"pictures"}, "phase": {"plan"}, "token": {"t-img"}})
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the session to start", func() bool { return h.m.state(id).Running })

	// Refused before anything is sent.
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 64)...)
	for name, files := range map[string]map[string][]byte{
		"webp":       {"a.webp": webp},
		"not image":  {"a.png": []byte("#!/bin/sh\necho hi\n")},
		"five":       {"1.png": testPNG(4, 4), "2.png": testPNG(4, 4), "3.png": testPNG(4, 4), "4.png": testPNG(4, 4), "5.png": testPNG(4, 4)},
		"too big":    {"big.png": testPNG(5000, 3000)},
		"html named": {"x.png": []byte("<html><script>alert(1)</script></html>")},
	} {
		if r := h.upload(id, "look", files); r.StatusCode != 400 {
			t.Errorf("%s: %d %s", name, r.StatusCode, body(r))
		}
	}
	// A JPEG with EXIF (GPS) and a PNG: cleaned, sent as image blocks with the text.
	if r := h.upload(id, "Here is the sun dot.", map[string][]byte{"photo.jpg": testJPEGWithEXIF(), "shot.png": testPNG(40, 20)}); r.StatusCode != 200 {
		t.Fatalf("upload: %d %s", r.StatusCode, body(r))
	}
	var prompt json.RawMessage
	waitFor(t, "the prompt at the supervisor", func() bool {
		h.sup.mu.Lock()
		defer h.sup.mu.Unlock()
		for _, m := range h.sup.got {
			if m.Method == "session/prompt" && strings.Contains(string(m.Params), `"image"`) {
				prompt = m.Params
				return true
			}
		}
		return false
	})
	var p struct {
		Prompt []struct{ Type, Text, MimeType, Data string } `json:"prompt"`
	}
	_ = json.Unmarshal(prompt, &p)
	if len(p.Prompt) != 3 || p.Prompt[0].Type != "text" || p.Prompt[0].Text != "Here is the sun dot." {
		t.Fatalf("blocks: %+v", p.Prompt)
	}
	for _, b := range p.Prompt[1:] {
		raw, err := base64.StdEncoding.DecodeString(b.Data)
		if b.Type != "image" || err != nil {
			t.Fatalf("image block: %s %v", b.Type, err)
		}
		if _, format, err := image.Decode(bytes.NewReader(raw)); err != nil || "image/"+strings.Replace(format, "jpeg", "jpeg", 1) != b.MimeType {
			t.Fatalf("not a %s: %v", b.MimeType, err)
		}
		if bytes.Contains(raw, []byte("Exif")) || bytes.Contains(raw, []byte("GPSLatitude")) {
			t.Fatal("metadata survived")
		}
	}
	// The transcript names the images (no bytes); they're served to the owner only.
	tr := h.transcript(id)
	if strings.Contains(tr, p.Prompt[1].Data[:40]) {
		t.Fatal("image bytes in the transcript")
	}
	var names []string
	_ = h.m.st.events(id, 0, func(_ int, l []byte) {
		var m struct {
			Method string
			Params struct{ Images []string }
		}
		if json.Unmarshal(l, &m) == nil && m.Method == "_sanctum/prompt" && len(m.Params.Images) > 0 {
			names = m.Params.Images
		}
	})
	if len(names) != 2 {
		t.Fatalf("names: %v\n%s", names, tr)
	}
	if r := h.req("GET", "/s/"+id+"/img/"+names[0], "jason", nil, nil); r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "image/") {
		t.Fatalf("owner image: %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	if r := h.req("GET", "/s/"+id+"/img/"+names[0], "", nil, nil); r.StatusCode != 403 {
		t.Fatalf("image without a user: %d", r.StatusCode)
	}
	for _, bad := range []string{"..%2Fmeta.json", "meta.json", "0123456789abcdef.svg"} {
		if r := h.req("GET", "/s/"+id+"/img/"+bad, "jason", nil, nil); r.StatusCode != 404 {
			t.Errorf("%s: %d", bad, r.StatusCode)
		}
	}
}

// Attaching to a session whose objects exist creates nothing: a create that
// fails with AlreadyExists still counts against the namespace's quota.
func TestEnsureLooksBeforeCreating(t *testing.T) {
	var mu sync.Mutex
	exists := map[string]bool{}
	var posts []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if !exists[r.URL.Path] {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"metadata":{"name":"x"},"status":{"phase":"Running","podIP":"10.0.0.9","conditions":[{"type":"Ready","status":"True"}]}}`)
		case http.MethodPost:
			posts = append(posts, r.URL.Path)
			var obj struct {
				Metadata struct{ Name string } `json:"metadata"`
			}
			_ = json.NewDecoder(r.Body).Decode(&obj)
			exists[r.URL.Path+"/"+obj.Metadata.Name] = true
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer api.Close()
	p := &pods{k: &kube{base: api.URL, http: api.Client()}, cfg: podConfig{namespace: "familiar-sessions", image: "img@sha256:x", storage: "1Gi", storageClass: "ceph-block"}}
	ctx := context.Background()
	if ip, err := p.ensure(ctx, "s20261209-120000-abcd", "plan", "tok"); err != nil || ip != "10.0.0.9" {
		t.Fatalf("first ensure: %q %v", ip, err)
	}
	if len(posts) != 3 {
		t.Fatalf("a new session should create 3 objects: %v", posts)
	}
	posts = nil
	if _, err := p.ensure(ctx, "s20261209-120000-abcd", "plan", "tok"); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 0 {
		t.Fatalf("reattaching created %v", posts)
	}
}

// A design session: only on an item whose item.md is on main (D58); its pod
// is made for the design profile (its ServiceAccount, profile directory and
// model-gate port).
func TestDesignSession(t *testing.T) {
	h := start(t)
	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-09-newer"}, "phase": {"design"}, "token": {"t-design"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d %s", r.StatusCode, body(r))
	}
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the design session to start", func() bool { return h.m.state(id).Running })
	h.pod.mu.Lock()
	profile := h.pod.profiles[id]
	h.pod.mu.Unlock()
	if profile != "design" {
		t.Fatalf("pod made for %q", profile)
	}
	h.sup.mu.Lock()
	tok := h.sup.hellos[len(h.sup.hellos)-1]["workToken"]
	h.sup.mu.Unlock()
	if !strings.Contains(decodeClaims(tok), `"profile":"design"`) {
		t.Fatalf("work token: %s", decodeClaims(tok))
	}
	cfg := podConfig{modelGate: "http://model-gate.familiar-system.svc.cluster.local", image: "i@sha256:x"}
	b, _ := json.Marshal(cfg.pod(id, "design"))
	for _, want := range []string{`"value":"claude-opus-5-5"`, `"serviceAccountName":"session-design"`, `"value":"/profiles/design"`, `"value":"http://model-gate.familiar-system.svc.cluster.local:8087"`, `"familiar/profile":"design"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("design pod lacks %s", want)
		}
	}
}

func decodeClaims(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	return string(b)
}

func TestItemDocuments(t *testing.T) {
	h := start(t)
	md := &meta{ID: "s20261209-130000-docs", Project: "stormkeep-upkeep", Item: "2026-12-09-docs", Phase: "plan",
		Created: time.Now(), Activity: time.Now(), ClientToken: "t"}
	if err := h.m.st.create(md); err != nil {
		t.Fatal(err)
	}
	b := body(h.req("GET", "/s/"+md.ID+"/docs", "jason", nil, nil))
	if !strings.Contains(b, `href="/s/`+md.ID+`/docs/item.md"`) || !strings.Contains(b, `href="/s/`+md.ID+`/docs/design/sun.md"`) {
		t.Fatalf("list:\n%s", b)
	}
	r := h.req("GET", "/s/"+md.ID+"/docs/design/sun.md", "jason", nil, nil)
	b = body(r)
	if r.StatusCode != 200 || !strings.Contains(b, `data-md="1"`) || strings.Contains(b, "<script>alert") || !strings.Contains(b, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("doc: %d\n%s", r.StatusCode, b)
	}
	for _, bad := range []string{"../meta.json", ".git/config", "a/b/c.md", "design/..", "%2e%2e/x"} {
		if r := h.req("GET", "/s/"+md.ID+"/docs/"+bad, "jason", nil, nil); r.StatusCode == 200 {
			t.Errorf("%s: served", bad)
		}
	}
	if r := h.req("GET", "/s/"+md.ID+"/docs/design/sun.md", "", nil, nil); r.StatusCode != 403 {
		t.Errorf("without a user: %d", r.StatusCode)
	}
}

// Sessions yield to builds: none starts while a build step runs, and an idle
// one stops when a build step waits for a node (2026-12-10).
func TestSessionsYieldToBuilds(t *testing.T) {
	h := start(t)
	h.pod.mu.Lock()
	h.pod.build = buildState{Active: true}
	h.pod.mu.Unlock()
	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"during-a-build"}, "phase": {"plan"}, "message": {"Hello."}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d %s", r.StatusCode, body(r))
	}
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the refusal", func() bool { return strings.Contains(h.transcript(id), "a build is running") })
	h.pod.mu.Lock()
	started := len(h.pod.started)
	h.pod.mu.Unlock()
	if started != 0 {
		t.Fatal("a session pod started during a build")
	}

	// The build is done: the session starts.
	h.pod.mu.Lock()
	h.pod.build = buildState{}
	h.pod.mu.Unlock()
	ctx := context.Background()
	if err := h.m.attach(ctx, id); err != nil {
		t.Fatal(err)
	}
	// A running build doesn't stop a running session...
	h.pod.mu.Lock()
	h.pod.build = buildState{Active: true}
	h.pod.mu.Unlock()
	h.m.sweep(ctx, time.Hour)
	if st := h.m.state(id); !st.Running {
		t.Fatal("stopped while the build had its node")
	}
	// ...one waiting for a node does, once the session is idle.
	h.pod.mu.Lock()
	h.pod.build = buildState{Active: true, Waiting: true}
	h.pod.mu.Unlock()
	h.m.sweep(ctx, time.Hour)
	h.pod.mu.Lock()
	stopped := slices.Contains(h.pod.stopped, id)
	h.pod.mu.Unlock()
	if !stopped || !strings.Contains(h.transcript(id), "make room for a build") {
		t.Fatalf("not stopped for the build:\n%s", h.transcript(id))
	}
}

func TestBuildsFromPods(t *testing.T) {
	pod := func(phase string, scheduled bool, deleting bool) podState {
		var p podState
		p.Status.Phase = phase
		if scheduled {
			p.Status.Conditions = append(p.Status.Conditions, struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			}{"PodScheduled", "True"})
		}
		if deleting {
			p.Metadata.DeletionTimestamp = "2026-12-10T00:00:00Z"
		}
		return p
	}
	for _, c := range []struct {
		name string
		pods []podState
		want buildState
	}{
		{"none", nil, buildState{}},
		{"finished", []podState{pod("Succeeded", true, false), pod("Failed", true, false)}, buildState{}},
		{"running", []podState{pod("Running", true, false)}, buildState{Active: true}},
		{"pulling", []podState{pod("Pending", true, false)}, buildState{Active: true}},
		{"no node", []podState{pod("Pending", false, false)}, buildState{Active: true, Waiting: true}},
		{"going", []podState{pod("Pending", false, true)}, buildState{}},
	} {
		if got := buildsFrom(c.pods); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// The token made by tools/internal/webtoken (web-search's and web-read's
// verifier) for these claims and key.
func TestWebTokenMatchesBrokers(t *testing.T) {
	const want = "x1.eyJzZXNzaW9uIjoiczIwMjYxMjExLXZlY3RvciIsInByb2plY3QiOiJzdG9ybWtlZXAtdXBrZWVwIiwiaXRlbSI6IjIwMjYtMTItMDktZmlyc3QiLCJwcm9maWxlIjoicmVzZWFyY2giLCJleHAiOjIwMDAwMDAwMDB9.8jDq9xM-vHvn9YjO8j6Sj5g8mXQklRIHBYY5ZZyKw6w"
	got, err := signWebToken([]byte(strings.Repeat("k", 32)), webClaims{Session: "s20261211-vector", Project: "stormkeep-upkeep",
		Item: "2026-12-09-first", Profile: "research", Exp: 2000000000})
	if err != nil || got != want {
		t.Fatalf("token differs from the brokers':\n got %s\nwant %s", got, want)
	}
}

// fakeWebRead is web-read's owner API.
type fakeWebRead struct {
	mu        sync.Mutex
	pending   []siteRequest
	decisions []map[string]any
	auth      []string
}

func (f *fakeWebRead) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	switch r.URL.Path {
	case "/owner/state":
		var out []siteRequest
		for _, p := range f.pending {
			if s := r.URL.Query().Get("session"); s == "" || p.Session == s {
				out = append(out, p)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pending": out, "standing": []string{"docs.example.org"},
			"approvals": []siteApproval{{ID: "a1", Kind: "site", Target: "go.dev", Scope: "day", Expires: time.Now().Add(time.Hour), By: "jason"},
				{ID: "a2", Kind: "site", Target: "other-item.example", Scope: "item", Project: "stormkeep-upkeep", Item: "2026-12-01-older", By: "jason"}}})
	case "/owner/decide":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.decisions = append(f.decisions, in)
		for i, p := range f.pending {
			if p.ID == in["id"] {
				f.pending = slices.Delete(f.pending, i, i+1)
				break
			}
		}
		_, _ = io.WriteString(w, `{}`)
	default:
		http.NotFound(w, r)
	}
}

func TestResearchSession(t *testing.T) {
	h := start(t)
	// Not set up for the web: refused.
	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-09-newer"}, "phase": {"research"}})
	if r.StatusCode != http.StatusBadRequest || !strings.Contains(body(r), "aren&#39;t set up") {
		t.Fatalf("research without web-read: %d", r.StatusCode)
	}
	fw := &fakeWebRead{}
	ws := httptest.NewServer(fw)
	t.Cleanup(ws.Close)
	h.wb.wr = &webRead{base: ws.URL, token: "owner-token", http: ws.Client()}
	h.m.webKey = []byte(strings.Repeat("w", 32))
	if b := body(h.req(http.MethodGet, "/", "jason", nil, nil)); !strings.Contains(b, `value="research"`) || !strings.Contains(b, "may leave the cluster") {
		t.Fatal("the start form doesn't offer research with its warning")
	}
	// D58: research needs the brief on main.
	r = h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-01-older"}, "phase": {"research"}})
	if r.StatusCode != http.StatusBadRequest || !strings.Contains(body(r), "research needs a question") {
		t.Fatalf("research without a brief: %d", r.StatusCode)
	}
	r = h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"fresh"}, "phase": {"research"}})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("research on a new item: %d", r.StatusCode)
	}
	r = h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-09-newer"}, "phase": {"research"}, "token": {"t-research"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d %s", r.StatusCode, body(r))
	}
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the research session to start", func() bool { return h.m.state(id).Running })
	h.pod.mu.Lock()
	profile := h.pod.profiles[id]
	h.pod.mu.Unlock()
	h.sup.mu.Lock()
	hello := h.sup.hellos[len(h.sup.hellos)-1]
	h.sup.mu.Unlock()
	wt := hello["webToken"]
	if profile != "research" || !strings.HasPrefix(wt, "x1.") || !strings.Contains(decodeClaims(wt), `"profile":"research"`) ||
		!strings.Contains(decodeClaims(wt), `"session":"`+id+`"`) || !strings.Contains(decodeClaims(hello["workToken"]), `"profile":"research"`) {
		t.Fatalf("pod %q, hello %v", profile, hello)
	}
	cfg := podConfig{modelGate: "http://model-gate.familiar-system.svc.cluster.local", image: "i@sha256:x"}
	b, _ := json.Marshal(cfg.pod(id, "research"))
	for _, want := range []string{`"value":"claude-sonnet-5-5"`, `"serviceAccountName":"session-research"`, `"value":"/profiles/research"`, `"value":"http://model-gate.familiar-system.svc.cluster.local:8085"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("research pod lacks %s", want)
		}
	}
	if !strings.Contains(body(h.req(http.MethodGet, "/s/"+id, "jason", nil, nil)), `data-web="1"`) {
		t.Error("the session page has no site cards")
	}

	// Site requests: this session's only; the item's approvals, not another item's.
	fw.mu.Lock()
	fw.pending = []siteRequest{{ID: "r1", Kind: "site", Target: "docs.cilium.io", Reason: "routing docs", Session: id, Project: "stormkeep-upkeep", Item: "2026-12-09-newer"},
		{ID: "r2", Kind: "site", Target: "elsewhere.example", Session: "s-another-session"}}
	fw.mu.Unlock()
	var st struct {
		Pending  []siteRequest
		Approved []siteApproval
		Standing []string
	}
	_ = json.Unmarshal([]byte(body(h.req(http.MethodGet, "/s/"+id+"/sites", "jason", nil, nil))), &st)
	if len(st.Pending) != 1 || st.Pending[0].Target != "docs.cilium.io" || len(st.Approved) != 1 || st.Approved[0].Target != "go.dev" || len(st.Standing) != 1 {
		t.Fatalf("sites: %+v", st)
	}
	for name, form := range map[string]url.Values{
		"another session's": {"req": {"r2"}, "decision": {"approve"}, "scope": {"day"}},
		"bad scope":         {"req": {"r1"}, "decision": {"approve"}, "scope": {"forever"}},
		"too many days":     {"req": {"r1"}, "decision": {"approve"}, "scope": {"days"}, "days": {"400"}},
		"bad decision":      {"req": {"r1"}, "decision": {"maybe"}},
	} {
		if r := h.post("/s/"+id+"/site", form); r.StatusCode/100 != 4 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	if r := h.post("/s/"+id+"/site", url.Values{"req": {"r1"}, "decision": {"approve"}, "scope": {"days"}, "days": {"7"}}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("decide: %d %s", r.StatusCode, body(r))
	}
	fw.mu.Lock()
	dec := fw.decisions
	auth := fw.auth
	fw.mu.Unlock()
	if len(dec) != 1 || dec[0]["id"] != "r1" || dec[0]["scope"] != "days" || dec[0]["days"] != float64(7) || dec[0]["by"] != "jason" || dec[0]["decision"] != "approve" {
		t.Fatalf("decisions: %v", dec)
	}
	for _, a := range auth {
		if a != "Bearer owner-token" {
			t.Fatalf("owner API called with %q", a)
		}
	}
	if tr := h.transcript(id); !strings.Contains(tr, "site docs.cilium.io approved for 7 days by jason") {
		t.Fatalf("transcript: %s", tr)
	}
	// Decided once: a second tap finds it gone.
	if r := h.post("/s/"+id+"/site", url.Values{"req": {"r1"}, "decision": {"decline"}}); r.StatusCode != http.StatusConflict {
		t.Fatalf("second decision: %d", r.StatusCode)
	}

	// Continue: every request answered, one tap sends the results as the
	// owner's message; then nothing is left to send.
	var dec2 struct{ Decided []string }
	_ = json.Unmarshal([]byte(body(h.req(http.MethodGet, "/s/"+id+"/sites", "jason", nil, nil))), &dec2)
	if strings.Join(dec2.Decided, "|") != "docs.cilium.io: approved for 7 days" {
		t.Fatalf("decided: %v", dec2.Decided)
	}
	fw.mu.Lock()
	fw.pending = append(fw.pending, siteRequest{ID: "r3", Kind: "site", Target: "go.dev", Session: id})
	fw.mu.Unlock()
	if r := h.post("/s/"+id+"/sites/continue", url.Values{}); r.StatusCode != http.StatusConflict || !strings.Contains(body(r), "still waiting") {
		t.Fatalf("continue with a request waiting: %d", r.StatusCode)
	}
	fw.mu.Lock()
	fw.pending = nil
	fw.mu.Unlock()
	if r := h.post("/s/"+id+"/sites/continue", url.Values{}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("continue: %d %s", r.StatusCode, body(r))
	}
	waitFor(t, "the results to reach the session", func() bool {
		h.sup.mu.Lock()
		defer h.sup.mu.Unlock()
		for _, m := range h.sup.got {
			if m.Method == "session/prompt" && strings.Contains(string(m.Params), "docs.cilium.io: approved for 7 days") {
				return true
			}
		}
		return false
	})
	waitFor(t, "the decisions to be cleared", func() bool { return len(h.wb.siteResults(id)) == 0 })
	h.wb.mu.Lock()
	h.wb.resumed = nil
	h.wb.mu.Unlock()
	if r := h.post("/s/"+id+"/sites/continue", url.Values{}); r.StatusCode != http.StatusConflict {
		t.Fatalf("continue with nothing decided: %d", r.StatusCode)
	}
	// End the turn the fake started: answer its approval.
	waitFor(t, "the turn's approval", func() bool { return h.m.state(id).Approvals == 1 })
	if r := h.post("/s/"+id+"/answer", url.Values{"req": {`"perm-1"`}, "option": {"allow_once"}}); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("answer: %d", r.StatusCode)
	}
	waitFor(t, "the turn to end", func() bool { return !h.m.state(id).Turn })

	// A plan session gets no web token and no site cards.
	r = h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"2026-12-09-newer"}, "phase": {"plan"}, "token": {"t-plan"}})
	pid := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	waitFor(t, "the plan session to start", func() bool { return h.m.state(pid).Running })
	h.sup.mu.Lock()
	hello = h.sup.hellos[len(h.sup.hellos)-1]
	h.sup.mu.Unlock()
	if _, ok := hello["webToken"]; ok {
		t.Fatal("a plan session got a web token")
	}
	if r := h.req(http.MethodGet, "/s/"+pid+"/sites", "jason", nil, nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("plan sites: %d", r.StatusCode)
	}
}

// The same cases as tools/internal/denylist: case-insensitive, whole words.
func TestDenylistMatchesTools(t *testing.T) {
	f := t.TempDir() + "/denylist"
	_ = os.WriteFile(f, []byte("# site terms\nquux\nexample.org\n\nSecretHost\n"), 0o600)
	d := loadDenylist(f)
	if !d.configured || !d.ok || len(d.terms) != 3 {
		t.Fatalf("%+v", d)
	}
	got := d.hits("A quuxify design.\nUses Quux for media.\nSee docs.example.org/x and secrethost_v2.")
	if strings.Join(got, ",") != "quux,example.org" {
		t.Fatalf("hits %v", got)
	}
	if h := d.hits("Nothing here: quuxify, Quuxglass."); len(h) != 0 {
		t.Fatalf("substring matched: %v", h)
	}
	if u := loadDenylist(t.TempDir() + "/missing"); !u.configured || u.ok {
		t.Fatalf("unreadable list: %+v", u)
	}
}

func webHarness(t *testing.T) (*harness, *fakeWebRead) {
	h := start(t)
	fw := &fakeWebRead{}
	ws := httptest.NewServer(fw)
	t.Cleanup(ws.Close)
	h.wb.wr = &webRead{base: ws.URL, token: "owner-token", http: ws.Client()}
	h.m.webKey = []byte(strings.Repeat("w", 32))
	f := t.TempDir() + "/denylist"
	_ = os.WriteFile(f, []byte("secrethost\n"), 0o600)
	h.wb.deny = loadDenylist(f)
	return h, fw
}

// A research question typed in the start form becomes brief.md on main
// (a sanctum/ branch, a PR, a merge at that commit), then research starts.
func TestResearchQuestion(t *testing.T) {
	h, _ := webHarness(t)
	if !strings.Contains(body(h.req(http.MethodGet, "/", "jason", nil, nil)), `name="question"`) {
		t.Fatal("no question box")
	}
	for name, form := range map[string]url.Values{
		"denylisted":       {"item": {"new"}, "slug": {"q-one"}, "phase": {"research"}, "question": {"How does SecretHost route?"}},
		"brief exists":     {"item": {"2026-12-09-newer"}, "phase": {"research"}, "question": {"Why?"}},
		"not research":     {"item": {"new"}, "slug": {"q-two"}, "phase": {"plan"}, "question": {"Why?"}},
		"no brief, no box": {"item": {"new"}, "slug": {"q-three"}, "phase": {"research"}},
	} {
		form.Set("project", "stormkeep-upkeep")
		if r := h.post("/start", form); r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	h.git.mu.Lock()
	if len(h.git.created) != 0 {
		t.Fatalf("written anyway: %v", h.git.created)
	}
	h.git.mu.Unlock()

	r := h.post("/start", url.Values{"project": {"stormkeep-upkeep"}, "item": {"new"}, "slug": {"cilium-routing"}, "phase": {"research"},
		"question": {"How does Cilium's kube-proxy replacement handle Service traffic?"}, "token": {"t-q"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d %s", r.StatusCode, body(r))
	}
	id := strings.TrimPrefix(r.Header.Get("Location"), "/s/")
	item := time.Now().UTC().Format("2006-01-02") + "-cilium-routing"
	h.git.mu.Lock()
	c := h.git.created["items/"+item+"/brief.md"]
	pulls, merges := h.git.pulls, h.git.merges
	h.git.mu.Unlock()
	content, _ := base64.StdEncoding.DecodeString(fmt.Sprint(c["content"]))
	switch {
	case c == nil || c["branch"] != "main" || !strings.HasPrefix(fmt.Sprint(c["new_branch"]), "sanctum/"):
		t.Fatalf("create: %v", c)
	case !strings.Contains(string(content), "How does Cilium's kube-proxy replacement") || !strings.Contains(string(content), "Written in sanctum by jason"):
		t.Fatalf("brief: %s", content)
	case len(pulls) != 1 || pulls[0]["head"] != c["new_branch"] || pulls[0]["base"] != "main":
		t.Fatalf("pulls: %v", pulls)
	case len(merges) != 1 || merges[0]["head_commit_id"] != "c001" || merges[0]["delete_branch_after_merge"] != true ||
		!strings.Contains(fmt.Sprint(merges[0]["merge_message_field"]), "by jason (Authelia)"):
		t.Fatalf("merges: %v", merges)
	}
	waitFor(t, "the research session's first message", func() bool {
		h.sup.mu.Lock()
		defer h.sup.mu.Unlock()
		for _, m := range h.sup.got {
			if m.Method == "session/prompt" && strings.Contains(string(m.Params), "Research the question in brief.md") {
				return true
			}
		}
		return false
	})
	if p := h.pod.profiles[id]; p != "research" {
		t.Fatalf("profile %q", p)
	}
}

// Promote: an excerpt of a research report on main becomes
// promoted/<name>.md, as the owner trimmed it, if the report is as they saw it.
func TestPromote(t *testing.T) {
	h := start(t)
	h.git.reportCommit = "abcdef0123456789"
	md := &meta{ID: "s20261211-120000-prom", Project: "stormkeep-upkeep", Item: "2026-12-09-docs", Phase: "research", Created: time.Now(), Activity: time.Now(), ClientToken: newSecret()}
	if err := h.m.st.create(md); err != nil {
		t.Fatal(err)
	}
	page := body(h.req(http.MethodGet, "/s/"+md.ID+"/docs/research/report.md", "jason", nil, nil))
	if !strings.Contains(page, `action="/s/`+md.ID+`/promote"`) || !strings.Contains(page, `value="abcdef0123456789"`) || !strings.Contains(page, `value="report"`) {
		t.Fatalf("no Promote form: %s", page)
	}
	if strings.Contains(body(h.req(http.MethodGet, "/s/"+md.ID+"/docs/design/sun.md", "jason", nil, nil)), "/promote") {
		t.Fatal("Promote offered for a design doc")
	}
	good := func() url.Values {
		return url.Values{"source": {"research/report.md"}, "commit": {"abcdef0123456789"}, "name": {"cilium-routing"},
			"text": {"Socket-LB rewrites at connect().\r\nSource: https://docs.cilium.io/"}}
	}
	for name, mod := range map[string]func(url.Values){
		"not research": func(v url.Values) { v.Set("source", "design/sun.md") },
		"traversal":    func(v url.Values) { v.Set("source", "research/../item.md") },
		"bad name":     func(v url.Values) { v.Set("name", "../x") },
		"empty":        func(v url.Values) { v.Set("text", "  ") },
		"stale":        func(v url.Values) { v.Set("commit", "0000") },
	} {
		v := good()
		mod(v)
		if r := h.post("/s/"+md.ID+"/promote", v); r.StatusCode/100 != 4 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	r := h.post("/s/"+md.ID+"/promote", good())
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/s/"+md.ID+"/docs/promoted/cilium-routing.md" {
		t.Fatalf("promote: %d %s", r.StatusCode, body(r))
	}
	h.git.mu.Lock()
	c := h.git.created["items/2026-12-09-docs/promoted/cilium-routing.md"]
	merges := h.git.merges
	h.git.mu.Unlock()
	content, _ := base64.StdEncoding.DecodeString(fmt.Sprint(c["content"]))
	want := "> Promoted by jason on " + time.Now().UTC().Format("2006-01-02") + " from research/report.md at abcdef012345: from here on, trusted input.\n\nSocket-LB rewrites at connect().\nSource: https://docs.cilium.io/\n"
	if string(content) != want {
		t.Fatalf("content:\n%q\nwant\n%q", content, want)
	}
	if len(merges) != 1 || !strings.Contains(fmt.Sprint(merges[0]["merge_message_field"]), "research/report.md at abcdef0123456789") {
		t.Fatalf("merges: %v", merges)
	}
	// Never replaced: the same name again is refused.
	if r := h.post("/s/"+md.ID+"/promote", good()); r.StatusCode != http.StatusConflict {
		t.Fatalf("second promote: %d", r.StatusCode)
	}
	if !strings.Contains(h.transcript(md.ID), "promoted to promoted/cilium-routing.md by jason") {
		t.Fatal("no transcript note")
	}
}

// The start form learns which phases an item can start, before submitting.
func TestPhases(t *testing.T) {
	h, _ := webHarness(t)
	get := func(item string) map[string]map[string]any {
		r := h.req(http.MethodGet, "/phases?project=stormkeep-upkeep&item="+item, "jason", nil, nil)
		var out map[string]map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return out
	}
	n := get("new")
	if n["plan"]["ok"] != true || n["design"]["ok"] != false || n["research"]["ok"] != true || n["research"]["question"] != true ||
		!strings.Contains(fmt.Sprint(n["design"]["note"]), "item.md") {
		t.Fatalf("new: %v", n)
	}
	e := get("2026-12-09-newer") // item.md and brief.md on main
	if e["design"]["ok"] != true || e["research"]["question"] != nil {
		t.Fatalf("existing: %v", e)
	}
	if o := get("2026-12-01-older"); o["design"]["ok"] != false || o["research"]["question"] != true {
		t.Fatalf("older: %v", o)
	}
	if r := h.req(http.MethodGet, "/phases?project=nope&item=new", "jason", nil, nil); r.StatusCode != 404 {
		t.Fatalf("unknown project: %d", r.StatusCode)
	}
}
