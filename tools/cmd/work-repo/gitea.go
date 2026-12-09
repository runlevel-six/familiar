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
	"strings"
	"time"
)

// gitea is the few Gitea API calls the broker makes, as the work-broker bot.
// Unlike propose-change's client it isn't tied to one repository: each call
// names the work repository its session's token decided. The token never
// leaves this process.
type gitea struct {
	base  string // e.g. http://gitea.gitea.svc.cluster.local:3000
	token string
	http  *http.Client
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("gitea: HTTP %d: %s", e.Status, e.Body) }

func isNotFound(err error) bool {
	ae, ok := errors.AsType[*apiError](err)
	return ok && ae.Status == http.StatusNotFound
}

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

// repo is owner/name, already checked by the caller.
func repoPath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (g *gitea) branchExists(ctx context.Context, repo, branch string) (bool, error) {
	err := g.do(ctx, http.MethodGet, repoPath(repo)+"/branches/"+escapePath(branch), nil, nil)
	if isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

type dirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // file, dir
	Size int64  `json:"size"`
}

// list returns the entries of one directory on ref.
func (g *gitea) list(ctx context.Context, repo, dir, ref string) ([]dirEntry, error) {
	var out []dirEntry
	err := g.do(ctx, http.MethodGet, repoPath(repo)+"/contents/"+escapePath(dir)+"?ref="+url.QueryEscape(ref), nil, &out)
	return out, err
}

type fileContent struct {
	SHA     string
	Content []byte
}

func (g *gitea) file(ctx context.Context, repo, path, ref string) (*fileContent, error) {
	var out struct {
		Type     string `json:"type"`
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := g.do(ctx, http.MethodGet, repoPath(repo)+"/contents/"+escapePath(path)+"?ref="+url.QueryEscape(ref), nil, &out); err != nil {
		return nil, err
	}
	if out.Type != "file" || out.Encoding != "base64" {
		return nil, fmt.Errorf("gitea: %s is not a file", path)
	}
	b, err := base64.StdEncoding.DecodeString(out.Content)
	if err != nil {
		return nil, err
	}
	return &fileContent{SHA: out.SHA, Content: b}, nil
}

// putFile writes one file as one commit on branch. With newBranch set, the
// commit starts newBranch from branch. sha is the blob being replaced ("" to
// create the file); Gitea refuses if it moved on.
func (g *gitea) putFile(ctx context.Context, repo, branch, newBranch, path, sha, message string, content []byte) (string, error) {
	op := map[string]string{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString(content)}
	if sha != "" {
		op["operation"], op["sha"] = "update", sha
	}
	body := map[string]any{"branch": branch, "message": message, "files": []map[string]string{op}}
	if newBranch != "" {
		body["new_branch"] = newBranch
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	err := g.do(ctx, http.MethodPost, repoPath(repo)+"/contents", body, &out)
	return out.Commit.SHA, err
}

type pullRequest struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Head    struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

// openPullFor returns the open PR from head, if there is one.
func (g *gitea) openPullFor(ctx context.Context, repo, head string) (*pullRequest, error) {
	for page := 1; page <= 10; page++ {
		var out []pullRequest
		if err := g.do(ctx, http.MethodGet, repoPath(repo)+fmt.Sprintf("/pulls?state=open&limit=50&page=%d", page), nil, &out); err != nil {
			return nil, err
		}
		for i := range out {
			if out[i].Head.Ref == head {
				return &out[i], nil
			}
		}
		if len(out) < 50 {
			break
		}
	}
	return nil, nil
}

func (g *gitea) openPR(ctx context.Context, repo, head, base, title, body string) (*pullRequest, error) {
	var pr pullRequest
	err := g.do(ctx, http.MethodPost, repoPath(repo)+"/pulls", map[string]string{
		"head": head, "base": base, "title": title, "body": body,
	}, &pr)
	return &pr, err
}

func newHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second,
		// Never follow a redirect off the configured server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
