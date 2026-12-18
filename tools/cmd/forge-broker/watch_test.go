// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The watch endpoint reports a GitHub pull request's state and the check runs
// on its head, and once merged, those on its merge commit; the CI-log
// endpoint returns a job log's tail, cleaned, following GitHub's redirect to
// blob storage without the token (ADR-0021 §2–§3).
func TestWatchAndCILog(t *testing.T) {
	head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	merged := false
	blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token followed the redirect to blob storage")
		}
		_, _ = io.WriteString(w, "\uFEFF2026-12-17T14:21:24.7164410Z \x1b[36;1mrun lint\x1b[0m\n2026-12-17T14:21:25.0Z cmd/tome/user.go:34:23: G602 (gosec)\n")
	}))
	defer blob.Close()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_fork" {
			http.Error(w, "no token", 401)
			return
		}
		switch r.URL.Path {
		case "/repos/runlevel-six/tomekeeper/pulls/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": map[bool]string{false: "open", true: "closed"}[merged], "merged": merged,
				"merge_commit_sha": merge, "head": map[string]string{"sha": head}, "base": map[string]string{"ref": "master"}})
		case "/repos/runlevel-six/tomekeeper/commits/" + head + "/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]any{
				{"id": 9, "name": "Lint", "status": "completed", "conclusion": "failure"},
				{"id": 10, "name": "Build and test", "status": "completed", "conclusion": "success"}}})
		case "/repos/runlevel-six/tomekeeper/commits/" + merge + "/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]any{{"id": 11, "name": "Lint", "status": "in_progress"}}})
		case "/repos/runlevel-six/tomekeeper/actions/jobs/9/logs":
			http.Redirect(w, r, blob.URL+"/log", http.StatusFound)
		case "/repos/runlevel-six/tomekeeper/actions/jobs/8/logs":
			http.Redirect(w, r, "http://127.0.0.1:1/logs/job.txt?sig=SECRET", http.StatusFound)
		default:
			http.Error(w, "unhandled "+r.URL.Path, 404)
		}
	}))
	defer gh.Close()
	key := "control-plane-key-0123456789"
	sum := sha256.Sum256([]byte(key))
	hs, _ := keyHash(hex.EncodeToString(sum[:]))
	p := &v3Propose{callerSHA256: hs, githubAPI: gh.URL, pr: v3Tokens{"runlevel-six"}, http: gh.Client(),
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	call := func(h http.HandlerFunc, path, body, k string) (int, map[string]any) {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+k)
		w := httptest.NewRecorder()
		h(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	const req = `{"upstream":"github:runlevel-six/tomekeeper","number":1}`

	if c, _ := call(p.serveWatch, "/v3/watch", req, "someone-else"); c != 401 {
		t.Fatal("an unknown caller was served:", c)
	}
	if c, _ := call(p.serveWatch, "/v3/watch", `{"upstream":"github:runlevel-six/tomekeeper","number":0}`, key); c != 400 {
		t.Fatal("no PR number accepted:", c)
	}
	c, out := call(p.serveWatch, "/v3/watch", req, key)
	checks, _ := out["checks"].([]any)
	if c != 200 || out["state"] != "open" || out["head"] != head || len(checks) != 2 || out["base_checks"] != nil {
		t.Fatalf("open PR: %d %v", c, out)
	}
	merged = true
	c, out = call(p.serveWatch, "/v3/watch", req, key)
	base, _ := out["base_checks"].([]any)
	if c != 200 || out["merged"] != true || out["merge_commit"] != merge || len(base) != 1 {
		t.Fatalf("merged PR: %d %v", c, out)
	}

	c, out = call(p.serveCILog, "/v3/ci-log", `{"upstream":"github:runlevel-six/tomekeeper","check_run":9}`, key)
	if c != 200 || out["log"] != "run lint\ncmd/tome/user.go:34:23: G602 (gosec)" || out["truncated"] != false {
		t.Fatalf("ci log: %d %q", c, out)
	}
	// Storage that can't be reached: the reason, and its host, but never the
	// signed URL (2026-12-18).
	if c, out := call(p.serveCILog, "/v3/ci-log", `{"upstream":"github:runlevel-six/tomekeeper","check_run":8}`, key); c != 502 ||
		strings.Contains(out["error"].(string), "SECRET") || !strings.Contains(out["error"].(string), "log storage (127.0.0.1:1)") {
		t.Fatalf("unreachable storage: %d %v", c, out)
	}
	if c, _ := call(p.serveCILog, "/v3/ci-log", `{"upstream":"gitea:apps/x-deploy","check_run":9}`, key); c != 400 {
		t.Fatal("a Gitea CI log was asked for:", c)
	}
	if c, _ := call(p.serveCILog, "/v3/ci-log", `{"upstream":"github:someone/else","check_run":9}`, key); c != 502 {
		t.Fatal("a repository outside the App's installations answered:", c)
	}
}
