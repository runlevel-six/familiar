// SPDX-License-Identifier: Apache-2.0

package main

// v3 mode (ADR-0020): repo-read as a v3 read broker. The policy is the
// allowlist: the control plane lists its GitHub repositories (/b/repos),
// and every call is decided for repo.read on repo:<id>, with the
// repository's class as the result's. GitHub is read with the read-only
// App's installation tokens. The v2 MCP surface and its allowlist file are
// not served in this mode.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
	"github.com/runlevel-six/familiar/tools/internal/githubapp"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

// policyIndex maps a repository's lower-case owner/name to the policy's entry.
type policyIndex struct {
	mu     sync.RWMutex
	byFull map[string]brokerkit.RepoListing
}

func fullName(upstream string) (string, bool) {
	full, ok := strings.CutPrefix(upstream, "github:")
	if !ok || strings.Count(full, "/") != 1 {
		return "", false
	}
	return strings.ToLower(full), true
}

// set replaces the index and returns what to hold: each repository mapped
// to whether it must be public (a public-class repository that turns private
// on GitHub is dropped, never served as public).
func (p *policyIndex) set(repos []brokerkit.RepoListing) map[string]bool {
	by := map[string]brokerkit.RepoListing{}
	want := map[string]bool{}
	for _, r := range repos {
		full, ok := fullName(r.Upstream)
		if !ok {
			continue
		}
		by[full] = r
		want[full] = r.ContextClass == "public"
	}
	p.mu.Lock()
	p.byFull = by
	p.mu.Unlock()
	return want
}

func (p *policyIndex) get(full string) (brokerkit.RepoListing, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	r, ok := p.byFull[strings.ToLower(strings.TrimSpace(full))]
	return r, ok
}

type repoLister interface {
	Repos(ctx context.Context, executionToken string) ([]brokerkit.RepoListing, error)
}

// v3Tools wraps the store's tools: each names its repository, which decides
// the call (repo:<id>) and the result's class; list_repositories shows only
// what the calling execution may read.
func v3Tools(st *store, idx *policyIndex, cp repoLister) []brokerkit.ReadTool {
	var out []brokerkit.ReadTool
	for _, t := range st.tools() {
		t := t
		rt := brokerkit.ReadTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema, Handler: t.Handler}
		if t.Name == "search" {
			// A conversation's tools share one namespace: "search" is the
			// web search's (a duplicate name fails every shareable
			// conversation, found live 2026-12-15).
			rt.Name = "search_code"
		}
		if t.Name == "list_repositories" {
			rt.Description = "List the repositories this conversation may read, with each one's default branch, the commit held, " +
				"when it was last refreshed (every few minutes) and whether it's private."
			rt.Target = func(json.RawMessage) (string, string, error) { return "", "", nil }
			rt.Handler = func(ctx context.Context, args json.RawMessage) (any, error) {
				allowed, err := cp.Repos(ctx, brokerkit.ExecutionToken(ctx))
				if err != nil {
					return nil, mcp.Errorf("the repository list is unavailable: %v", err)
				}
				may := map[string]bool{}
				for _, r := range allowed {
					if full, ok := fullName(r.Upstream); ok {
						may[full] = true
					}
				}
				var rows []repoSummary
				private := false
				for _, r := range st.all() {
					if !may[strings.ToLower(r.Name)] {
						continue
					}
					rs := repoSummary{Repository: r.Name, Private: r.Private, Description: r.Description, DefaultBranch: r.Branch, Error: r.Err}
					if r.SHA != "" {
						rs.Commit, rs.SyncedAt, rs.Files = r.SHA, r.Synced.UTC().Format(time.RFC3339), len(r.Files)
					}
					private = private || r.Private
					rows = append(rows, rs)
				}
				return withNotes(map[string]any{"repositories": rows}, private), nil
			}
		} else {
			rt.Target = func(args json.RawMessage) (string, string, error) {
				var in struct {
					Repository string `json:"repository"`
				}
				_ = json.Unmarshal(args, &in)
				r, ok := idx.get(in.Repository)
				if !ok {
					return "", "", fmt.Errorf("%q isn't one of the policy's repositories (list_repositories shows what you may read)", in.Repository)
				}
				return "repo:" + r.ID, r.ContextClass, nil
			}
		}
		out = append(out, rt)
	}
	return out
}

func runV3(log *slog.Logger) error {
	cp, err := brokerkit.New(os.Getenv("V3_DECIDE_URL"), mcp.Env("V3_BROKER_KEY_FILE", "/secrets/v3-broker/key"))
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(os.Getenv("GITHUB_READ_APP_ID"), 10, 64)
	if err != nil || id <= 0 {
		return errors.New("GITHUB_READ_APP_ID: the read-only App's id")
	}
	pemBytes, err := os.ReadFile(mcp.Env("GITHUB_READ_APP_KEY_FILE", "/secrets/github-read-app/key.pem"))
	if err != nil {
		return fmt.Errorf("reading the read App's key: %w", err)
	}
	pk, err := githubapp.ParseKey(pemBytes)
	if err != nil {
		return err
	}
	apiURL := mcp.Env("GITHUB_API", "https://api.github.com")
	app := &githubapp.App{ID: id, Key: pk, API: apiURL, HTTP: &http.Client{Timeout: 30 * time.Second}}
	every, err := time.ParseDuration(mcp.Env("REFRESH", "5m"))
	if err != nil || every < time.Minute {
		return errors.New("REFRESH must be a duration of at least 1m")
	}
	dataDir := mcp.Env("DATA_DIR", "/data")
	if ents, err := os.ReadDir(dataDir); err == nil {
		for _, e := range ents {
			_ = os.RemoveAll(filepath.Join(dataDir, e.Name()))
		}
	}
	m := newMetrics()
	gh := &github{api: apiURL, client: newHTTPClient(), app: app, onHeaders: func(owner string, h http.Header) {
		if n, err := strconv.Atoi(h.Get("X-RateLimit-Remaining")); err == nil {
			m.Set("repo_read_rate_limit_remaining", float64(n), "owner", owner)
		}
	}}
	idx := &policyIndex{}
	st := newStore(gh, allowlist{}, dataDir, log, m)
	st.policy = func(ctx context.Context) (map[string]bool, error) {
		repos, err := cp.Repos(ctx, "")
		if err != nil {
			return nil, err
		}
		return idx.set(repos), nil
	}
	ts := &brokerkit.ToolServer{Broker: "repo-read", Action: "repo.read", ResultClass: "internal-private", CP: cp,
		Tools: v3Tools(st, idx, cp), Limiter: brokerkit.NewLimiter(600), Timeout: 45 * time.Second,
		Redact: func(v any) any {
			out, err := redact.Value(v, redact.Options{MaxString: 200 << 10})
			if err != nil {
				return map[string]string{"error": "result could not be prepared"}
			}
			return out
		}}
	mux := http.NewServeMux()
	mux.Handle("/v3/", ts.Handler())
	mux.Handle("/metrics", m.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	srv := &http.Server{Addr: mcp.Env("LISTEN", ":8080"), Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go st.run(ctx, every)
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "server", "repo-read", "mode", "v3", "version", version, "addr", srv.Addr, "app", id)
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return srv.Shutdown(shut)
}
