// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// gitea is the few Gitea API calls the broker makes, as the bot user, on one
// repository. The token never leaves this process.
type gitea struct {
	base  string // e.g. http://gitea.gitea.svc.cluster.local:3000
	owner string
	repo  string
	token string
	http  *http.Client
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("gitea: HTTP %d: %s", e.Status, e.Body) }

func (g *gitea) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+g.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &apiError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data[:min(len(data), 300)]))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (g *gitea) repoPath() string {
	return "/repos/" + url.PathEscape(g.owner) + "/" + url.PathEscape(g.repo)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

type treeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"` // blob, tree
	Size int64  `json:"size"`
}

// tree lists every file on ref (Gitea pages large trees; the app repo is small).
func (g *gitea) tree(ctx context.Context, ref string) ([]treeEntry, error) {
	var all []treeEntry
	for page := 1; page <= 20; page++ {
		var out struct {
			Tree      []treeEntry `json:"tree"`
			Truncated bool        `json:"truncated"`
		}
		q := fmt.Sprintf("/git/trees/%s?recursive=true&per_page=1000&page=%d", url.PathEscape(ref), page)
		if err := g.do(ctx, http.MethodGet, g.repoPath()+q, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Tree...)
		if !out.Truncated {
			return all, nil
		}
	}
	return all, nil
}

type fileContent struct {
	Path    string
	SHA     string
	Content []byte
}

func (g *gitea) file(ctx context.Context, path, ref string) (*fileContent, error) {
	var out struct {
		Type     string `json:"type"`
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := g.do(ctx, http.MethodGet, g.repoPath()+"/contents/"+escapePath(path)+"?ref="+url.QueryEscape(ref), nil, &out); err != nil {
		return nil, err
	}
	if out.Type != "file" || out.Encoding != "base64" {
		return nil, fmt.Errorf("gitea: %s is not a file", path)
	}
	b, err := base64.StdEncoding.DecodeString(out.Content)
	if err != nil {
		return nil, err
	}
	return &fileContent{Path: path, SHA: out.SHA, Content: b}, nil
}

type fileChange struct {
	Path    string
	SHA     string // the blob being replaced; Gitea refuses if main moved on
	Content []byte
}

// commitToNewBranch writes every change as one commit on a new branch made
// from base, in one API call.
func (g *gitea) commitToNewBranch(ctx context.Context, base, branch, message string, changes []fileChange) (string, error) {
	files := make([]map[string]string, 0, len(changes))
	for _, c := range changes {
		files = append(files, map[string]string{"operation": "update", "path": c.Path, "sha": c.SHA,
			"content": base64.StdEncoding.EncodeToString(c.Content)})
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	err := g.do(ctx, http.MethodPost, g.repoPath()+"/contents", map[string]any{
		"branch": base, "new_branch": branch, "message": message, "files": files,
	}, &out)
	return out.Commit.SHA, err
}

type pullRequest struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	HTMLURL string `json:"html_url"`
	Created string `json:"created_at"`
	Updated string `json:"updated_at"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func (g *gitea) openPR(ctx context.Context, head, base, title, body string) (*pullRequest, error) {
	var pr pullRequest
	err := g.do(ctx, http.MethodPost, g.repoPath()+"/pulls", map[string]string{
		"head": head, "base": base, "title": title, "body": body,
	}, &pr)
	return &pr, err
}

// requestReview asks users to review PR number.
func (g *gitea) requestReview(ctx context.Context, number int, users []string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("%s/pulls/%d/requested_reviewers", g.repoPath(), number),
		map[string][]string{"reviewers": users}, nil)
}

// pulls lists PRs in state (open, closed, all), newest first, up to limit.
func (g *gitea) pulls(ctx context.Context, state string, limit int) ([]pullRequest, error) {
	var out []pullRequest
	q := fmt.Sprintf("/pulls?state=%s&sort=newest&limit=%d", url.QueryEscape(state), limit)
	err := g.do(ctx, http.MethodGet, g.repoPath()+q, nil, &out)
	return out, err
}

type review struct {
	State     string `json:"state"` // APPROVED, REQUEST_CHANGES, COMMENT, PENDING
	Body      string `json:"body"`
	Submitted string `json:"submitted_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (g *gitea) reviews(ctx context.Context, number int) ([]review, error) {
	var out []review
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d/reviews", g.repoPath(), number), nil, &out)
	return out, err
}

type comment struct {
	Body    string `json:"body"`
	Created string `json:"created_at"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (g *gitea) comments(ctx context.Context, number int) ([]comment, error) {
	var out []comment
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d/comments", g.repoPath(), number), nil, &out)
	return out, err
}

func newHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second,
		// Never follow a redirect off the configured server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
