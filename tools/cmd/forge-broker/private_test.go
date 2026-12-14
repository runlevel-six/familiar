// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHub answers repository reads from a map, for the read App only,
// and counts them.
type fakeGitHub struct {
	mu    sync.Mutex
	repos map[string]string // owner/name -> JSON
	reads int
}

func (f *fakeGitHub) server(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_read" {
			http.Error(w, "auth", 401)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads++
		if v, ok := f.repos[strings.TrimPrefix(r.URL.Path, "/repos/")]; ok {
			_, _ = w.Write([]byte(v))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestPrivacyCheck(t *testing.T) {
	const up = `{"private":true}`
	const fork = `{"private":true,"fork":true,"parent":{"full_name":"runlevel-six/ledger"}}`
	for name, tc := range map[string]struct {
		up, fork, want string
	}{
		"both private":        {up, fork, ""},
		"upstream public":     {`{"private":false}`, fork, "is not private"},
		"push copy public":    {up, `{"private":false,"fork":true,"parent":{"full_name":"runlevel-six/ledger"}}`, "push copy is not private"},
		"push copy not fork":  {up, `{"private":true,"fork":false}`, "not a fork"},
		"fork of another":     {up, `{"private":true,"fork":true,"parent":{"full_name":"someone/ledger"}}`, "not a fork"},
		"no push copy":        {up, "", "reading the push copy"},
		"upstream unreadable": {"", fork, "reading runlevel-six/ledger"},
	} {
		gh := &fakeGitHub{repos: map[string]string{}}
		if tc.up != "" {
			gh.repos["runlevel-six/ledger"] = tc.up
		}
		if tc.fork != "" {
			gh.repos["forks-org/ledger"] = tc.fork
		}
		s := gh.server(t)
		p := newPrivacyCheck(readTokens{}, s.URL, "forks-org", s.Client(), time.Now)
		err := p.confirm(context.Background(), "runlevel-six", "ledger")
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}

	// A confirmation lasts privacyTTL, then GitHub is asked again.
	gh := &fakeGitHub{repos: map[string]string{"runlevel-six/ledger": up, "forks-org/ledger": fork}}
	s := gh.server(t)
	clock := time.Now()
	p := newPrivacyCheck(readTokens{}, s.URL, "forks-org", s.Client(), func() time.Time { return clock })
	for range 3 {
		if err := p.confirm(context.Background(), "runlevel-six", "ledger"); err != nil {
			t.Fatal(err)
		}
	}
	if gh.reads != 2 {
		t.Fatalf("%d reads, want 2 (cached)", gh.reads)
	}
	gh.mu.Lock()
	gh.repos["runlevel-six/ledger"] = `{"private":false}`
	gh.mu.Unlock()
	clock = clock.Add(privacyTTL)
	if err := p.confirm(context.Background(), "runlevel-six", "ledger"); err == nil {
		t.Fatal("a stale confirmation outlived its minute")
	}
	// A refusal is never cached as a confirmation.
	gh.mu.Lock()
	gh.repos["runlevel-six/ledger"] = up
	gh.mu.Unlock()
	if err := p.confirm(context.Background(), "runlevel-six", "ledger"); err != nil {
		t.Fatal("private again:", err)
	}
}

func TestV3ProposePrivate(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	var mu sync.Mutex
	repos := map[string]string{"runlevel-six/ledger": `{"private":true}`,
		"forks-org/ledger": `{"private":true,"fork":true,"parent":{"full_name":"runlevel-six/ledger"}}`}
	opened := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/forks-org/ledger/git/ref/heads/familiar/b-1":
			// The private push copy: the read App only.
			if auth != "Bearer ghs_read" {
				http.Error(w, "not found", 404)
				return
			}
			fmt.Fprintf(w, `{"object":{"sha":%q}}`, commit)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/") && auth == "Bearer ghs_read":
			if v, ok := repos[strings.TrimPrefix(r.URL.Path, "/repos/")]; ok {
				_, _ = w.Write([]byte(v))
				return
			}
			http.NotFound(w, r)
		case r.Method == "POST" && r.URL.Path == "/repos/runlevel-six/ledger/pulls" && auth == "Bearer ghs_fork":
			opened++
			fmt.Fprintf(w, `{"html_url":"https://github.example/pull/4","head":{"sha":%q}}`, commit)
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
	call := func(private bool) (int, map[string]string) {
		j, _ := json.Marshal(map[string]any{"assignment": "b-1", "upstream": "github:runlevel-six/ledger", "branch": "familiar/b-1",
			"base_branch": "main", "commit": commit, "title": "Fix", "body": "Private text.", "private": private})
		r := httptest.NewRequest("POST", "/v3/pull", strings.NewReader(string(j)))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		var out map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if c, _ := call(true); c != http.StatusNotImplemented || opened != 0 {
		t.Fatalf("private without the read App: %d, opened %d", c, opened)
	}
	p.read = readTokens{}
	p.privacy = newPrivacyCheck(readTokens{}, gh.URL, "forks-org", gh.Client(), time.Now)
	if c, out := call(true); c != 200 || out["url"] != "https://github.example/pull/4" {
		t.Fatalf("private: %d %v", c, out)
	}
	// The repository became public: no private text goes to it. (A fresh
	// check, as after its minute.)
	mu.Lock()
	repos["runlevel-six/ledger"] = `{"private":false}`
	mu.Unlock()
	p.privacy = newPrivacyCheck(readTokens{}, gh.URL, "forks-org", gh.Client(), time.Now)
	if c, out := call(true); c != http.StatusForbidden || !strings.Contains(out["error"], "is not private") || opened != 1 {
		t.Fatalf("public upstream: %d %v, opened %d", c, out, opened)
	}
}

// Signing a private build's commits: the base commit comes from the read
// App, since the push App can't see the owner's private repository.
func TestSignPrivateBase(t *testing.T) {
	base := strings.Repeat("c", 40)
	var compared string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/repos/runlevel-six/ledger/git/ref/heads/main" && auth == "Bearer ghs_read":
			fmt.Fprintf(w, `{"object":{"sha":%q}}`, base)
		case strings.HasPrefix(r.URL.Path, "/repos/forks-org/ledger/compare/") && auth == "Bearer ghs_fork":
			compared = strings.TrimPrefix(r.URL.Path, "/repos/forks-org/ledger/compare/")
			_, _ = w.Write([]byte(`{"status":"identical"}`))
		default:
			http.Error(w, "nope", 404)
		}
	}))
	defer gh.Close()
	b := &v3Push{forksOrg: "forks-org", githubAPI: gh.URL, push: v3Tokens{"forks-org"}, read: readTokens{}, http: gh.Client()}
	if _, err := b.sign(context.Background(), "runlevel-six", "ledger", "main", "familiar/b-1", true); err == nil || !strings.Contains(err.Error(), "identical") {
		t.Fatalf("sign: %v", err)
	}
	if compared != base+"...familiar/b-1" {
		t.Fatalf("compared %q", compared)
	}
}
