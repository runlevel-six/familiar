// SPDX-License-Identifier: Apache-2.0

package main

// Deployment effects (M4.3, ADR-0016), called only by the control plane
// (its key's hash):
//
//   propose role, Gitea only:
//     POST /v3/pr-status  a PR's state, head, base and the base branch's head
//     POST /v3/merge      merge a PR only at the approved head (atomically:
//                         Gitea's head_commit_id) and the approved base
//   deploy role (holds an Argo CD token whose project role can only get,
//   sync and roll back the allowed applications):
//     POST /v3/app        an application's sync and health, revision, history
//     POST /v3/sync       sync it to exactly one revision, never pruning
//     POST /v3/rollback   roll it back to an earlier history entry, never pruning

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// callerOK checks the control plane's bearer key.
func callerOK(r *http.Request, sum [32]byte) bool {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	got := sha256.Sum256([]byte(key))
	return r.Method == http.MethodPost && key != "" && subtle.ConstantTimeCompare(got[:], sum[:]) == 1
}

func replyJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeStrict(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// giteaCall is one Gitea API request with the bot's token.
func giteaCall(ctx context.Context, c *http.Client, base, tok, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		j, _ := json.Marshal(in)
		body = strings.NewReader(string(j))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+"/api/v1"+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "token "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %.200s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		return resp.StatusCode, json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

var giteaRepoRe = regexp.MustCompile(`^gitea:([A-Za-z0-9][A-Za-z0-9_.-]{0,38})/([A-Za-z0-9._-]{1,100})$`)

type prStatusReq struct {
	Upstream string `json:"upstream"` // gitea:<owner>/<name>
	Number   int    `json:"number"`
}

type prStatus struct {
	State       string `json:"state"` // open | closed
	Merged      bool   `json:"merged"`
	Mergeable   bool   `json:"mergeable"`
	Head        string `json:"head"`
	HeadRef     string `json:"head_ref"`
	Base        string `json:"base_ref"`
	BaseHead    string `json:"base_head"` // the base branch's current commit
	MergeCommit string `json:"merge_commit"`
}

func (p *v3Propose) prStatus(ctx context.Context, repo string, number int) (prStatus, error) {
	var out prStatus
	tok, err := p.giteaToken()
	if err != nil {
		return out, err
	}
	var pr struct {
		State          string `json:"state"`
		Merged         bool   `json:"merged"`
		Mergeable      bool   `json:"mergeable"`
		MergeCommitSHA string `json:"merge_commit_sha"`
		Head           struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if _, err := giteaCall(ctx, p.http, p.giteaURL, tok, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &pr); err != nil {
		return out, err
	}
	var br struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if _, err := giteaCall(ctx, p.http, p.giteaURL, tok, http.MethodGet, "/repos/"+repo+"/branches/"+url.PathEscape(pr.Base.Ref), nil, &br); err != nil {
		return out, err
	}
	return prStatus{State: pr.State, Merged: pr.Merged, Mergeable: pr.Mergeable, Head: pr.Head.SHA, HeadRef: pr.Head.Ref,
		Base: pr.Base.Ref, BaseHead: br.Commit.ID, MergeCommit: pr.MergeCommitSHA}, nil
}

// servePRStatus: POST /v3/pr-status.
func (p *v3Propose) servePRStatus(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, p.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in prStatusReq
	if err := decodeStrict(r, &in); err != nil || in.Number <= 0 {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	m := giteaRepoRe.FindStringSubmatch(in.Upstream)
	if m == nil || p.giteaURL == "" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "only Gitea repositories"})
		return
	}
	st, err := p.prStatus(r.Context(), m[1]+"/"+m[2], in.Number)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, st)
}

type mergeReq struct {
	Upstream string `json:"upstream"`
	Number   int    `json:"number"`
	Head     string `json:"head"`      // the approved head commit
	BaseHead string `json:"base_head"` // the approved base branch commit
	Message  string `json:"message"`
}

// serveMerge: POST /v3/merge. Refused (409) unless the PR is open at the
// approved head and its base branch is at the approved commit; Gitea's
// head_commit_id makes the head check atomic. An already-merged PR at that
// head answers with its merge commit (a retry after a lost answer).
func (p *v3Propose) serveMerge(w http.ResponseWriter, r *http.Request) {
	outcome := "refused"
	defer func() { p.metrics.Inc("forge_broker_v3_merges_total", "outcome", outcome) }()
	if !callerOK(r, p.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in mergeReq
	if err := decodeStrict(r, &in); err != nil || in.Number <= 0 || !commitRe.MatchString(in.Head) || !commitRe.MatchString(in.BaseHead) || len(in.Message) > 4000 {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	m := giteaRepoRe.FindStringSubmatch(in.Upstream)
	if m == nil || p.giteaURL == "" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "only Gitea repositories"})
		return
	}
	repo := m[1] + "/" + m[2]
	st, err := p.prStatus(r.Context(), repo, in.Number)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	switch {
	case st.Merged && st.Head == in.Head:
		outcome = "already"
		replyJSON(w, http.StatusOK, map[string]any{"merge_commit": st.MergeCommit, "already": true})
		return
	case st.State != "open" || st.Head != in.Head:
		outcome = "head_moved"
		replyJSON(w, http.StatusConflict, map[string]string{"error": "the PR is not open at the approved commit"})
		return
	case st.BaseHead != in.BaseHead:
		outcome = "base_moved"
		replyJSON(w, http.StatusConflict, map[string]string{"error": "the base branch moved since approval"})
		return
	}
	tok, err := p.giteaToken()
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "no Gitea credential"})
		return
	}
	code, err := giteaCall(r.Context(), p.http, p.giteaURL, tok, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, in.Number),
		map[string]any{"Do": "merge", "head_commit_id": in.Head, "MergeMessageField": in.Message, "delete_branch_after_merge": true}, nil)
	if err != nil {
		p.log.Error("merge", "repo", repo, "pr", in.Number, "err", err.Error())
		if code == http.StatusConflict || code == http.StatusMethodNotAllowed || code == http.StatusUnprocessableEntity {
			outcome = "conflict"
			replyJSON(w, http.StatusConflict, map[string]string{"error": "the forge refused the merge: " + err.Error()})
			return
		}
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "merge failed"})
		return
	}
	after, err := p.prStatus(r.Context(), repo, in.Number)
	if err != nil || !after.Merged {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "merged, but its state couldn't be read back"})
		return
	}
	outcome = "merged"
	p.log.Info("merged", "repo", repo, "pr", in.Number, "head", in.Head, "merge_commit", after.MergeCommit)
	replyJSON(w, http.StatusOK, map[string]any{"merge_commit": after.MergeCommit})
}

// --- deploy role: Argo CD ---

type v3Deploy struct {
	callerSHA256 [32]byte
	argoURL      string
	argoToken    func() (string, error)
	apps         []string // the applications it may touch (Argo RBAC too)
	http         *http.Client
	log          *slog.Logger
	metrics      interface{ Inc(string, ...string) }
}

type appStatus struct {
	Sync   string `json:"sync"`   // Synced | OutOfSync | Unknown
	Health string `json:"health"` // Healthy | Progressing | Degraded | ...
	// Revision is what is deployed: the newest history entry (a sync or a
	// rollback appends one). Argo's status.sync.revision is the comparison
	// target, which for an app tracking a branch is the branch head even
	// after a rollback (M4.5 found this), so it is reported as Target.
	Revision string `json:"revision"`
	Target   string `json:"target"`
	Phase    string `json:"operation_phase"` // Running | Succeeded | Failed | Error | ""
	History  []struct {
		ID       int64  `json:"id"`
		Revision string `json:"revision"`
	} `json:"history"`
}

func (d *v3Deploy) argo(ctx context.Context, method, path string, in, out any) error {
	tok, err := d.argoToken()
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		j, _ := json.Marshal(in)
		body = strings.NewReader(string(j))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(d.argoURL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("argo %s %s: HTTP %d: %.200s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (d *v3Deploy) status(ctx context.Context, app string) (appStatus, error) {
	var a struct {
		Status struct {
			Sync struct {
				Status   string `json:"status"`
				Revision string `json:"revision"`
			} `json:"sync"`
			Health struct {
				Status string `json:"status"`
			} `json:"health"`
			OperationState *struct {
				Phase string `json:"phase"`
			} `json:"operationState"`
			History []struct {
				ID       int64  `json:"id"`
				Revision string `json:"revision"`
			} `json:"history"`
		} `json:"status"`
	}
	if err := d.argo(ctx, http.MethodGet, "/api/v1/applications/"+url.PathEscape(app), nil, &a); err != nil {
		return appStatus{}, err
	}
	out := appStatus{Sync: a.Status.Sync.Status, Health: a.Status.Health.Status, Revision: a.Status.Sync.Revision, Target: a.Status.Sync.Revision}
	if n := len(a.Status.History); n > 0 {
		out.Revision = a.Status.History[n-1].Revision
	}
	if a.Status.OperationState != nil {
		out.Phase = a.Status.OperationState.Phase
	}
	for _, h := range a.Status.History {
		out.History = append(out.History, struct {
			ID       int64  `json:"id"`
			Revision string `json:"revision"`
		}{h.ID, h.Revision})
	}
	return out, nil
}

var errNotAllowedApp = errors.New("application not allowed")

func (d *v3Deploy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, d.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in struct {
		App      string `json:"app"`
		Revision string `json:"revision"`
		ID       int64  `json:"id"`
	}
	if err := decodeStrict(r, &in); err != nil || !slices.Contains(d.apps, in.App) {
		replyJSON(w, http.StatusForbidden, map[string]string{"error": errNotAllowedApp.Error()})
		return
	}
	var err error
	op := strings.TrimPrefix(r.URL.Path, "/v3/")
	switch op {
	case "app":
	case "sync":
		if !commitRe.MatchString(in.Revision) {
			replyJSON(w, http.StatusBadRequest, map[string]string{"error": "revision: a full commit id"})
			return
		}
		// Never prune: deletions stay the owner's (design §7.4).
		err = d.argo(r.Context(), http.MethodPost, "/api/v1/applications/"+url.PathEscape(in.App)+"/sync",
			map[string]any{"revision": in.Revision, "prune": false, "dryRun": false}, nil)
	case "rollback":
		if in.ID <= 0 {
			replyJSON(w, http.StatusBadRequest, map[string]string{"error": "id: a history entry"})
			return
		}
		err = d.argo(r.Context(), http.MethodPost, "/api/v1/applications/"+url.PathEscape(in.App)+"/rollback",
			map[string]any{"id": in.ID, "prune": false, "dryRun": false}, nil)
	default:
		replyJSON(w, http.StatusNotFound, map[string]string{"error": "unknown operation"})
		return
	}
	if d.metrics != nil {
		d.metrics.Inc("forge_broker_v3_deploy_total", "op", op, "ok", fmt.Sprint(err == nil))
	}
	if err != nil {
		d.log.Error("argo", "op", op, "app", in.App, "err", err.Error())
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if op != "app" {
		d.log.Info("argo", "op", op, "app", in.App, "revision", in.Revision, "id", in.ID)
	}
	st, err := d.status(r.Context(), in.App)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, st)
}

// serveAppStatus: POST /v3/app-status (ADR-0021 §7, the Watch tier). An
// application's sync and health, read with a get-only Argo token, for the
// applications in WATCH_APPS: watching an app never needs, or gets, the
// sync token.
func (d *v3Deploy) serveAppStatus(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, d.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in struct {
		App string `json:"app"`
	}
	if err := decodeStrict(r, &in); err != nil || !slices.Contains(d.apps, in.App) {
		replyJSON(w, http.StatusForbidden, map[string]string{"error": "not an application this role watches"})
		return
	}
	st, err := d.status(r.Context(), in.App)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, st)
}
