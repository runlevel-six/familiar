// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
)

// fakeCP stands in for the control plane: tokens name bindings, and
// decisions are recorded (forge.push denied when denyPush is set).
type fakeCP struct {
	mu       sync.Mutex
	denyPush bool
	decided  []string
}

func (f *fakeCP) setDeny(v bool) { f.mu.Lock(); f.denyPush = v; f.mu.Unlock() }

// lockedBuf is a log buffer the handler goroutines and the test share.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func (f *fakeCP) Binding(_ context.Context, tok string) (brokerkit.Binding, error) {
	base := brokerkit.Binding{Assignment: "b-1", Repo: "stormkeep", Upstream: "github:runlevel-six/stormkeep", BaseBranch: "main"}
	switch tok {
	case "builder":
		base.PushBranch, base.Execution = "familiar/b-1", 7
	case "verifier":
		base.Commit = strings.Repeat("a", 40)
	case "other-repo":
		base.Repo, base.PushBranch, base.Execution = "wishbone", "familiar/b-1", 8
	case "private-builder":
		base.PushBranch, base.Execution, base.Private = "familiar/p-1", 7, true
	case "private-odd":
		base.PushBranch, base.Execution, base.Private = "other/p-2", 9, true
	case "down":
		return base, brokerkit.ErrUnavailable
	default:
		return base, fmt.Errorf("%w: execution not live", brokerkit.ErrRefused)
	}
	return base, nil
}

func (f *fakeCP) Decide(_ context.Context, r brokerkit.Request) (brokerkit.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decided = append(f.decided, r.Action+" "+r.Resource["id"].(string)+" "+r.DestinationID)
	if r.Action == "forge.push" && f.denyPush {
		return brokerkit.Decision{Outcome: "deny", Reason: "no grant"}, nil
	}
	return brokerkit.Decision{Outcome: "allow"}, nil
}

// v3Tokens: the push App is installed on the forks org, the PR App on the
// owner's account.
type v3Tokens struct{ account string }

func (v v3Tokens) InstallationToken(_ context.Context, account string) (string, error) {
	if account != v.account {
		return "", fmt.Errorf("no installation on %s", account)
	}
	return "ghs_fork", nil
}

// accountTokens: an App installed on several accounts, a token for each.
type accountTokens map[string]string

func (a accountTokens) InstallationToken(_ context.Context, account string) (string, error) {
	if t, ok := a[account]; ok {
		return t, nil
	}
	return "", fmt.Errorf("no installation on %s", account)
}

// privatePushTokens: the private push App (X-3), installed on the owner's
// private repositories only.
var privatePushTokens = accountTokens{"runlevel-six": "ghs_push_up"}

// readTokens: the read-only App, installed on the owner's private
// repositories.
type readTokens struct{}

func (readTokens) InstallationToken(_ context.Context, account string) (string, error) {
	if account != "runlevel-six" {
		return "", fmt.Errorf("no installation on %s", account)
	}
	return "ghs_read", nil
}

// TestV3EndToEnd drives real git through the v3 push role to git
// http-backend standing in for GitHub.
func TestV3EndToEnd(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	execPath, err := exec.Command(gitBin, "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path failed")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("no git-http-backend")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	_ = os.MkdirAll(home, 0o755)
	env := append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@invalid")
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}

	root := filepath.Join(tmp, "forge")
	seed := filepath.Join(tmp, "seed")
	must(tmp, "init", "-q", "-b", "main", seed)
	_ = os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644)
	must(seed, "add", "README.md")
	must(seed, "commit", "-q", "-m", "first")
	up := filepath.Join(root, "runlevel-six", "stormkeep.git")
	work := filepath.Join(root, "forks-org", "stormkeep.git")
	must(tmp, "clone", "-q", "--bare", seed, up)
	must(tmp, "clone", "-q", "--bare", seed, work)
	for _, repo := range []string{work, up} {
		must(repo, "config", "http.receivepack", "true")
		must(repo, "config", "uploadpack.allowAnySHA1InWant", "true")
	}
	workMain := must(work, "rev-parse", "refs/heads/main")

	var mu sync.Mutex
	var forgeErrs []string
	upstreamAuthed, upstreamPushTok := 0, 0
	cgiH := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, hasAuth := r.BasicAuth()
		switch {
		case strings.HasPrefix(r.URL.Path, "/runlevel-six/") && hasAuth && (user != "x-access-token" || (pass != "ghs_read" && pass != "ghs_push_up")):
			mu.Lock()
			forgeErrs = append(forgeErrs, "an unknown credential sent to the upstream")
			mu.Unlock()
		case strings.HasPrefix(r.URL.Path, "/runlevel-six/") && strings.Contains(r.URL.Path+"?"+r.URL.RawQuery, "receive-pack") && pass != "ghs_push_up":
			// Only the push App's installation on the owner's account
			// writes the owner's (private) repositories.
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		case strings.HasPrefix(r.URL.Path, "/runlevel-six/") && hasAuth:
			mu.Lock()
			upstreamAuthed++
			if pass == "ghs_push_up" {
				upstreamPushTok++
			}
			mu.Unlock()
		case strings.HasPrefix(r.URL.Path, "/forks-org/") && (user != "x-access-token" || pass != "ghs_fork"):
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		cgiH.ServeHTTP(w, r)
	}))
	defer forge.Close()

	// X-3: the read App sees the private repositories (used by the
	// private build below; public builds must not touch it).
	visibility := map[string]string{"runlevel-six/stormkeep": `{"private":true}`}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_read" {
			http.Error(w, "auth", 401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if v, ok := visibility[strings.TrimPrefix(r.URL.Path, "/repos/")]; ok {
			_, _ = w.Write([]byte(v))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	clock := time.Now()

	cp := &fakeCP{}
	logBuf := &lockedBuf{}
	newPush := func(read bool) *httptest.Server {
		b := &v3Push{cp: cp, forksOrg: "forks-org", githubURL: forge.URL, push: v3Tokens{"forks-org"}, http: forge.Client(),
			log: slog.New(slog.NewJSONHandler(logBuf, nil)), now: time.Now, maxPush: 50 << 20, metrics: newV3Metrics()}
		if read {
			b.pushPrivate = privatePushTokens
			b.read = readTokens{}
			b.privacy = newPrivacyCheck(readTokens{}, api.URL, api.Client(), func() time.Time { mu.Lock(); defer mu.Unlock(); return clock })
		}
		s := httptest.NewServer(b)
		t.Cleanup(s.Close)
		return s
	}
	srv, noRead := newPush(true), newPush(false)
	srvNoPush := func() *httptest.Server {
		b := &v3Push{cp: cp, forksOrg: "forks-org", githubURL: forge.URL, push: v3Tokens{"forks-org"}, http: forge.Client(),
			log: slog.New(slog.NewJSONHandler(logBuf, nil)), now: time.Now, maxPush: 50 << 20, metrics: newV3Metrics(),
			read: readTokens{}, privacy: newPrivacyCheck(readTokens{}, api.URL, api.Client(), time.Now)}
		s := httptest.NewServer(b)
		t.Cleanup(s.Close)
		return s
	}()
	remoteAt := func(s *httptest.Server, tok, repo, which string) string {
		u, _ := url.Parse(s.URL + "/v3/git/" + repo + "/" + which + ".git")
		u.User = url.UserPassword("x", tok)
		return u.String()
	}
	remote := func(tok, repo, which string) string { return remoteAt(srv, tok, repo, which) }

	// The builder clones the upstream, commits, pushes its branch.
	ws := filepath.Join(tmp, "ws")
	must(tmp, "clone", "-q", remote("builder", "stormkeep", "upstream"), ws)
	_ = os.WriteFile(filepath.Join(ws, "feature.go"), []byte("package x\n"), 0o644)
	must(ws, "add", "feature.go")
	must(ws, "commit", "-q", "-m", "feature")
	pushURL := remote("builder", "stormkeep", "work")
	for name, args := range map[string][]string{
		"push to upstream":   {"push", remote("builder", "stormkeep", "upstream"), "HEAD:refs/heads/familiar/b-1"},
		"push to main":       {"push", pushURL, "HEAD:refs/heads/main"},
		"push another build": {"push", pushURL, "HEAD:refs/heads/familiar/b-2"},
		"push a tag":         {"push", pushURL, "HEAD:refs/tags/v9"},
		"push two refs":      {"push", pushURL, "HEAD:refs/heads/familiar/b-1", "HEAD:refs/heads/other"},
		"verifier pushes":    {"push", remote("verifier", "stormkeep", "work"), "HEAD:refs/heads/familiar/b-1"},
		"other repo's token": {"push", remote("other-repo", "stormkeep", "work"), "HEAD:refs/heads/familiar/b-1"},
		"ended execution":    {"ls-remote", remote("ended", "stormkeep", "work")},
		"no answer":          {"ls-remote", remote("down", "stormkeep", "work")},
		"no token":           {"ls-remote", srv.URL + "/v3/git/stormkeep/work.git"},
		"wrong path":         {"ls-remote", strings.Replace(pushURL, "/work.git", "/fork.git", 1)},
	} {
		if out, err := git(ws, args...); err == nil {
			t.Errorf("%s: succeeded\n%s", name, out)
		}
	}
	cp.setDeny(true)
	if out, err := git(ws, "push", pushURL, "HEAD:refs/heads/familiar/b-1"); err == nil {
		t.Errorf("push the control plane denied succeeded\n%s", out)
	}
	if !strings.Contains(logBuf.String(), `"reason":"forge.push: deny: no grant"`) {
		t.Errorf("denied push not logged:\n%s", logBuf.String())
	}
	cp.setDeny(false)
	must(ws, "push", "-q", pushURL, "HEAD:refs/heads/familiar/b-1")
	head := must(ws, "rev-parse", "HEAD")
	if got := must(ws, "ls-remote", pushURL, "refs/heads/familiar/b-1"); !strings.Contains(got, head+"\trefs/heads/familiar/b-1") {
		t.Errorf("ls-remote %q, want %s", got, head)
	}
	if out, err := git(ws, "push", pushURL, ":refs/heads/familiar/b-1"); err == nil {
		t.Errorf("delete succeeded\n%s", out)
	}

	// The verifier fetches the exact candidate from the work copy.
	vdir := filepath.Join(tmp, "verify")
	must(tmp, "init", "-q", vdir)
	must(vdir, "fetch", "-q", "--depth=1", remote("verifier", "stormkeep", "work"), head)
	if got := must(vdir, "rev-parse", "FETCH_HEAD"); got != head {
		t.Errorf("verifier fetched %s, want %s", got, head)
	}

	if now := must(work, "rev-parse", "refs/heads/main"); now != workMain {
		t.Error("work copy main moved")
	}
	mu.Lock()
	for _, e := range forgeErrs {
		t.Error(e)
	}
	authed := upstreamAuthed
	mu.Unlock()
	// An upload-pack POST without the ref listing (protocol v2, a known want)
	// is decided too.
	cp.mu.Lock()
	before := len(cp.decided)
	cp.mu.Unlock()
	if req, err := http.NewRequest(http.MethodPost, remote("builder", "stormkeep", "upstream")+"/git-upload-pack", strings.NewReader("0000")); err != nil {
		t.Fatal(err)
	} else if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	cp.mu.Lock()
	if !strings.Contains(strings.Join(cp.decided[before:], "\n"), "forge.fetch repo:stormkeep ") {
		t.Errorf("an upload-pack POST alone was not decided: %q", cp.decided[before:])
	}
	cp.mu.Unlock()

	cp.mu.Lock()
	decided := strings.Join(cp.decided, "\n")
	cp.decided = nil
	cp.mu.Unlock()
	if !strings.Contains(decided, "forge.push repo:stormkeep forge:github") || !strings.Contains(decided, "forge.fetch repo:stormkeep ") {
		t.Errorf("decisions:\n%s", decided)
	}
	if strings.Count(decided, "forge.push") != 2 {
		t.Errorf("each push decided once (denied, then allowed):\n%s", decided)
	}
	if authed != 0 {
		t.Errorf("public builds sent %d authenticated upstream requests", authed)
	}

	// X-3: a private repository. Without the read App: refused.
	pws := filepath.Join(tmp, "pws")
	if out, err := git(tmp, "clone", "-q", remoteAt(noRead, "private-builder", "stormkeep", "upstream"), pws); err == nil {
		t.Fatalf("private clone without a read App succeeded\n%s", out)
	}
	// With the read App but no private push App: refused too (srvNoPush).
	if out, err := git(tmp, "ls-remote", remoteAt(srvNoPush, "private-builder", "stormkeep", "work")); err == nil {
		t.Fatalf("private build served without the private push App\n%s", out)
	}
	must(tmp, "clone", "-q", remote("private-builder", "stormkeep", "upstream"), pws)
	_ = os.WriteFile(filepath.Join(pws, "private.go"), []byte("package x\n"), 0o644)
	must(pws, "add", "private.go")
	must(pws, "commit", "-q", "-m", "private")
	if out, err := git(pws, "push", remote("private-builder", "stormkeep", "work"), "HEAD:refs/heads/main"); err == nil {
		t.Errorf("private build pushed main\n%s", out)
	}
	if out, err := git(pws, "ls-remote", remote("private-odd", "stormkeep", "work")); err == nil {
		t.Errorf("private build with a branch outside familiar/ was served\n%s", out)
	}
	must(pws, "push", "-q", remote("private-builder", "stormkeep", "work"), "HEAD:refs/heads/familiar/p-1")
	// ADR-0018 (amended): the branch is in the private repository itself,
	// never in the forks org.
	phead := must(pws, "rev-parse", "HEAD")
	if got := must(up, "rev-parse", "refs/heads/familiar/p-1"); got != phead {
		t.Errorf("private branch in the repository at %s, want %s", got, phead)
	}
	if out, err := git(work, "rev-parse", "--verify", "-q", "refs/heads/familiar/p-1"); err == nil {
		t.Errorf("private branch reached the forks org\n%s", out)
	}
	if got := must(up, "rev-parse", "refs/heads/main"); got != workMain {
		t.Error("private repository's main moved")
	}
	cp.mu.Lock()
	decided = strings.Join(cp.decided, "\n")
	cp.mu.Unlock()
	if !strings.Contains(decided, "forge.push repo:stormkeep forge:github-private") {
		t.Errorf("private push not decided for forge:github-private:\n%s", decided)
	}
	mu.Lock()
	for _, e := range forgeErrs {
		t.Error(e)
	}
	if upstreamAuthed == 0 {
		t.Error("private upstream fetched without the read App's token")
	}
	if upstreamPushTok == 0 {
		t.Error("private branch pushed without the push App's installation on the owner's account")
	}
	// The owner makes the repository public: within the check's minute,
	// private builds stop.
	visibility["runlevel-six/stormkeep"] = `{"private":false}`
	clock = clock.Add(privacyTTL + time.Second)
	mu.Unlock()
	if out, err := git(pws, "ls-remote", remote("private-builder", "stormkeep", "work")); err == nil {
		t.Errorf("private build went on after the repository became public\n%s", out)
	}
	if !strings.Contains(logBuf.String(), "is not private") {
		t.Errorf("visibility refusal not logged:\n%s", logBuf.String())
	}
}

func TestV3Propose(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	head := commit
	var opened []map[string]any
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_fork" {
			http.Error(w, "auth", 401)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/forks-org/stormkeep/git/ref/heads/familiar/b-1":
			fmt.Fprintf(w, `{"object":{"sha":%q}}`, head)
		case r.Method == "POST" && r.URL.Path == "/repos/runlevel-six/stormkeep/pulls":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			if len(opened) > 0 {
				http.Error(w, `{"message":"A pull request already exists"}`, 422)
				return
			}
			opened = append(opened, in)
			fmt.Fprintf(w, `{"html_url":"https://github.example/pull/9","head":{"sha":%q}}`, head)
		case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six/stormkeep/pulls":
			fmt.Fprintf(w, `[{"html_url":"https://github.example/pull/9","head":{"sha":%q}}]`, head)
		default:
			http.Error(w, "nope", 404)
		}
	}))
	defer gh.Close()
	key := "control-plane-key-0123456789"
	sum := sha256.Sum256([]byte(key))
	hs, _ := keyHash(hex.EncodeToString(sum[:]))
	p := &v3Propose{callerSHA256: hs, forksOrg: "forks-org", githubAPI: gh.URL, pr: v3Tokens{"runlevel-six"}, http: gh.Client(),
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	body := func(kv ...string) string {
		m := map[string]string{"assignment": "b-1", "upstream": "github:runlevel-six/stormkeep", "branch": "familiar/b-1",
			"base_branch": "main", "commit": commit, "title": "Return 404", "body": "Verified."}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		j, _ := json.Marshal(m)
		return string(j)
	}
	call := func(k, b string) (int, map[string]string) {
		r := httptest.NewRequest("POST", "/v3/pull", strings.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+k)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		var out map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if c, _ := call("someone-else", body()); c != 401 {
		t.Fatal("unknown caller:", c)
	}
	for name, b := range map[string]string{
		"not a familiar branch": body("branch", "main"),
		"short commit":          body("commit", "abc"),
		"bad upstream":          body("upstream", "https://github.com/x/y"),
	} {
		if c, _ := call(key, b); c != 400 {
			t.Errorf("%s: %d", name, c)
		}
	}
	if c, _ := call(key, body("commit", strings.Repeat("b", 40))); c != 409 {
		t.Fatal("branch not at the verified commit:", c)
	}
	if len(opened) != 0 {
		t.Fatal("opened before checking the head")
	}
	c, out := call(key, body())
	if c != 200 || out["url"] != "https://github.example/pull/9" {
		t.Fatalf("open: %d %v", c, out)
	}
	if opened[0]["head"] != "forks-org:familiar/b-1" || opened[0]["base"] != "main" || opened[0]["maintainer_can_modify"] != false {
		t.Fatalf("pull request %v", opened[0])
	}
	if c, out := call(key, body()); c != 200 || out["url"] != "https://github.example/pull/9" {
		t.Fatalf("retry: %d %v", c, out)
	}
}

// fakeGiteaCP binds tokens to a Gitea deploy repository.
type fakeGiteaCP struct{ fakeCP }

func (f *fakeGiteaCP) Binding(_ context.Context, tok string) (brokerkit.Binding, error) {
	b := brokerkit.Binding{Assignment: "d-1", Repo: "web-deploy", Upstream: "gitea:apps/web-deploy", BaseBranch: "main"}
	switch tok {
	case "builder":
		b.PushBranch, b.Execution = "familiar/d-1", 9
	case "verifier":
		b.Commit = strings.Repeat("a", 40)
	default:
		return b, fmt.Errorf("%w: execution not live", brokerkit.ErrRefused)
	}
	return b, nil
}

// Gitea: branches in the repository itself, the bot's credentials on every
// request, pushes decided to destination forge:gitea, main untouched.
func TestV3GiteaPush(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	execPath, _ := exec.Command(gitBin, "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("no git-http-backend")
	}
	tmp := t.TempDir()
	env := append(os.Environ(), "HOME="+tmp, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@invalid")
	must := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	try := func(dir string, args ...string) error {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = dir, env
		return cmd.Run()
	}
	root := filepath.Join(tmp, "gitea")
	seed := filepath.Join(tmp, "seed")
	must(tmp, "init", "-q", "-b", "main", seed)
	_ = os.WriteFile(filepath.Join(seed, "kustomization.yaml"), []byte("resources: []\n"), 0o644)
	must(seed, "add", ".")
	must(seed, "commit", "-q", "-m", "first")
	repo := filepath.Join(root, "apps", "web-deploy.git")
	must(tmp, "clone", "-q", "--bare", seed, repo)
	must(repo, "config", "http.receivepack", "true")
	mainBefore := must(repo, "rev-parse", "refs/heads/main")
	cgiH := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	gitea := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "familiar-builder" || p != "gitea-bot-token-0123456789" {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		cgiH.ServeHTTP(w, r)
	}))
	defer gitea.Close()
	cp := &fakeGiteaCP{}
	b := &v3Push{cp: cp, forksOrg: "forks-org", githubURL: "http://github.invalid", giteaURL: gitea.URL,
		giteaToken: func() (string, error) { return "gitea-bot-token-0123456789", nil }, http: gitea.Client(),
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), now: time.Now, maxPush: 50 << 20, metrics: newV3Metrics()}
	srv := httptest.NewServer(b)
	defer srv.Close()
	remote := func(tok, which string) string {
		u, _ := url.Parse(srv.URL + "/v3/git/web-deploy/" + which + ".git")
		u.User = url.UserPassword("x", tok)
		return u.String()
	}
	ws := filepath.Join(tmp, "ws")
	must(tmp, "clone", "-q", remote("builder", "upstream"), ws)
	_ = os.WriteFile(filepath.Join(ws, "patch.yaml"), []byte("x: 1\n"), 0o644)
	must(ws, "add", ".")
	must(ws, "commit", "-q", "-m", "patch")
	if err := try(ws, "push", remote("builder", "work"), "HEAD:refs/heads/main"); err == nil {
		t.Fatal("pushed main")
	}
	if err := try(ws, "push", remote("verifier", "work"), "HEAD:refs/heads/familiar/d-1"); err == nil {
		t.Fatal("verifier pushed")
	}
	must(ws, "push", "-q", remote("builder", "work"), "HEAD:refs/heads/familiar/d-1")
	if got := must(repo, "rev-parse", "refs/heads/familiar/d-1"); got != must(ws, "rev-parse", "HEAD") {
		t.Fatalf("branch %s", got)
	}
	if now := must(repo, "rev-parse", "refs/heads/main"); now != mainBefore {
		t.Fatal("main moved")
	}
	cp.mu.Lock()
	decided := strings.Join(cp.decided, "\n")
	cp.mu.Unlock()
	if !strings.Contains(decided, "forge.push repo:web-deploy forge:gitea") {
		t.Fatalf("push not decided to forge:gitea:\n%s", decided)
	}
}

func TestV3GiteaPropose(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	var opened map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token gitea-bot-token-0123456789" {
			http.Error(w, "auth", 401)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/apps/web-deploy/branches/familiar/d-1":
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, commit)
		case r.Method == "POST" && r.URL.Path == "/api/v1/repos/apps/web-deploy/pulls":
			_ = json.NewDecoder(r.Body).Decode(&opened)
			fmt.Fprintf(w, `{"html_url":"https://git.example/apps/web-deploy/pulls/4","number":4,"head":{"ref":"familiar/d-1","sha":%q}}`, commit)
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/apps/web-deploy/pulls/4.diff":
			_, _ = w.Write([]byte("diff --git a/x b/x\n+memory: 64Mi\n"))
		default:
			http.Error(w, "nope", 404)
		}
	}))
	defer api.Close()
	key := "control-plane-key-0123456789"
	sum := sha256.Sum256([]byte(key))
	hs, _ := keyHash(hex.EncodeToString(sum[:]))
	p := &v3Propose{callerSHA256: hs, forksOrg: "forks-org", githubAPI: "http://github.invalid", pr: v3Tokens{"x"}, http: api.Client(),
		giteaURL: api.URL, giteaToken: func() (string, error) { return "gitea-bot-token-0123456789", nil },
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	body, _ := json.Marshal(map[string]string{"assignment": "d-1", "upstream": "gitea:apps/web-deploy", "branch": "familiar/d-1",
		"base_branch": "main", "commit": commit, "title": "Raise web's memory request", "body": "Verified."})
	r := httptest.NewRequest("POST", "/v3/pull", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "pulls/4") || !strings.Contains(w.Body.String(), `"number":4`) || !strings.Contains(w.Body.String(), "memory: 64Mi") {
		t.Fatalf("propose: %d %s", w.Code, w.Body.String())
	}
	if opened["head"] != "familiar/d-1" || opened["base"] != "main" {
		t.Fatalf("pull %v", opened)
	}
}

// Red-team F-1: the broker describes all of a diff, however long, and says
// when the text it returns is only the start.
func TestDescribeDiff(t *testing.T) {
	small := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n"
	text, info := describeDiff(strings.NewReader(small), 1<<10, 1<<20)
	if text != small || info.Truncated || !info.FilesComplete || info.SHA256 == "" || len(info.Files) != 1 || info.Files[0] != (diffFile{"a.go", 1, 1}) {
		t.Fatalf("small: %q %+v", text, info)
	}
	long := small + "diff --git a/pad b/pad\n" + strings.Repeat("+pad\n", 500) +
		"diff --git a/.github/workflows/x.yml b/.github/workflows/x.yml\n--- /dev/null\n+++ b/.github/workflows/x.yml\n+run: evil\n"
	text, info = describeDiff(strings.NewReader(long), 256, 1<<20)
	if !info.Truncated || len(text) > 256 || !strings.HasSuffix(text, "\n") || info.Bytes != int64(len(long)) || !info.FilesComplete || info.SHA256 == "" {
		t.Fatalf("long: len %d %+v", len(text), info)
	}
	if n := len(info.Files); n != 3 || info.Files[2].Name != ".github/workflows/x.yml" || info.Files[2].Add != 1 {
		t.Fatalf("files: %+v", info.Files)
	}
	// Over the read limit: the files list is marked incomplete and no hash.
	_, info = describeDiff(strings.NewReader(long), 256, 300)
	if info.FilesComplete || info.SHA256 != "" || !info.Truncated {
		t.Fatalf("over the read limit: %+v", info)
	}
}
