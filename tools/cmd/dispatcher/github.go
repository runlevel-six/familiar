// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// github is the dispatcher's view of GitHub, as the PR App's installation on
// the owner's account: it reads issues, labels and comments on them, reads
// files and compares branches, and opens PRs. It can't push.
type github struct {
	api    string
	tokens interface {
		InstallationToken(ctx context.Context, account string) (string, error)
	}
	account string // where the PR App is installed: the owner
	http    *http.Client
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("GitHub HTTP %d: %.300s", e.Status, e.Body) }

func (g *github) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(g.api, "/")+path, body)
	if err != nil {
		return err
	}
	tok, err := g.tokens.InstallationToken(ctx, g.account)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &apiError{resp.StatusCode, string(b)}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

type issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct{} `json:"pull_request"` // set when the "issue" is a PR
	CreatedAt   string    `json:"created_at"`
}

// approvedIssues lists open issues labelled build-approved, oldest first.
func (g *github) approvedIssues(ctx context.Context, repo string) ([]issue, error) {
	var out []issue
	err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/issues?state=open&labels="+labelApproved+"&sort=created&direction=asc&per_page=50", nil, &out)
	return out, err
}

// labelledBy returns who most recently added label to the issue.
func (g *github) labelledBy(ctx context.Context, repo string, n int, label string) (string, error) {
	var who string
	for page := 1; page <= 10; page++ {
		var events []struct {
			Event string `json:"event"`
			Label struct {
				Name string `json:"name"`
			} `json:"label"`
			Actor struct {
				Login string `json:"login"`
			} `json:"actor"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/timeline?per_page=100&page=%d", repo, n, page), nil, &events); err != nil {
			return "", err
		}
		for _, e := range events {
			if e.Event == "labeled" && e.Label.Name == label {
				who = e.Actor.Login
			}
		}
		if len(events) < 100 {
			break
		}
	}
	return who, nil
}

func (g *github) defaultBranchSHA(ctx context.Context, repo string) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.do(ctx, http.MethodGet, "/repos/"+repo, nil, &r); err != nil {
		return "", err
	}
	var c struct {
		SHA string `json:"sha"`
	}
	if err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/commits/"+url.PathEscape(r.DefaultBranch), nil, &c); err != nil {
		return "", err
	}
	if !isOID(c.SHA) {
		return "", errors.New("default branch: no commit SHA")
	}
	return c.SHA, nil
}

// file returns a file's contents at ref, or errNoFile.
var errNoFile = errors.New("no such file")

func (g *github) file(ctx context.Context, repo, path, ref string) ([]byte, error) {
	var f struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/contents/"+path+"?ref="+url.QueryEscape(ref), nil, &f)
	if ae, ok := errors.AsType[*apiError](err); ok && ae.Status == http.StatusNotFound {
		return nil, errNoFile
	}
	if err != nil {
		return nil, err
	}
	if f.Type != "file" || f.Encoding != "base64" {
		return nil, errNoFile
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
}

func (g *github) addLabels(ctx context.Context, repo string, n int, labels ...string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", repo, n), map[string]any{"labels": labels}, nil)
}

func (g *github) removeLabel(ctx context.Context, repo string, n int, label string) error {
	err := g.do(ctx, http.MethodDelete, fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo, n, url.PathEscape(label)), nil, nil)
	if ae, ok := errors.AsType[*apiError](err); ok && ae.Status == http.StatusNotFound {
		return nil // not there: fine
	}
	return err
}

func (g *github) comment(ctx context.Context, repo string, n int, body string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), map[string]any{"body": body}, nil)
}

type comparison struct {
	Status    string `json:"status"` // ahead, behind, diverged, identical
	AheadBy   int    `json:"ahead_by"`
	MergeBase struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
	Commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	} `json:"commits"`
	Files []struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
	} `json:"files"`
}

// compare compares base (a SHA in upstream) with branch on the fork.
func (g *github) compare(ctx context.Context, upstream, base, forkOwner, branch string) (*comparison, error) {
	var c comparison
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s...%s:%s?per_page=250", upstream, base, forkOwner, url.PathEscape(branch)), nil, &c)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// forkMissesWorkflows reports whether upstream has changes under
// .github/workflows/ that the fork's branch lacks. The push App has no
// workflows permission, so GitHub refuses any push carrying such a change,
// and so does its "sync fork" API (both tested 2026-12-04): the owner syncs
// the fork by hand when upstream's CI changes.
func (g *github) forkMissesWorkflows(ctx context.Context, upstream, forkOwner, branch, sha string) (bool, error) {
	var c comparison
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s:%s...%s?per_page=250", upstream, forkOwner, url.PathEscape(branch), sha), nil, &c)
	if err != nil {
		return false, err
	}
	for _, f := range c.Files {
		if strings.HasPrefix(f.Filename, ".github/workflows/") || strings.HasPrefix(f.PreviousFilename, ".github/workflows/") {
			return true, nil
		}
	}
	return false, nil
}

type pull struct {
	Number    int    `json:"number"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	Head      struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repo"`
	} `json:"head"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (p pull) hasLabel(name string) bool {
	for _, l := range p.Labels {
		if l.Name == name {
			return true
		}
	}
	return false
}

// builderPRs lists the open PRs the builder opened: from the fork, on a
// familiar/build-* branch.
func (g *github) builderPRs(ctx context.Context, upstream, forkOwner string) ([]pull, error) {
	var all []pull
	if err := g.do(ctx, http.MethodGet, "/repos/"+upstream+"/pulls?state=open&per_page=50", nil, &all); err != nil {
		return nil, err
	}
	var out []pull
	for _, p := range all {
		if p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.Owner.Login, forkOwner) && strings.HasPrefix(p.Head.Ref, "familiar/build-") {
			out = append(out, p)
		}
	}
	return out, nil
}

type checkRun struct {
	ID         int64  `json:"id"` // for GitHub Actions, also the job's ID
	Name       string `json:"name"`
	Status     string `json:"status"`     // queued, in_progress, completed
	Conclusion string `json:"conclusion"` // success, failure, skipped, ...
	HTMLURL    string `json:"html_url"`
}

// checkRuns works for public repositories with the PR App's token as it is
// (tested 2026-12-04); a private one would need "Checks: read".
func (g *github) checkRuns(ctx context.Context, repo, sha string) ([]checkRun, error) {
	var r struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/commits/"+sha+"/check-runs?per_page=100", nil, &r)
	return r.CheckRuns, err
}

func (g *github) openPR(ctx context.Context, upstream, base, head, title, body string) (int, string, error) {
	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	err := g.do(ctx, http.MethodPost, "/repos/"+upstream+"/pulls", map[string]any{
		"title": title, "head": head, "base": base, "body": body,
		// Required: the PR App has no access to the fork, so it can't grant
		// maintainers edit rights on it (tested 2026-12-04).
		"maintainer_can_modify": false,
	}, &pr)
	return pr.Number, pr.HTMLURL, err
}

func (g *github) defaultBranch(ctx context.Context, repo string) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := g.do(ctx, http.MethodGet, "/repos/"+repo, nil, &r)
	return r.DefaultBranch, err
}

// note is one piece of text the owner wrote on a PR: a comment, a review, or
// an inline review comment.
type note struct {
	Kind string // "comment", "review", "inline"
	At   string // RFC 3339, from GitHub
	Body string
	Path string // inline: the file
	Line int    // inline: the line, when GitHub has one
	// State is a review's verdict (CHANGES_REQUESTED, COMMENTED, APPROVED).
	State string
}

type ghUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// prNotes returns what the owner wrote on PR n after since (RFC 3339; "" for
// all), oldest first, and the time of the builder's own last "fix build
// pushed" comment, which marks where the previous revision's feedback ended.
func (g *github) prNotes(ctx context.Context, repo string, n int, owner, since string) ([]note, error) {
	var out []note
	var comments []struct {
		User      ghUser `json:"user"`
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, n), nil, &comments); err != nil {
		return nil, err
	}
	for _, c := range comments {
		if strings.EqualFold(c.User.Login, owner) && c.CreatedAt > since {
			out = append(out, note{Kind: "comment", At: c.CreatedAt, Body: c.Body})
		}
	}
	var reviews []struct {
		User        ghUser `json:"user"`
		Body        string `json:"body"`
		State       string `json:"state"`
		SubmittedAt string `json:"submitted_at"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo, n), nil, &reviews); err != nil {
		return nil, err
	}
	for _, r := range reviews {
		if strings.EqualFold(r.User.Login, owner) && r.SubmittedAt > since && strings.TrimSpace(r.Body) != "" {
			out = append(out, note{Kind: "review", At: r.SubmittedAt, Body: r.Body, State: r.State})
		}
	}
	var inline []struct {
		User      ghUser `json:"user"`
		Body      string `json:"body"`
		Path      string `json:"path"`
		Line      int    `json:"line"`
		Original  int    `json:"original_line"`
		CreatedAt string `json:"created_at"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repo, n), nil, &inline); err != nil {
		return nil, err
	}
	for _, c := range inline {
		if strings.EqualFold(c.User.Login, owner) && c.CreatedAt > since {
			line := c.Line
			if line == 0 {
				line = c.Original
			}
			out = append(out, note{Kind: "inline", At: c.CreatedAt, Body: c.Body, Path: c.Path, Line: line})
		}
	}
	slices.SortStableFunc(out, func(a, b note) int { return strings.Compare(a.At, b.At) })
	return out, nil
}

// lastFixPushed returns when the builder last commented that a fix build
// pushed to PR n, or "".
func (g *github) lastFixPushed(ctx context.Context, repo string, n int) (string, error) {
	var comments []struct {
		User      ghUser `json:"user"`
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, n), nil, &comments); err != nil {
		return "", err
	}
	last := ""
	for _, c := range comments {
		if c.User.Type == "Bot" && strings.HasPrefix(c.Body, fixPushedMarker) && c.CreatedAt > last {
			last = c.CreatedAt
		}
	}
	return last, nil
}

// jobLogTail returns the last lines of a GitHub Actions job's log, with the
// timestamps and terminal escapes removed. The log is served by a redirect
// to GitHub's blob storage (productionresultssa*.blob.core.windows.net);
// Go's client drops the Authorization header on that cross-host hop.
func (g *github) jobLogTail(ctx context.Context, repo string, job int64, lines int) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/jobs/%d/logs", strings.TrimRight(g.api, "/"), repo, job), nil)
	if err != nil {
		return "", err
	}
	tok, err := g.tokens.InstallationToken(ctx, g.account)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := g.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("job log: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	for i, l := range all {
		l = ansiRe.ReplaceAllString(l, "")
		l = logTimeRe.ReplaceAllString(l, "")
		all[i] = strings.TrimRight(l, "\r")
	}
	return strings.Join(all, "\n"), nil
}

var (
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	logTimeRe = regexp.MustCompile(`^\x{FEFF}?[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z ?`)
)
