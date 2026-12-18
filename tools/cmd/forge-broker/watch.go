// SPDX-License-Identifier: Apache-2.0

package main

// Watching (ADR-0021 §2–§3), propose role, read-only: what became of a pull
// request Familiar opened, and why one of its checks failed. Called only by
// the control plane (its key's hash is configured), which decides which pull
// requests and check runs it asks about: those of its own builds.
//
//	POST /v3/watch   {upstream, number, private} → state, head and merge
//	                 commits, and the check runs on each
//	POST /v3/ci-log  {upstream, check_run, private} → the tail of that check
//	                 run's job log (GitHub Actions), as untrusted text
//
// GitHub: the PR App reads a public repository's pulls, check runs and job
// logs as it is (v2, tested 2026-12-04). A private repository needs
// "Checks: read" and "Actions: read" on the read-only App (X-3). Gitea: the
// pull request's state only; its repositories run no CI.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type watchReq struct {
	Upstream string `json:"upstream"`
	Number   int    `json:"number"`
	Private  bool   `json:"private"`
}

type checkRun struct {
	ID         int64  `json:"id"` // for GitHub Actions, also the job's ID
	Name       string `json:"name"`
	Status     string `json:"status"`     // queued, in_progress, completed
	Conclusion string `json:"conclusion"` // success, failure, skipped, ...
	HTMLURL    string `json:"html_url"`
}

type watchState struct {
	State       string     `json:"state"` // open | closed
	Merged      bool       `json:"merged"`
	Head        string     `json:"head"`
	Base        string     `json:"base_ref"`
	MergeCommit string     `json:"merge_commit,omitempty"`
	Checks      []checkRun `json:"checks"`                // on the head commit
	BaseChecks  []checkRun `json:"base_checks,omitempty"` // on the merge commit, once merged
}

type ciLogReq struct {
	Upstream string `json:"upstream"`
	CheckRun int64  `json:"check_run"`
	Private  bool   `json:"private"`
}

// ciLogMax bounds the tail returned (ADR-0021 §3). 32 KiB: a failure is at the
// end, and the whole tail goes into GIDEON's context (2026-12-18: three tails of
// 64 KiB in one turn).
const ciLogMax = 32 << 10

// githubAPIFor returns an API caller for the owner's repository: the PR App
// for a public one, the read App after the privacy check for a private one.
func (p *v3Propose) githubAPIFor(ctx context.Context, owner, name string, private bool) (func(method, path string, in, out any) error, string, error) {
	src := p.pr
	if private {
		if p.read == nil || p.privacy == nil {
			return nil, "", fmt.Errorf("no read credential for private repositories")
		}
		if err := p.privacy.confirm(ctx, owner, name); err != nil {
			return nil, "", fmt.Errorf("private repository check failed: %w", err)
		}
		src = p.read
	}
	tok, err := src.InstallationToken(ctx, owner)
	if err != nil {
		return nil, "", fmt.Errorf("no credential for %s", owner)
	}
	return apiCaller(ctx, p.http, p.githubAPI, tok), tok, nil
}

func (p *v3Propose) serveWatch(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, p.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in watchReq
	if err := decodeStrict(r, &in); err != nil || in.Number <= 0 {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if m := giteaRepoRe.FindStringSubmatch(in.Upstream); m != nil {
		if p.giteaURL == "" {
			replyJSON(w, http.StatusNotImplemented, map[string]string{"error": "no Gitea configured"})
			return
		}
		st, err := p.prStatus(r.Context(), m[1]+"/"+m[2], in.Number)
		if err != nil {
			replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		replyJSON(w, http.StatusOK, watchState{State: st.State, Merged: st.Merged, Head: st.Head, Base: st.Base,
			MergeCommit: st.MergeCommit, Checks: []checkRun{}})
		return
	}
	um := upstreamRe.FindStringSubmatch(in.Upstream)
	if um == nil || um[1] != "github" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	repo := um[2] + "/" + um[3]
	api, _, err := p.githubAPIFor(r.Context(), um[2], um[3], in.Private)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	var pr struct {
		State          string `json:"state"`
		Merged         bool   `json:"merged"`
		MergeCommitSHA string `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := api(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, in.Number), nil, &pr); err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading the pull request: " + err.Error()})
		return
	}
	out := watchState{State: pr.State, Merged: pr.Merged, Head: pr.Head.SHA, Base: pr.Base.Ref}
	if out.Checks, err = checkRuns(api, repo, pr.Head.SHA); err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading checks: " + err.Error()})
		return
	}
	if pr.Merged && commitRe.MatchString(pr.MergeCommitSHA) {
		out.MergeCommit = pr.MergeCommitSHA
		if out.BaseChecks, err = checkRuns(api, repo, pr.MergeCommitSHA); err != nil {
			replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading checks: " + err.Error()})
			return
		}
	}
	replyJSON(w, http.StatusOK, out)
}

type releaseStatusReq struct {
	Upstream string `json:"upstream"`
	Tag      string `json:"tag"`
	Private  bool   `json:"private"`
}

type workflowRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HeadSHA    string `json:"head_sha"`
	HTMLURL    string `json:"html_url"`
}

// serveReleaseStatus: POST /v3/release-status (ADR-0021 §6). The workflow
// runs a release tag's push started, so the watcher can tell when the
// release (its image) is published.
func (p *v3Propose) serveReleaseStatus(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, p.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in releaseStatusReq
	if err := decodeStrict(r, &in); err != nil || !releaseTagRe.MatchString(in.Tag) {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	um := upstreamRe.FindStringSubmatch(in.Upstream)
	if um == nil || um[1] != "github" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "GitHub repositories only"})
		return
	}
	api, _, err := p.githubAPIFor(r.Context(), um[2], um[3], in.Private)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	var out struct {
		WorkflowRuns []workflowRun `json:"workflow_runs"`
	}
	if err := api(http.MethodGet, "/repos/"+um[2]+"/"+um[3]+"/actions/runs?event=push&per_page=30&branch="+url.QueryEscape(in.Tag), nil, &out); err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading workflow runs: " + err.Error()})
		return
	}
	if out.WorkflowRuns == nil {
		out.WorkflowRuns = []workflowRun{}
	}
	replyJSON(w, http.StatusOK, map[string]any{"runs": out.WorkflowRuns})
}

func checkRuns(api func(method, path string, in, out any) error, repo, sha string) ([]checkRun, error) {
	if !commitRe.MatchString(sha) {
		return []checkRun{}, nil
	}
	var r struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	if err := api(http.MethodGet, "/repos/"+repo+"/commits/"+sha+"/check-runs?per_page=100", nil, &r); err != nil {
		return nil, err
	}
	if r.CheckRuns == nil {
		r.CheckRuns = []checkRun{}
	}
	return r.CheckRuns, nil
}

func (p *v3Propose) serveCILog(w http.ResponseWriter, r *http.Request) {
	if !callerOK(r, p.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in ciLogReq
	if err := decodeStrict(r, &in); err != nil || in.CheckRun <= 0 {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	um := upstreamRe.FindStringSubmatch(in.Upstream)
	if um == nil || um[1] != "github" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "CI logs are read from GitHub repositories only"})
		return
	}
	_, tok, err := p.githubAPIFor(r.Context(), um[2], um[3], in.Private)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	text, truncated, err := p.jobLogTail(r.Context(), um[2]+"/"+um[3], in.CheckRun, tok)
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"log": text, "truncated": truncated})
}

// jobLogTail returns the last ciLogMax bytes of a GitHub Actions job's log,
// with timestamps and terminal escapes removed (from v2's dispatcher). The
// log is served by a redirect to GitHub's blob storage, a short-lived signed
// URL. The redirect is followed here, by hand and without the token: Go drops
// the Authorization header only when the host differs, and the token never
// needs to leave GitHub's API.
func (p *v3Propose) jobLogTail(ctx context.Context, repo string, job int64, tok string) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/jobs/%d/logs", strings.TrimRight(p.githubAPI, "/"), repo, job), nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	once := *p.http
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := once.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		loc, err := resp.Location()
		if err != nil || loc.Scheme != "https" && !strings.HasPrefix(p.githubAPI, "http://") {
			return "", false, fmt.Errorf("job log: unexpected redirect")
		}
		blob, err := http.NewRequestWithContext(ctx, http.MethodGet, loc.String(), nil)
		if err != nil {
			return "", false, errors.New("job log: unusable redirect")
		}
		if resp, err = once.Do(blob); err != nil {
			// Never the URL: it is signed, and it would push the reason out of
			// the bounded error the control plane keeps (2026-12-18).
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return "", false, fmt.Errorf("job log: fetching it from GitHub's log storage (%s) failed: %v", loc.Host, err)
		}
		defer resp.Body.Close()
	}
	if resp.StatusCode/100 != 2 {
		return "", false, fmt.Errorf("job log: HTTP %d (a check run that isn't a GitHub Actions job has no log)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", false, err
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	for i, l := range lines {
		l = ansiRe.ReplaceAllString(l, "")
		l = logTimeRe.ReplaceAllString(l, "")
		lines[i] = strings.TrimRight(l, "\r")
	}
	text := strings.Join(lines, "\n")
	if len(text) <= ciLogMax {
		return text, false, nil
	}
	text = text[len(text)-ciLogMax:]
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[i+1:] // start on a whole line
	}
	return strings.ToValidUTF8(text, ""), true, nil
}

var (
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	logTimeRe = regexp.MustCompile(`^\x{FEFF}?[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z ?`)
)
