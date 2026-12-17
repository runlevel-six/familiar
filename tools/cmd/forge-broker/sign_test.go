// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
)

const (
	baseSHA = "0000000000000000000000000000000000000b05"
	c1      = "1111111111111111111111111111111111111111"
	c2      = "2222222222222222222222222222222222222222"
)

type fakeAPI struct {
	mu      sync.Mutex
	status  string
	commits []map[string]any
	created []map[string]any
	refSet  map[string]any
}

func commit(sha, parent, msg, tree string, verified bool) map[string]any {
	return map[string]any{"sha": sha, "parents": []any{map[string]any{"sha": parent}},
		"commit": map[string]any{"message": msg, "tree": map[string]any{"sha": tree}, "verification": map[string]any{"verified": verified}}}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer ghs_fork" {
		http.Error(w, "auth", 401)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six-builds/stormkeep/compare/"+baseSHA+"...familiar/build-12-1":
		json.NewEncoder(w).Encode(map[string]any{"status": f.status, "commits": f.commits})
	case r.Method == "POST" && r.URL.Path == "/repos/runlevel-six-builds/stormkeep/git/commits":
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		f.created = append(f.created, in)
		json.NewEncoder(w).Encode(map[string]any{"sha": fmt.Sprintf("%040x", 0xabc0+len(f.created))})
	case r.Method == "PATCH" && r.URL.Path == "/repos/runlevel-six-builds/stormkeep/git/refs/heads/familiar/build-12-1":
		json.NewDecoder(r.Body).Decode(&f.refSet)
		w.Write([]byte("{}"))
	default:
		http.Error(w, "unhandled "+r.Method+" "+r.URL.Path, 500)
	}
}

func TestSignBranch(t *testing.T) {
	claims := buildtoken.Claims{Build: "stormkeep-12-1", Forge: "github", Upstream: "runlevel-six/stormkeep",
		Push: "runlevel-six-builds/stormkeep", Branch: "familiar/build-12-1", Step: "build", Base: baseSHA, Exp: time.Now().Add(time.Hour).Unix()}
	run := func(f *fakeAPI) (int, error) {
		srv := httptest.NewServer(f)
		defer srv.Close()
		b := &broker{githubAPI: srv.URL, push: fakeTokens{}, http: srv.Client(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		return b.signBranch(context.Background(), claims)
	}

	f := &fakeAPI{status: "ahead", commits: []map[string]any{
		commit(c1, baseSHA, "feat: one\n\nbody", "aaaa", false),
		commit(c2, c1, "feat: two", "bbbb", false)}}
	n, err := run(f)
	if err != nil || n != 2 {
		t.Fatalf("signed %d, %v", n, err)
	}
	// Same trees and messages (with the Assisted-by trailer), chained onto
	// the base, with no author: GitHub fills it in and signs.
	want := []struct{ msg, tree, parent string }{{"feat: one\n\nbody\n\n" + AssistedBy + "\n", "aaaa", baseSHA}, {"feat: two\n\n" + AssistedBy + "\n", "bbbb", fmt.Sprintf("%040x", 0xabc1)}}
	for i, w := range want {
		got := f.created[i]
		if got["message"] != w.msg || got["tree"] != w.tree || got["parents"].([]any)[0] != w.parent {
			t.Errorf("commit %d: %v", i, got)
		}
		if _, ok := got["author"]; ok {
			t.Errorf("commit %d sets an author: GitHub won't sign it", i)
		}
	}
	if f.refSet["sha"] != fmt.Sprintf("%040x", 0xabc2) || f.refSet["force"] != true {
		t.Errorf("ref update %v", f.refSet)
	}

	for name, f := range map[string]*fakeAPI{
		"merge commit": {status: "ahead", commits: []map[string]any{
			{"sha": c1, "parents": []any{map[string]any{"sha": baseSHA}, map[string]any{"sha": c2}}, "commit": map[string]any{"tree": map[string]any{"sha": "t"}}}}},
		"not from base": {status: "ahead", commits: []map[string]any{commit(c1, c2, "x", "t", false)}},
		"diverged":      {status: "diverged", commits: []map[string]any{commit(c1, baseSHA, "x", "t", false)}},
	} {
		if _, err := run(f); err == nil || len(f.created) != 0 || f.refSet != nil {
			t.Errorf("%s: err=%v created=%d ref=%v", name, err, len(f.created), f.refSet)
		}
	}
	signed := &fakeAPI{status: "ahead", commits: []map[string]any{commit(c1, baseSHA, "x", "t", true)}}
	if n, err := run(signed); n != 0 || err != nil || len(signed.created) != 0 {
		t.Errorf("already signed: %d %v %d", n, err, len(signed.created))
	}
}
