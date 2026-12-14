// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"context"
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

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

const (
	oidA = "1111111111111111111111111111111111111111"
	oidB = "2222222222222222222222222222222222222222"
	zero = "0000000000000000000000000000000000000000"
)

func TestReadCommands(t *testing.T) {
	ok := pkt(zero+" "+oidA+" refs/heads/familiar/build-1-1\x00report-status side-band-64k\n") + "0000PACK..."
	cmds, err := readCommands([]byte(ok))
	if err != nil || len(cmds) != 1 || cmds[0].ref != "refs/heads/familiar/build-1-1" || cmds[0].new != oidA {
		t.Fatalf("%v %+v", err, cmds)
	}
	for name, body := range map[string]string{
		"truncated":   pkt(oidA + " " + oidB + " refs/heads/x\n"),
		"bad length":  "zzzz",
		"bad command": pkt("hello\n") + "0000",
		"bad oid":     pkt("xyz "+oidB+" refs/heads/x\n") + "0000",
		"shallow":     pkt("shallow "+oidA+"\n") + "0000",
		"push cert":   pkt("push-cert\x00\n") + "0000",
	} {
		if _, err := readCommands([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckPush(t *testing.T) {
	b := &broker{maxPush: 1 << 20}
	branch := "familiar/build-1-1"
	for name, tt := range map[string]struct {
		body string
		ok   bool
	}{
		"create":     {pkt(zero+" "+oidA+" refs/heads/"+branch+"\x00caps\n") + "0000PACK", true},
		"update":     {pkt(oidA+" "+oidB+" refs/heads/"+branch+"\x00caps\n") + "0000PACK", true},
		"main":       {pkt(oidA+" "+oidB+" refs/heads/main\x00caps\n") + "0000PACK", false},
		"tag":        {pkt(zero+" "+oidB+" refs/tags/v1\x00caps\n") + "0000PACK", false},
		"delete":     {pkt(oidA+" "+zero+" refs/heads/"+branch+"\x00caps\n") + "0000", false},
		"two":        {pkt(zero+" "+oidA+" refs/heads/"+branch+"\x00caps\n") + pkt(zero+" "+oidB+" refs/heads/main\n") + "0000PACK", false},
		"prefix":     {pkt(zero+" "+oidA+" refs/heads/"+branch+"-x\x00caps\n") + "0000PACK", false},
		"not-branch": {pkt(zero+" "+oidA+" refs/heads/familiar/build-1-2\x00caps\n") + "0000PACK", false},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(tt.body))
		_, _, replay, _, err := b.checkPush(r, branch)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tt.ok)
			continue
		}
		if tt.ok {
			got, _ := io.ReadAll(replay)
			if string(got) != tt.body {
				t.Errorf("%s: replay differs", name)
			}
		}
	}
	// Red-team RT-07: a gzip-encoded push is checked after decompression,
	// whatever the header's case; an encoding the broker does not decode is
	// read as plain and fails to parse.
	gz := func(body string) []byte {
		var bb bytes.Buffer
		zw := gzip.NewWriter(&bb)
		_, _ = zw.Write([]byte(body))
		_ = zw.Close()
		return bb.Bytes()
	}
	mainPush := pkt(oidA+" "+oidB+" refs/heads/main\x00caps\n") + "0000PACK"
	for name, tt := range map[string]struct {
		enc  string
		body []byte
		ok   bool
	}{
		"gzip, own branch":      {"gzip", gz(pkt(oidA+" "+oidB+" refs/heads/"+branch+"\x00caps\n") + "0000PACK"), true},
		"gzip, main":            {"gzip", gz(mainPush), false},
		"GZIP, main":            {"GZIP", gz(mainPush), false},
		"x-gzip, main":          {"x-gzip", gz(mainPush), false},
		"gzip header, not gzip": {"gzip", []byte(mainPush), false},
	} {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(tt.body))
		r.Header.Set("Content-Encoding", tt.enc)
		if _, _, _, _, err := b.checkPush(r, branch); (err == nil) != tt.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tt.ok)
		}
	}
	big := &broker{maxPush: 10}
	if _, _, _, _, err := big.checkPush(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("x", 11))), branch); err == nil {
		t.Error("oversized push accepted")
	}
}

type fakeTokens struct{}

func (fakeTokens) InstallationToken(_ context.Context, account string) (string, error) {
	if account != "runlevel-six-builds" {
		return "", fmt.Errorf("no installation on %s", account)
	}
	return "ghs_fork", nil
}

// TestEndToEnd drives real git through the broker to git http-backend, which
// stands in for GitHub: the upstream must be read anonymously, the fork only
// with the push App's token.
func TestEndToEnd(t *testing.T) {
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
	os.MkdirAll(home, 0o755)
	env := append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@invalid")
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(dir string, args ...string) {
		t.Helper()
		if out, err := git(dir, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// The forge: upstream runlevel-six/stormkeep, and its fork in the forks org.
	root := filepath.Join(tmp, "forge")
	seed := filepath.Join(tmp, "seed")
	must(tmp, "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644)
	must(seed, "add", "README.md")
	must(seed, "commit", "-q", "-m", "first")
	up := filepath.Join(root, "runlevel-six", "stormkeep.git")
	fork := filepath.Join(root, "runlevel-six-builds", "stormkeep.git")
	must(tmp, "clone", "-q", "--bare", seed, up)
	must(tmp, "clone", "-q", "--bare", seed, fork)
	must(fork, "config", "http.receivepack", "true")
	forkMain, _ := git(fork, "rev-parse", "refs/heads/main")

	var mu sync.Mutex
	var forgeErrs []string
	cgiH := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, hasAuth := r.BasicAuth()
		switch {
		case strings.HasPrefix(r.URL.Path, "/runlevel-six/") && hasAuth:
			mu.Lock()
			forgeErrs = append(forgeErrs, "credential sent to the upstream")
			mu.Unlock()
		case strings.HasPrefix(r.URL.Path, "/runlevel-six-builds/") && (user != "x-access-token" || pass != "ghs_fork"):
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		cgiH.ServeHTTP(w, r)
	}))
	defer forge.Close()

	var logBuf bytes.Buffer
	b := &broker{key: testKey, githubURL: forge.URL, push: fakeTokens{}, http: forge.Client(),
		log: slog.New(slog.NewJSONHandler(&logBuf, nil)), now: time.Now, maxPush: 50 << 20, metrics: newMetrics()}
	srv := httptest.NewServer(b)
	defer srv.Close()

	tok := func(step string, exp time.Duration) string {
		s, err := buildtoken.Sign(testKey, buildtoken.Claims{Build: "stormkeep-12-1", Forge: "github",
			Upstream: "runlevel-six/stormkeep", Push: "runlevel-six-builds/stormkeep",
			Branch: "familiar/build-12-1", Step: step, Exp: time.Now().Add(exp).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	repoURL := func(token, repo string) string {
		u, _ := url.Parse(srv.URL + "/git/" + repo + ".git")
		u.User = url.UserPassword("build", token)
		return u.String()
	}
	build := tok(buildtoken.StepBuild, time.Hour)
	prefetch := tok(buildtoken.StepPrefetch, time.Hour)

	// Prefetch clones the upstream.
	work := filepath.Join(tmp, "work")
	must(tmp, "clone", "-q", repoURL(prefetch, "runlevel-six/stormkeep"), work)
	os.WriteFile(filepath.Join(work, "feature.go"), []byte("package x\n"), 0o644)
	must(work, "add", "feature.go")
	must(work, "commit", "-q", "-m", "feature")

	forkURL := repoURL(build, "runlevel-six-builds/stormkeep")
	for name, args := range map[string][]string{
		"prefetch token pushes": {"push", repoURL(prefetch, "runlevel-six-builds/stormkeep"), "HEAD:refs/heads/familiar/build-12-1"},
		"push to upstream":      {"push", repoURL(build, "runlevel-six/stormkeep"), "HEAD:refs/heads/familiar/build-12-1"},
		"push to main":          {"push", forkURL, "HEAD:refs/heads/main"},
		"push a tag":            {"push", forkURL, "HEAD:refs/tags/v9"},
		"push two refs":         {"push", forkURL, "HEAD:refs/heads/familiar/build-12-1", "HEAD:refs/heads/other"},
		"other repo":            {"push", repoURL(build, "runlevel-six/wishbone"), "HEAD:refs/heads/familiar/build-12-1"},
		"expired token":         {"clone", "-q", repoURL(tok(buildtoken.StepBuild, -time.Minute), "runlevel-six/stormkeep"), filepath.Join(tmp, "x")},
		"no token":              {"clone", "-q", srv.URL + "/git/runlevel-six/stormkeep.git", filepath.Join(tmp, "y")},
	} {
		if out, err := git(work, args...); err == nil {
			t.Errorf("%s: succeeded\n%s", name, out)
		}
	}

	// The one allowed push, then an update of the same branch.
	must(work, "push", "-q", forkURL, "HEAD:refs/heads/familiar/build-12-1")
	os.WriteFile(filepath.Join(work, "feature.go"), []byte("package x\n\nvar Y = 1\n"), 0o644)
	must(work, "commit", "-q", "-am", "more")
	must(work, "push", "-q", forkURL, "HEAD:refs/heads/familiar/build-12-1")
	if out, err := git(work, "push", forkURL, ":refs/heads/familiar/build-12-1"); err == nil {
		t.Errorf("delete succeeded\n%s", out)
	}

	// Verify reads the branch back from the fork.
	verify := tok(buildtoken.StepVerify, time.Hour)
	must(tmp, "clone", "-q", "-b", "familiar/build-12-1", repoURL(verify, "runlevel-six-builds/stormkeep"), filepath.Join(tmp, "verify"))
	if got, _ := os.ReadFile(filepath.Join(tmp, "verify", "feature.go")); !strings.Contains(string(got), "Y = 1") {
		t.Errorf("verify clone: %q", got)
	}
	if now, _ := git(fork, "rev-parse", "refs/heads/main"); now != forkMain {
		t.Error("fork main moved")
	}
	if out, _ := git(fork, "tag"); strings.TrimSpace(out) != "" {
		t.Errorf("fork has tags: %s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, e := range forgeErrs {
		t.Error(e)
	}
	var mb strings.Builder
	b.metrics.Write(&mb)
	if !strings.Contains(mb.String(), "forge_broker_refused_total 8") {
		t.Errorf("refusals not counted (8 refused attempts in this test):\n%s", mb.String())
	}
	if !strings.Contains(logBuf.String(), `"decision":"forwarded"`) || !strings.Contains(logBuf.String(), `"reason":"push: only refs/heads/familiar/build-12-1 may be updated"`) {
		t.Errorf("audit log missing lines:\n%s", logBuf.String())
	}
}
