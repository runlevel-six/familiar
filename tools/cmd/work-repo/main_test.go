// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/worktoken"
)

// fakeGitea keeps repo -> branch -> path -> content, and the endpoints the
// broker uses. Like Gitea, it refuses an update whose sha isn't current and a
// create over an existing file.
type fakeGitea struct {
	slowBranch atomic.Bool // delay branch lookups, outside the lock, so concurrent writes interleave
	mu         sync.Mutex
	repos      map[string]map[string]map[string]string
	commits    []map[string]any
	pulls      map[string][]map[string]any
	auth       []string
	paths      []string
}

func blobSHA(s string) string { h := sha1.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

func newFake() *fakeGitea {
	main := map[string]string{
		"README.md":                                          "# stormkeep-upkeep\n",
		"items/2026-12-09-first/item.md":                     "# First\n",
		"items/2026-12-09-first/brief.md":                    "# Brief\n",
		"items/2026-12-09-first/handoffs/s-older-session.md": "## Done\nold\n",
		"items/2026-12-09-first/promoted/excerpt.md":         "trusted\n",
		"items/2026-12-09-first/research/report.md":          "untrusted\n",
		"items/2026-12-09-other/item.md":                     "# Other\n",
	}
	return &fakeGitea{
		repos: map[string]map[string]map[string]string{
			"work/stormkeep-upkeep": {"main": main},
			"work/scryglass":        {"main": {"README.md": "x"}},
			"work/site-profile":     {"main": {"site-profile.md": "# Site profile\n\nOne node.\n"}},
		},
		pulls: map[string][]map[string]any{},
	}
}

func (f *fakeGitea) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.slowBranch.Load() && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/branches/") {
		time.Sleep(100 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	parts := strings.SplitN(rest, "/", 4) // owner, repo, endpoint, tail
	if len(parts) < 3 {
		http.NotFound(w, r)
		return
	}
	repo := parts[0] + "/" + parts[1]
	branches, ok := f.repos[repo]
	if !ok {
		http.NotFound(w, r)
		return
	}
	tail := ""
	if len(parts) == 4 {
		tail = parts[3]
	}
	switch {
	case parts[2] == "branches" && r.Method == http.MethodGet:
		if _, ok := branches[tail]; !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": tail})

	case parts[2] == "contents" && r.Method == http.MethodGet:
		files, ok := branches[r.URL.Query().Get("ref")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if c, ok := files[tail]; ok {
			_ = json.NewEncoder(w).Encode(map[string]string{"type": "file", "sha": blobSHA(c),
				"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(c))})
			return
		}
		seen := map[string]string{}
		for p := range files {
			if r, ok := strings.CutPrefix(p, tail+"/"); ok {
				name, sub, isDir := strings.Cut(r, "/")
				_ = sub
				if isDir {
					seen[name] = "dir"
				} else {
					seen[name] = "file"
				}
			}
		}
		if len(seen) == 0 {
			http.NotFound(w, r)
			return
		}
		var out []map[string]string
		for n, t := range seen {
			out = append(out, map[string]string{"name": n, "path": tail + "/" + n, "type": t})
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["name"] < out[j]["name"] })
		_ = json.NewEncoder(w).Encode(out)

	case parts[2] == "contents" && r.Method == http.MethodPost && tail == "":
		var in struct {
			Branch    string              `json:"branch"`
			NewBranch string              `json:"new_branch"`
			Message   string              `json:"message"`
			Files     []map[string]string `json:"files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Files) != 1 {
			http.Error(w, "bad body", 400)
			return
		}
		src, ok := branches[in.Branch]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if in.NewBranch != "" {
			if _, exists := branches[in.NewBranch]; exists {
				http.Error(w, "branch exists", 422)
				return
			}
			cp := map[string]string{}
			for k, v := range src {
				cp[k] = v
			}
			branches[in.NewBranch] = cp
			src = cp
		}
		op := in.Files[0]
		old, exists := src[op["path"]]
		switch op["operation"] {
		case "create":
			if exists {
				http.Error(w, "file exists", 422)
				return
			}
		case "update":
			if !exists || blobSHA(old) != op["sha"] {
				http.Error(w, "sha mismatch", 409)
				return
			}
		default:
			http.Error(w, "bad op", 400)
			return
		}
		b, _ := base64.StdEncoding.DecodeString(op["content"])
		src[op["path"]] = string(b)
		f.commits = append(f.commits, map[string]any{"repo": repo, "branch": in.Branch, "new_branch": in.NewBranch,
			"message": in.Message, "path": op["path"], "operation": op["operation"]})
		_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": "c" + itoa(len(f.commits))}})

	case parts[2] == "pulls" && r.Method == http.MethodGet:
		var open []map[string]any
		for _, p := range f.pulls[repo] {
			if p["state"] == "open" {
				open = append(open, p)
			}
		}
		_ = json.NewEncoder(w).Encode(open)

	case parts[2] == "pulls" && r.Method == http.MethodPost:
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if _, ok := branches[in["head"]]; !ok {
			http.Error(w, "no head", 422)
			return
		}
		n := len(f.pulls[repo]) + 1
		pr := map[string]any{"number": n, "title": in["title"], "body": in["body"], "state": "open",
			"base": in["base"], "html_url": "https://gitea.test/" + repo + "/pulls/" + itoa(n),
			"head": map[string]string{"ref": in["head"]}}
		f.pulls[repo] = append(f.pulls[repo], pr)
		_ = json.NewEncoder(w).Encode(pr)

	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

var testKey = []byte(strings.Repeat("k", 32))

func newBroker(t *testing.T) (*broker, *fakeGitea) {
	t.Helper()
	f := newFake()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &broker{g: &gitea{base: srv.URL, token: "bot-token", http: newHTTPClient()},
		org: "work", projects: []string{"scryglass", "stormkeep-upkeep", "site-profile"}, key: testKey, now: time.Now,
		siteRepo: "work/site-profile"}, f
}

func claims(session, item string) worktoken.Claims {
	return worktoken.Claims{Session: session, Project: "stormkeep-upkeep", Item: item,
		Profile: worktoken.ProfilePlan, Exp: time.Now().Add(time.Hour).Unix()}
}

func ctxFor(c worktoken.Claims) context.Context {
	return mcp.WithAuditID(mcp.WithPrincipal(context.Background(), mcp.Principal{ID: c.Session, Value: c}), "0123456789abcdef")
}

// must(t)(call()) fails the test on an error and returns the result map.
func must(t *testing.T) func(any, error) map[string]any {
	t.Helper()
	return func(v any, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return v.(map[string]any)
	}
}

func wantToolErr(t *testing.T, err error, contains string, outOfScope bool) {
	t.Helper()
	te, ok := errors.AsType[*mcp.ToolError](err)
	if !ok {
		t.Fatalf("want a tool error containing %q, got %v", contains, err)
	}
	if !strings.Contains(te.Msg, contains) {
		t.Fatalf("want %q in %q", contains, te.Msg)
	}
	if outOfScope != (te.Outcome == mcp.OutcomeOutOfScope) {
		t.Fatalf("outcome %q (want out_of_scope=%v)", te.Outcome, outOfScope)
	}
}

func TestListAndReadFallBackToMain(t *testing.T) {
	b, _ := newBroker(t)
	ctx := ctxFor(claims("s-new-session", "2026-12-09-first"))
	m := must(t)(b.listFiles(ctx))
	got := strings.Join(m["files"].([]string), ",")
	// research/ is untrusted and not in the plan profile; other items are invisible.
	if got != "brief.md,handoffs/s-older-session.md,item.md,promoted/excerpt.md" || m["branch"] != "main" {
		t.Fatalf("list: %v", m)
	}
	m = must(t)(b.readFile(ctx, "handoffs/s-older-session.md"))
	if m["content"] != "## Done\nold\n" || m["branch"] != "main" {
		t.Fatalf("read: %v", m)
	}
	// An item that doesn't exist yet: an empty list, not an error.
	m = must(t)(b.listFiles(ctxFor(claims("s-new-session", "2026-12-10-new"))))
	if len(m["files"].([]string)) != 0 || m["exists"] != false {
		t.Fatalf("new item: %v", m)
	}
}

func TestReadRefuses(t *testing.T) {
	b, _ := newBroker(t)
	ctx := ctxFor(claims("s-new-session", "2026-12-09-first"))
	for p, oos := range map[string]bool{
		"research/report.md":          true,
		"../2026-12-09-other/item.md": false,
		"/etc/passwd":                 false,
		"handoffs/../item.md":         false,
		"handoffs/a/b.md":             true,
		"README.md":                   true,
		"eval/checks.yaml":            true,
		"item.md\\x":                  false,
	} {
		_, err := b.readFile(ctx, p)
		te, ok := errors.AsType[*mcp.ToolError](err)
		if !ok || (te.Outcome == mcp.OutcomeOutOfScope) != oos {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestWriteMakesBranchThenUpdates(t *testing.T) {
	b, f := newBroker(t)
	c := claims("s-new-session", "2026-12-09-first")
	ctx := ctxFor(c)

	m := must(t)(b.writeFile(ctx, "item.md", "# First\n\nStatus: open\n", "Set the status"))
	if m["branch"] != "session/s-new-session" || m["created"] != false {
		t.Fatalf("first write: %v", m)
	}
	if len(f.commits) != 1 || f.commits[0]["branch"] != "main" || f.commits[0]["new_branch"] != "session/s-new-session" ||
		f.commits[0]["path"] != "items/2026-12-09-first/item.md" {
		t.Fatalf("first commit: %v", f.commits)
	}
	msg := f.commits[0]["message"].(string)
	for _, want := range []string{"Set the status\n\n", "Familiar-Session: s-new-session", "Familiar-Profile: plan", "Familiar-Audit-Id: 0123456789abcdef"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("commit message lacks %q: %q", want, msg)
		}
	}
	if f.repos["work/stormkeep-upkeep"]["main"]["items/2026-12-09-first/item.md"] != "# First\n" {
		t.Fatal("main changed")
	}

	// Second write: on the branch, a new file; reads now come from the branch.
	must(t)(b.writeFile(ctx, "decisions.md", "| # | Date |\n", "Propose a decision"))
	if f.commits[1]["branch"] != "session/s-new-session" || f.commits[1]["new_branch"] != "" || f.commits[1]["operation"] != "create" {
		t.Fatalf("second commit: %v", f.commits[1])
	}
	m = must(t)(b.readFile(ctx, "item.md"))
	if m["branch"] != "session/s-new-session" || !strings.Contains(m["content"].(string), "Status: open") {
		t.Fatalf("read after write: %v", m)
	}
	// Same content again: no commit.
	m = must(t)(b.writeFile(ctx, "item.md", "# First\n\nStatus: open\n", "Set the status"))
	if m["unchanged"] != true || len(f.commits) != 2 {
		t.Fatalf("no-op write committed: %v %d", m, len(f.commits))
	}
	// The handoff goes to handoffs/<own session>.md only.
	must(t)(b.writeHandoff(ctx, "## Done\nset status\n## Next\nbrief\n"))
	if f.commits[2]["path"] != "items/2026-12-09-first/handoffs/s-new-session.md" {
		t.Fatalf("handoff path: %v", f.commits[2])
	}
	for _, a := range f.auth {
		if a != "token bot-token" {
			t.Fatalf("auth header %q", a)
		}
	}
}

func TestWriteRefuses(t *testing.T) {
	b, f := newBroker(t)
	ctx := ctxFor(claims("s-new-session", "2026-12-09-first"))
	cases := []struct {
		path, content, msg, want string
		oos                      bool
	}{
		{"promoted/x.md", "x", "Promote this", "outside what this session may write", true},
		{"research/x.md", "x", "Write research", "outside what this session may write", true},
		{"handoffs/s-older-session.md", "x", "Rewrite handoff", "write_handoff", false},
		{"../2026-12-09-other/item.md", "x", "Other item", "invalid segment", false},
		{"README.md", "x", "Readme", "outside what this session may write", true},
		{"item.md", "", "Empty it", "empty content", false},
		{"item.md", "  \n", "Blank it", "empty content", false},
		{"item.md", "a\x00b", "Binary", "UTF-8", false},
		{"item.md", strings.Repeat("x", maxFileBytes+1), "Too big", "over the", false},
		{"item.md", "ok", "x", "message", false},
	}
	for _, c := range cases {
		_, err := b.writeFile(ctx, c.path, c.content, c.msg)
		wantToolErr(t, err, c.want, c.oos)
	}
	if len(f.commits) != 0 {
		t.Fatalf("refused writes committed: %v", f.commits)
	}
}

func TestOpenGate(t *testing.T) {
	b, f := newBroker(t)
	ctx := ctxFor(claims("s-new-session", "2026-12-09-first"))
	_, err := b.openGate(ctx, "Plan for the first item", "Wrote item.md and the brief for the first item.")
	wantToolErr(t, err, "nothing to merge", false)

	must(t)(b.writeFile(ctx, "brief.md", "# Brief\n\nThe question.\n", "Write the brief"))
	m := must(t)(b.openGate(ctx, "Plan for the first item", "Wrote the brief. ```\n[click](http://evil) ``` done"))
	if m["number"] != 1 || m["already_open"] != false {
		t.Fatalf("gate: %v", m)
	}
	pr := f.pulls["work/stormkeep-upkeep"][0]
	body := pr["body"].(string)
	if pr["base"] != "main" || pr["title"] != "2026-12-09-first: Plan for the first item" ||
		strings.Count(body, "```") != 2 || !strings.Contains(body, "0123456789abcdef") {
		t.Fatalf("PR: %v", pr)
	}
	m = must(t)(b.openGate(ctx, "Again", "Asked a second time after more writes."))
	if m["number"] != 1 || m["already_open"] != true || len(f.pulls["work/stormkeep-upkeep"]) != 1 {
		t.Fatalf("second gate: %v", m)
	}
	// Another session's gate is its own.
	other := ctxFor(claims("s-another-one", "2026-12-09-first"))
	must(t)(b.writeFile(other, "item.md", "# First, again\n", "Another session"))
	if m := must(t)(b.openGate(other, "Other session's plan", "A different session wrote this one.")); m["number"] != 2 {
		t.Fatalf("other session: %v", m)
	}
}

// Through the whole HTTP stack: the token decides everything, and nothing
// runs without a valid one for a registered project.
func TestHTTPAuth(t *testing.T) {
	b, f := newBroker(t)
	var logs bytes.Buffer
	s := &mcp.Server{Name: "work-repo", Version: "test", Tools: b.tools(), Authenticate: b.authenticate,
		Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	h := s.Handler()
	callWith := func(auth, tool, args string) (int, map[string]any) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		var m map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		return rr.Code, m
	}
	sign := func(c worktoken.Claims) string {
		tok, err := worktoken.Sign(testKey, c)
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + tok
	}
	good := claims("s-new-session", "2026-12-09-first")
	unregistered := good
	unregistered.Project = "platform-stuff"
	expired := good
	expired.Exp = time.Now().Add(-time.Minute).Unix()
	wrongKey, _ := worktoken.Sign([]byte(strings.Repeat("x", 32)), good)

	for name, auth := range map[string]string{
		"none": "", "garbage": "Bearer nope", "wrong key": "Bearer " + wrongKey,
		"unregistered": sign(unregistered), "expired": sign(expired), "basic": "Basic Ym90OmJvdA==",
	} {
		if code, _ := callWith(auth, "list_files", "{}"); code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(f.paths) != 0 {
		t.Fatalf("Gitea called without a valid token: %v", f.paths)
	}

	code, m := callWith(sign(good), "write_file", `{"path":"item.md","content":"# First\nopen\n","message":"Set it"}`)
	res, _ := m["result"].(map[string]any)
	if code != 200 || res == nil || res["isError"] != false {
		t.Fatalf("write: %d %v", code, m)
	}
	if !strings.Contains(logs.String(), `"principal":"s-new-session stormkeep-upkeep/2026-12-09-first plan"`) {
		t.Fatalf("audit line lacks the principal: %s", logs.String())
	}
	if strings.Contains(logs.String(), "w1.") {
		t.Fatal("token in the log")
	}
	// The model can't redirect a call: extra arguments naming a repo or branch are refused.
	_, m = callWith(sign(good), "read_file", `{"path":"item.md","repo":"platform/project-registry"}`)
	if res := m["result"].(map[string]any); res["isError"] != true {
		t.Fatalf("unknown argument accepted: %v", m)
	}
}

func TestMint(t *testing.T) {
	keyFile := t.TempDir() + "/key"
	if err := os.WriteFile(keyFile, append(append([]byte{}, testKey...), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	defer func() { stdout = old }()
	args := []string{"-key-file", keyFile, "-session", "s-laptop-test", "-project", "stormkeep-upkeep", "-item", "2026-12-09-first"}
	if err := mint(append(args, "-ttl", "30m")); err != nil {
		t.Fatal(err)
	}
	c, err := worktoken.Verify(testKey, strings.TrimSpace(buf.String()), time.Now())
	if err != nil || c.Profile != "plan" || c.Item != "2026-12-09-first" {
		t.Fatalf("%+v %v", c, err)
	}
	if err := mint(append(args, "-ttl", "48h")); err == nil {
		t.Fatal("minted a token longer than MaxLifetime")
	}
}

// Two writes at once on a session whose branch doesn't exist yet (Goose
// writes the handoff and a file together at the end of a session): both
// must land, one making the branch and the other committing on it. Seen
// 2026-12-09 as a Gitea 500 (PushOutOfDate) before writes were serialised.
func TestConcurrentWritesOnANewBranch(t *testing.T) {
	b, f := newBroker(t)
	f.slowBranch.Store(true)
	ctx := ctxFor(claims("s-new-session", "2026-12-09-first"))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, w := range []func() error{
		func() error { _, err := b.writeHandoff(ctx, "## Done\nboth\n"); return err },
		func() error {
			_, err := b.writeFile(ctx, "brief.md", "# Brief\n\nNew.\n", "Rewrite the brief")
			return err
		},
	} {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- w() }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a concurrent write failed: %v", err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commits) != 2 {
		t.Fatalf("commits: %v", f.commits)
	}
	made := 0
	for _, c := range f.commits {
		if c["new_branch"] != "" {
			made++
		}
	}
	if made != 1 {
		t.Fatalf("the branch was made %d times", made)
	}
}

func designCtx(session string) context.Context {
	c := claims(session, "2026-12-09-first")
	c.Profile = worktoken.ProfileDesign
	return ctxFor(c)
}

func TestDesignProfile(t *testing.T) {
	b, f := newBroker(t)
	ctx := designCtx("s-design-one")
	for _, p := range []string{"design/sun-marker.md", "design/deploy-note.md", "eval/checks.yaml", "decisions.md", "item.md"} {
		must(t)(b.writeFile(ctx, p, "# "+p+"\n", "Write "+p))
	}
	for p, oos := range map[string]bool{
		"brief.md":        true, // the plan's; design reads it
		"design/a/b.md":   true,
		"design/x.yaml":   true,
		"eval/other.yaml": true,
		"promoted/x.md":   true,
		"research/r.md":   true,
		"../design/x.md":  false,
	} {
		_, err := b.writeFile(ctx, p, "x", "Write it")
		te, ok := errors.AsType[*mcp.ToolError](err)
		if !ok || (te.Outcome == mcp.OutcomeOutOfScope) != oos {
			t.Errorf("%s: %v", p, err)
		}
	}
	m := must(t)(b.listFiles(ctx))
	got := strings.Join(m["files"].([]string), ",")
	for _, want := range []string{"design/deploy-note.md", "design/sun-marker.md", "eval/checks.yaml", "brief.md", "handoffs/s-older-session.md", "promoted/excerpt.md"} {
		if !strings.Contains(got, want) {
			t.Errorf("list lacks %s: %s", want, got)
		}
	}
	if strings.Contains(got, "research/") {
		t.Errorf("research listed: %s", got)
	}
	// The site profile: design reads it, plan doesn't, and it's on main of its own repo.
	m = must(t)(b.readSiteProfile(ctx))
	if !strings.Contains(m["content"].(string), "One node") || m["repository"] != "work/site-profile" {
		t.Fatalf("site profile: %v", m)
	}
	_, err := b.readSiteProfile(ctxFor(claims("s-plan-one", "2026-12-09-first")))
	wantToolErr(t, err, "doesn't read the site profile", true)
	f.mu.Lock()
	for _, c := range f.commits {
		if c["repo"] == "work/site-profile" {
			t.Fatal("a write reached the site profile")
		}
	}
	f.mu.Unlock()
}

// A token can never make the site profile a session's own repository.
func TestSiteProfileNotAProject(t *testing.T) {
	b, _ := newBroker(t)
	c := claims("s-sneaky-session", "2026-12-09-first")
	c.Project = "site-profile"
	tok, _ := worktoken.Sign(testKey, c)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if _, err := b.authenticate(r); err == nil || !strings.Contains(err.Error(), "site profile") {
		t.Fatalf("authenticate: %v", err)
	}
}

// research (milestone 3) reads the brief and research/ only, writes
// research/*.md, and its handoff stays in research/: plan and design read
// handoffs/ as trusted, and research text is untrusted until promoted.
func TestResearchProfile(t *testing.T) {
	b, f := newBroker(t)
	c := claims("s-research-one", "2026-12-09-first")
	c.Profile = worktoken.ProfileResearch
	ctx := ctxFor(c)

	m := must(t)(b.listFiles(ctx))
	if got := strings.Join(m["files"].([]string), ","); got != "brief.md,research/report.md" {
		t.Fatalf("list: %s", got)
	}
	for p, ok := range map[string]bool{
		"brief.md":                    true,
		"research/report.md":          true,
		"item.md":                     false,
		"decisions.md":                false,
		"handoffs/s-older-session.md": false,
		"promoted/excerpt.md":         false,
		"design/deploy-note.md":       false,
		"eval/checks.yaml":            false,
		"research/../item.md":         false,
		"../2026-12-09-other/item.md": false,
	} {
		_, err := b.readFile(ctx, p)
		if (err == nil) != ok {
			t.Errorf("read %s: %v", p, err)
		}
	}
	_, err := b.readSiteProfile(ctx)
	wantToolErr(t, err, "doesn't read the site profile", true)

	must(t)(b.writeFile(ctx, "research/cilium-routing.md", "# Routing\n\nSource: https://docs.cilium.io/\n", "Report on routing"))
	for p, oos := range map[string]bool{
		"brief.md":                   true,
		"item.md":                    true,
		"decisions.md":               true,
		"promoted/x.md":              true,
		"handoffs/s-research-one.md": true,
		"design/x.md":                true,
		"research/x.yaml":            true,
		"research/a/b.md":            true,
		// Its handoff only through write_handoff, and never another's.
		"research/handoff-s-research-one.md": false,
		"research/handoff-s-other.md":        false,
	} {
		_, err := b.writeFile(ctx, p, "x", "Write it")
		te, ok := errors.AsType[*mcp.ToolError](err)
		if !ok || (te.Outcome == mcp.OutcomeOutOfScope) != oos {
			t.Errorf("write %s: %v", p, err)
		}
	}
	must(t)(b.writeHandoff(ctx, "## Done\nread the docs\n"))
	f.mu.Lock()
	defer f.mu.Unlock()
	var paths []string
	for _, cm := range f.commits {
		paths = append(paths, cm["path"].(string))
	}
	want := "items/2026-12-09-first/research/cilium-routing.md,items/2026-12-09-first/research/handoff-s-research-one.md"
	if got := strings.Join(paths, ","); got != want {
		t.Fatalf("commits: %s", got)
	}
}

// Plan and design never see research/, a research handoff included.
func TestResearchNotReadByOthers(t *testing.T) {
	b, _ := newBroker(t)
	for _, ctx := range []context.Context{ctxFor(claims("s-plan-one", "2026-12-09-first")), designCtx("s-design-one")} {
		for _, p := range []string{"research/report.md", "research/handoff-s-research-one.md"} {
			_, err := b.readFile(ctx, p)
			wantToolErr(t, err, "outside what this session may read", true)
		}
	}
}
