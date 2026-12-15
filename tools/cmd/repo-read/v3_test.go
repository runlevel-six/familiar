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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
)

// appTokens: the read-only App's installation tokens, per owner.
type appTokens map[string]string

func (a appTokens) InstallationToken(_ context.Context, account string) (string, error) {
	if t, ok := a[strings.ToLower(account)]; ok {
		return t, nil
	}
	return "", fmt.Errorf("no installation on %s", account)
}

// v3CP: the control plane's listing and decisions.
type v3CP struct {
	mu      sync.Mutex
	all     []brokerkit.RepoListing
	allowed map[string][]string // execution token -> repo ids it may read
	decided []brokerkit.Request
}

func (c *v3CP) Repos(_ context.Context, tok string) ([]brokerkit.RepoListing, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tok == "" {
		return c.all, nil
	}
	var out []brokerkit.RepoListing
	for _, r := range c.all {
		for _, id := range c.allowed[tok] {
			if r.ID == id {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (c *v3CP) Decide(_ context.Context, r brokerkit.Request) (brokerkit.Decision, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.decided = append(c.decided, r)
	for _, id := range c.allowed[r.ExecutionToken] {
		if r.Resource["id"] == "repo:"+id {
			return brokerkit.Decision{Outcome: "allow", Execution: 1}, nil
		}
	}
	return brokerkit.Decision{Outcome: "deny"}, nil
}

func TestV3PolicyRepos(t *testing.T) {
	f, _, _ := setup(t) // the fake GitHub; its v2 store is not used
	cp := &v3CP{
		all: []brokerkit.RepoListing{
			{ID: "stormkeep", Upstream: "github:runlevel-six/stormkeep", DefaultBranch: "master", ContextClass: "public"},
			{ID: "narthex", Upstream: "github:samaritanark/narthex", DefaultBranch: "main", ContextClass: "internal-private", Private: true},
		},
		allowed: map[string][]string{"conv-a": {"stormkeep"}, "conv-p": {"stormkeep", "narthex"}},
	}
	gh := &github{api: f.srv.URL, client: f.srv.Client(), app: appTokens{"runlevel-six": "tok-rl6", "samaritanark": "tok-sark"}}
	idx := &policyIndex{}
	st := newStore(gh, allowlist{}, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)), newMetrics())
	st.policy = func(ctx context.Context) (map[string]bool, error) {
		repos, err := cp.Repos(ctx, "")
		return idx.set(repos), err
	}
	// The control plane is down at the first listing (it restarts with a
	// deploy): nothing held, and the next try comes soon.
	down := true
	st.policy = func(ctx context.Context) (map[string]bool, error) {
		if down {
			return nil, fmt.Errorf("connection refused")
		}
		repos, err := cp.Repos(ctx, "")
		return idx.set(repos), err
	}
	st.syncAll(context.Background())
	if len(st.all()) != 0 || st.nextWait(10*time.Minute) != retryAfterFailure {
		t.Fatalf("after a failed listing: %d held, next in %v", len(st.all()), st.nextWait(10*time.Minute))
	}
	down = false
	st.syncAll(context.Background())
	if len(st.all()) != 2 || st.nextWait(10*time.Minute) != 10*time.Minute {
		t.Fatalf("held %d repositories, want the policy's 2; next in %v", len(st.all()), st.nextWait(10*time.Minute))
	}

	// Names a conversation's other tools already use must not appear.
	for _, tool := range v3Tools(st, idx, cp) {
		switch tool.Name {
		case "search", "fetch", "remember", "recall", "save_document", "propose_build", "propose_skill", "use_skill", "request_research":
			t.Errorf("tool name %q collides with a conversation's own tool", tool.Name)
		}
	}
	ts := &brokerkit.ToolServer{Broker: "repo-read", Action: "repo.read", ResultClass: "internal-private", CP: cp, Tools: v3Tools(st, idx, cp)}
	srv := httptest.NewServer(ts.Handler())
	defer srv.Close()
	call := func(tok, tool string, args any) (int, map[string]any) {
		a, _ := json.Marshal(args)
		req, _ := http.NewRequest("POST", srv.URL+"/v3/call", strings.NewReader(fmt.Sprintf(`{"tool":%q,"args":%s}`, tool, a)))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}

	// A public repository: decided as repo:stormkeep, its result public.
	c, m := call("conv-a", "read_file", map[string]any{"repository": "runlevel-six/stormkeep", "path": "README.md"})
	if c != 200 || m["class"] != "public" || !strings.Contains(fmt.Sprint(m["result"]), "Stormkeep") {
		t.Fatalf("public read: %d %v", c, m)
	}
	if r := cp.decided[0]; r.Action != "repo.read" || r.Resource["id"] != "repo:stormkeep" || r.ResultClass != "public" {
		t.Fatalf("decided %+v", r)
	}
	// Another project's private repository: refused, nothing returned.
	if c, m := call("conv-a", "read_file", map[string]any{"repository": "samaritanark/narthex", "path": "docs/plan.md"}); c != 403 || m["result"] != nil {
		t.Fatalf("private read without a grant: %d %v", c, m)
	}
	// With a grant: allowed, and the result carries the repository's class.
	if c, m := call("conv-p", "read_file", map[string]any{"repository": "samaritanark/narthex", "path": "docs/plan.md"}); c != 200 || m["class"] != "internal-private" {
		t.Fatalf("private read: %d %v", c, m)
	}
	// Not in the policy: refused before anything is decided.
	n := len(cp.decided)
	if c, _ := call("conv-p", "list_files", map[string]any{"repository": "samaritanark/notallowed"}); c != 422 || len(cp.decided) != n {
		t.Fatalf("repository outside the policy: %d", c)
	}
	// The listing shows only what the execution may read.
	_, m = call("conv-a", "list_repositories", map[string]any{})
	if rows := m["result"].(map[string]any)["repositories"].([]any); len(rows) != 1 || rows[0].(map[string]any)["repository"] != "runlevel-six/stormkeep" {
		t.Fatalf("listing for conv-a: %v", m)
	}

	// The policy calls a repository public that GitHub says is private: it is
	// dropped, never served as public.
	cp.mu.Lock()
	cp.all[1].ContextClass = "public"
	cp.mu.Unlock()
	st.syncAll(context.Background())
	if _, ok := st.get("samaritanark/narthex"); ok {
		t.Fatal("a private repository held under a public class")
	}
}
