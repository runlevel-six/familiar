// SPDX-License-Identifier: Apache-2.0

package main

import (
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
)

const (
	cpKey  = "control-plane-key-0123456789"
	headA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mergeC = "cccccccccccccccccccccccccccccccccccccccc"
)

func cpHash(t *testing.T) [32]byte {
	sum := sha256.Sum256([]byte(cpKey))
	h, err := keyHash(hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func post(h http.Handler, path, key, body string) (int, map[string]any) {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// The merge happens only at the approved head and base, with Gitea's
// head_commit_id; a retry after success returns the same merge commit.
func TestMerge(t *testing.T) {
	var mu sync.Mutex
	head, base, merged := headA, baseB, false
	var mergeBody map[string]any
	gitea := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/apps/canary-deploy/pulls/3":
			mc := ""
			if merged {
				mc = mergeC
			}
			fmt.Fprintf(w, `{"state":%q,"merged":%v,"mergeable":true,"merge_commit_sha":%q,"head":{"ref":"familiar/b-1","sha":%q},"base":{"ref":"main"}}`,
				map[bool]string{true: "closed", false: "open"}[merged], merged, mc, head)
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/apps/canary-deploy/branches/main":
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, base)
		case r.Method == "POST" && r.URL.Path == "/api/v1/repos/apps/canary-deploy/pulls/3/merge":
			_ = json.NewDecoder(r.Body).Decode(&mergeBody)
			merged, base = true, mergeC
			w.WriteHeader(200)
		default:
			http.Error(w, "nope", 404)
		}
	}))
	defer gitea.Close()
	p := &v3Propose{callerSHA256: cpHash(t), giteaURL: gitea.URL, giteaToken: func() (string, error) { return "tok-0123456789abcdefghij", nil },
		http: gitea.Client(), log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	h := http.HandlerFunc(p.serveMerge)
	req := func(head, base string) string {
		return fmt.Sprintf(`{"upstream":"gitea:apps/canary-deploy","number":3,"head":%q,"base_head":%q,"message":"deploy"}`, head, base)
	}
	if c, _ := post(h, "/v3/merge", "wrong", req(headA, baseB)); c != 401 {
		t.Fatal("unknown caller:", c)
	}
	if c, _ := post(h, "/v3/merge", cpKey, req(strings.Repeat("d", 40), baseB)); c != 409 {
		t.Fatal("other head merged:", c)
	}
	if c, _ := post(h, "/v3/merge", cpKey, req(headA, strings.Repeat("e", 40))); c != 409 {
		t.Fatal("moved base merged:", c)
	}
	if mergeBody != nil {
		t.Fatal("merge called on a refused request")
	}
	c, out := post(h, "/v3/merge", cpKey, req(headA, baseB))
	if c != 200 || out["merge_commit"] != mergeC || mergeBody["head_commit_id"] != headA || mergeBody["Do"] != "merge" {
		t.Fatalf("merge: %d %v %v", c, out, mergeBody)
	}
	if c, out := post(h, "/v3/merge", cpKey, req(headA, baseB)); c != 200 || out["already"] != true || out["merge_commit"] != mergeC {
		t.Fatalf("retry: %d %v", c, out)
	}
	if c, out := post(http.HandlerFunc(p.servePRStatus), "/v3/pr-status", cpKey, `{"upstream":"gitea:apps/canary-deploy","number":3}`); c != 200 || out["merged"] != true || out["merge_commit"] != mergeC {
		t.Fatalf("status: %d %v", c, out)
	}
}

// The deploy role: only listed applications; sync to an exact revision and
// rollback never prune.
func TestDeployRole(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var bodies []map[string]any
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer argo-tok" {
			http.Error(w, "auth", 401)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == "POST" {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			w.WriteHeader(200)
			_, _ = w.Write([]byte("{}"))
			return
		}
		fmt.Fprintf(w, `{"status":{"sync":{"status":"Synced","revision":%q},"health":{"status":"Healthy"},"operationState":{"phase":"Succeeded"},"history":[{"id":4,"revision":%q},{"id":5,"revision":%q}]}}`, mergeC, baseB, mergeC)
	}))
	defer argo.Close()
	d := &v3Deploy{callerSHA256: cpHash(t), argoURL: argo.URL, apps: []string{"familiar-canary"},
		argoToken: func() (string, error) { return "argo-tok", nil }, http: argo.Client(), log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	if c, _ := post(d, "/v3/sync", cpKey, `{"app":"other-app","revision":"`+mergeC+`"}`); c != 403 {
		t.Fatal("unlisted app:", c)
	}
	if c, _ := post(d, "/v3/sync", cpKey, `{"app":"familiar-canary","revision":"main"}`); c != 400 {
		t.Fatal("branch as revision:", c)
	}
	c, out := post(d, "/v3/sync", cpKey, `{"app":"familiar-canary","revision":"`+mergeC+`"}`)
	if c != 200 || out["revision"] != mergeC || out["health"] != "Healthy" {
		t.Fatalf("sync: %d %v", c, out)
	}
	if c, _ := post(d, "/v3/rollback", cpKey, `{"app":"familiar-canary","id":4}`); c != 200 {
		t.Fatal("rollback:", c)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || bodies[0]["prune"] != false || bodies[1]["prune"] != false || bodies[0]["revision"] != mergeC || bodies[1]["id"] != float64(4) {
		t.Fatalf("argo bodies %v", bodies)
	}
	if !strings.Contains(strings.Join(calls, ","), "POST /api/v1/applications/familiar-canary/rollback") {
		t.Fatalf("calls %v", calls)
	}
}

// After an Argo rollback of an app tracking a branch, status.sync.revision is
// still the branch head (the broken merge); what runs is the newest history
// entry. The deploy role reports that as revision (M4.5, 2026-12-14: reporting
// the target kept Familiar re-issuing rollbacks until Argo's bounded history
// dropped the entry it rolled back to).
func TestV3DeployReportsDeployedRevision(t *testing.T) {
	const prev, broken = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"status":{"sync":{"status":"OutOfSync","revision":%q},"health":{"status":"Healthy"},"operationState":{"phase":"Succeeded"},"history":[{"id":1,"revision":%q},{"id":2,"revision":%q},{"id":3,"revision":%q}]}}`, broken, prev, broken, prev)
	}))
	defer argo.Close()
	d := &v3Deploy{callerSHA256: cpHash(t), argoURL: argo.URL, apps: []string{"familiar-canary"},
		argoToken: func() (string, error) { return "argo-tok", nil }, http: argo.Client(), log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	c, out := post(d, "/v3/app", cpKey, `{"app":"familiar-canary"}`)
	if c != 200 || out["revision"] != prev || out["target"] != broken || out["sync"] != "OutOfSync" {
		t.Fatalf("app: %d %v", c, out)
	}
}

// The Watch tier's app status (ADR-0021 §7): only listed apps, only GETs,
// with the watch token.
func TestAppStatusIsReadOnly(t *testing.T) {
	var methods []string
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer watch-tok" {
			http.Error(w, "auth", 401)
			return
		}
		methods = append(methods, r.Method+" "+r.URL.Path)
		fmt.Fprintf(w, `{"status":{"sync":{"status":"Synced","revision":%q},"health":{"status":"Healthy"},"history":[{"id":1,"revision":%q}]}}`, mergeC, mergeC)
	}))
	defer argo.Close()
	d := &v3Deploy{callerSHA256: cpHash(t), argoURL: argo.URL, apps: []string{"tomekeeper"},
		argoToken: func() (string, error) { return "watch-tok", nil }, http: argo.Client(), log: slog.New(slog.NewJSONHandler(io.Discard, nil)), metrics: newV3Metrics()}
	call := func(body string) (int, map[string]any) {
		r := httptest.NewRequest("POST", "/v3/app-status", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+cpKey)
		w := httptest.NewRecorder()
		d.serveAppStatus(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if c, _ := call(`{"app":"familiar-canary"}`); c != 403 {
		t.Fatal("an unwatched app:", c)
	}
	c, out := call(`{"app":"tomekeeper"}`)
	if c != 200 || out["revision"] != mergeC || out["health"] != "Healthy" || out["sync"] != "Synced" {
		t.Fatalf("status: %d %v", c, out)
	}
	for _, m := range methods {
		if !strings.HasPrefix(m, "GET ") {
			t.Fatalf("app status wrote to Argo: %v", methods)
		}
	}
}
