// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
)

// fakeGit stands in for GitHub's Git Data API on one fork.
type fakeGit struct {
	mu          sync.Mutex
	parent      string // the fork's parent
	refs        map[string]string
	calls       []string
	commits     []map[string]any
	trees       []map[string]any
	blobs       []string
	authSeen    string
	synced      int
	syncRefused bool
}

func (f *fakeGit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.authSeen = r.Header.Get("Authorization")
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	p := strings.TrimPrefix(r.URL.Path, "/repos/runlevel-six-builds/stormkeep")
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == "GET" && p == "":
		out(map[string]any{"default_branch": "master", "fork": true, "parent": map[string]any{"full_name": f.parent}})
	case r.Method == "POST" && p == "/merge-upstream":
		if f.syncRefused {
			http.Error(w, `{"message":"refusing to allow a GitHub App to create or update workflow"}`, 422)
			return
		}
		f.synced++
		out(map[string]any{"merge_type": "fast-forward"})
	case r.Method == "GET" && p == "/git/ref/heads/master":
		out(map[string]any{"object": map[string]any{"sha": f.refs["master"]}})
	case r.Method == "GET" && strings.HasPrefix(p, "/git/commits/"):
		out(map[string]any{"tree": map[string]any{"sha": "tree-of-master"}})
	case r.Method == "POST" && p == "/git/blobs":
		b, _ := base64.StdEncoding.DecodeString(in["content"].(string))
		f.blobs = append(f.blobs, string(b))
		out(map[string]any{"sha": "blobsha"})
	case r.Method == "POST" && p == "/git/trees":
		f.trees = append(f.trees, in)
		out(map[string]any{"sha": "newtree"})
	case r.Method == "POST" && p == "/git/commits":
		f.commits = append(f.commits, in)
		out(map[string]any{"sha": strings.Repeat("c", 40)})
	case r.Method == "PATCH" && strings.HasPrefix(p, "/git/refs/heads/"):
		name := strings.TrimPrefix(p, "/git/refs/heads/")
		if _, ok := f.refs[name]; !ok {
			http.Error(w, `{"message":"Reference does not exist"}`, 422)
			return
		}
		f.refs[name] = in["sha"].(string)
		out(map[string]any{})
	case r.Method == "POST" && p == "/git/refs":
		f.refs[strings.TrimPrefix(in["ref"].(string), "refs/heads/")] = in["sha"].(string)
		w.WriteHeader(201)
		out(map[string]any{})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 500)
	}
}

var dkey = []byte(strings.Repeat("d", 32))

func designBroker(t *testing.T, f *fakeGit) (*httptest.Server, *broker) {
	t.Helper()
	api := httptest.NewServer(f)
	t.Cleanup(api.Close)
	b := &broker{githubAPI: api.URL, push: fakeTokens{}, http: api.Client(), log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		now: time.Now, designKey: dkey, metrics: newMetrics()}
	srv := httptest.NewServer(http.HandlerFunc(b.serveDesign))
	t.Cleanup(srv.Close)
	return srv, b
}

func designPost(t *testing.T, url string, key []byte, c designtoken.Claims, content string) (int, string) {
	t.Helper()
	tok, err := designtoken.Sign(key, c)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(designRequest{Token: tok, Content: base64.StdEncoding.EncodeToString([]byte(content))})
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func claimsFor(content string) designtoken.Claims {
	return designtoken.Claims{Draft: "stormkeep/almanac/v3", Upstream: "runlevel-six/stormkeep", Fork: "runlevel-six-builds/stormkeep",
		Path: "docs/designs/almanac.md", Branch: "familiar/design-almanac", SHA256: designtoken.Sum([]byte(content)),
		Exp: time.Now().Add(5 * time.Minute).Unix()}
}

func TestDesignCommitsOneFileOnItsBranch(t *testing.T) {
	f := &fakeGit{parent: "runlevel-six/stormkeep", refs: map[string]string{"master": strings.Repeat("a", 40)}}
	srv, _ := designBroker(t, f)
	doc := "# Almanac\n"
	code, body := designPost(t, srv.URL, dkey, claimsFor(doc), doc)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var res designResult
	_ = json.Unmarshal([]byte(body), &res)
	if res.Base != strings.Repeat("a", 40) || res.Branch != "familiar/design-almanac" || f.refs["familiar/design-almanac"] != res.Commit {
		t.Fatalf("result %+v refs %v", res, f.refs)
	}
	// One file, at the token's path, on the fork's master tree, with no author.
	tr := f.trees[0]["tree"].([]any)
	if len(tr) != 1 || tr[0].(map[string]any)["path"] != "docs/designs/almanac.md" || f.trees[0]["base_tree"] != "tree-of-master" {
		t.Errorf("tree %v", f.trees[0])
	}
	if _, ok := f.commits[0]["author"]; ok || f.blobs[0] != doc {
		t.Errorf("commit %v blob %q", f.commits[0], f.blobs[0])
	}
	if f.synced != 1 {
		t.Errorf("fork synced %d times before committing", f.synced)
	}
	if f.authSeen != "Bearer ghs_fork" {
		t.Errorf("auth %q", f.authSeen)
	}
	// A later version updates the same branch.
	doc2 := "# Almanac v4\n"
	if code, body := designPost(t, srv.URL, dkey, claimsFor(doc2), doc2); code != 200 {
		t.Fatalf("second version: %d %s", code, body)
	}
}

func TestDesignRefusals(t *testing.T) {
	f := &fakeGit{parent: "runlevel-six/stormkeep", refs: map[string]string{"master": strings.Repeat("a", 40)}}
	srv, _ := designBroker(t, f)
	doc := "# Almanac\n"
	if code, _ := designPost(t, srv.URL, []byte(strings.Repeat("x", 32)), claimsFor(doc), doc); code != 403 {
		t.Errorf("wrong key: %d", code)
	}
	if code, _ := designPost(t, srv.URL, dkey, claimsFor(doc), "# Something else\n"); code != 403 {
		t.Errorf("content swapped: %d", code)
	}
	c := claimsFor(doc)
	c.Exp = time.Now().Add(-time.Minute).Unix()
	if code, _ := designPost(t, srv.URL, dkey, c, doc); code != 403 {
		t.Errorf("expired: %d", code)
	}
	f.syncRefused = true
	if code, body := designPost(t, srv.URL, dkey, claimsFor(doc), doc); code != 409 || !strings.Contains(body, "sync the fork") {
		t.Errorf("sync refused: %d %s", code, body)
	}
	f.syncRefused = false
	f.parent = "someone-else/stormkeep"
	if code, _ := designPost(t, srv.URL, dkey, claimsFor(doc), doc); code != 502 {
		t.Errorf("not a fork of upstream: %d", code)
	}
	if len(f.commits) != 0 {
		t.Errorf("committed despite refusals: %v", f.commits)
	}
	// Disabled without a key.
	b := &broker{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	b.serveDesign(rec, httptest.NewRequest("POST", "/design", strings.NewReader("{}")))
	if rec.Code != 404 {
		t.Errorf("no key: %d", rec.Code)
	}
}
