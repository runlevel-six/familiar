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
	"sync"
	"testing"
)

// The release tag (ADR-0021 §5): only vX.Y.Z on a commit the default branch
// contains; created as an annotated tag; the same tag on the same commit is a
// retry (200, not created again); on another commit, a refusal.
func TestReleaseTag(t *testing.T) {
	onMaster, elsewhere := strings.Repeat("a", 40), strings.Repeat("c", 40)
	var mu sync.Mutex
	tags := map[string]string{} // tag -> commit
	created := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer ghs_fork" {
			http.Error(w, "no", 401)
			return
		}
		p := r.URL.Path
		switch {
		case p == "/repos/runlevel-six/tomekeeper":
			_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": "master"})
		case strings.HasPrefix(p, "/repos/runlevel-six/tomekeeper/compare/"):
			st := "diverged"
			if strings.Contains(p, onMaster) {
				st = "ahead"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": st})
		case strings.HasPrefix(p, "/repos/runlevel-six/tomekeeper/git/ref/tags/"):
			tag := strings.TrimPrefix(p, "/repos/runlevel-six/tomekeeper/git/ref/tags/")
			c, ok := tags[tag]
			if !ok {
				http.Error(w, "Not Found", 404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"type": "tag", "sha": "t" + c[1:]}})
		case strings.HasPrefix(p, "/repos/runlevel-six/tomekeeper/git/tags/t"):
			c := "a" + strings.TrimPrefix(p, "/repos/runlevel-six/tomekeeper/git/tags/t")
			for _, v := range tags {
				if v[1:] == c[1:] {
					c = v
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": c}})
		case p == "/repos/runlevel-six/tomekeeper/git/tags" && r.Method == "POST":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["type"] != "commit" || in["object"] == "" {
				http.Error(w, "bad", 422)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": strings.Repeat("e", 40)})
		case p == "/repos/runlevel-six/tomekeeper/git/refs" && r.Method == "POST":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if !strings.HasPrefix(in["ref"], "refs/tags/v") {
				t.Errorf("created a ref that isn't a release tag: %q", in["ref"])
			}
			tags[strings.TrimPrefix(in["ref"], "refs/tags/")] = onMaster
			created++
			w.WriteHeader(201)
			_, _ = io.WriteString(w, "{}")
		case p == "/repos/runlevel-six/tomekeeper/actions/runs":
			if r.URL.Query().Get("branch") != "v1.7.0" || r.URL.Query().Get("event") != "push" {
				t.Errorf("release status asked for %v", r.URL.Query())
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []map[string]string{{"name": "CI", "status": "completed", "conclusion": "success"}}})
		default:
			http.Error(w, "unhandled "+r.Method+" "+p, 404)
		}
	}))
	defer gh.Close()
	key := "control-plane-key-0123456789"
	sum := sha256.Sum256([]byte(key))
	hs, _ := keyHash(hex.EncodeToString(sum[:]))
	d := &v3Release{callerSHA256: hs, githubAPI: gh.URL, app: v3Tokens{"runlevel-six"}, http: gh.Client(),
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	tag := func(body string) (int, map[string]any) {
		r := httptest.NewRequest("POST", "/v3/tag", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	body := func(tg, c string) string {
		return `{"upstream":"github:runlevel-six/tomekeeper","tag":"` + tg + `","commit":"` + c + `","message":"v1.7.0"}`
	}
	for name, b := range map[string]string{
		"not a release tag": body("latest", onMaster),
		"a branch name":     body("refs/heads/master", onMaster),
		"short commit":      body("v1.7.0", "abc"),
		"gitea":             `{"upstream":"gitea:apps/x-deploy","tag":"v1.7.0","commit":"` + onMaster + `"}`,
	} {
		if c, _ := tag(b); c != 400 {
			t.Errorf("%s: %d", name, c)
		}
	}
	if c, out := tag(body("v1.7.0", elsewhere)); c != 409 || !strings.Contains(out["error"].(string), "not on master") {
		t.Fatalf("a commit off the default branch: %d %v", c, out)
	}
	if c, out := tag(body("v1.7.0", onMaster)); c != 200 || out["created"] != true || created != 1 {
		t.Fatalf("create: %d %v (%d)", c, out, created)
	}
	if c, out := tag(body("v1.7.0", onMaster)); c != 200 || out["created"] != false || created != 1 {
		t.Fatalf("retry: %d %v (%d)", c, out, created)
	}
	tags["v1.6.9"] = elsewhere
	if c, _ := tag(body("v1.6.9", onMaster)); c != 409 {
		t.Fatal("an existing tag on another commit was accepted:", c)
	}

	p := &v3Propose{callerSHA256: hs, githubAPI: gh.URL, pr: v3Tokens{"runlevel-six"}, http: gh.Client(),
		log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	r := httptest.NewRequest("POST", "/v3/release-status", strings.NewReader(`{"upstream":"github:runlevel-six/tomekeeper","tag":"v1.7.0"}`))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	p.serveReleaseStatus(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"conclusion":"success"`) {
		t.Fatalf("release status: %d %s", w.Code, w.Body.String())
	}
}
