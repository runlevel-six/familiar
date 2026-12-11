// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// gitea is what the service does in the work repositories, as its own bot
// (session-service): list items, find a session's gate, show its diff, and
// merge it when the owner taps Merge. The bot is on the merge list of the
// work repos only; nobody but the owner may push to main.
type gitea struct {
	base  string
	org   string
	token string
	http  *http.Client
}

type giteaError struct {
	Status int
	Body   string
}

func (e *giteaError) Error() string { return fmt.Sprintf("gitea: HTTP %d: %s", e.Status, e.Body) }

func (g *gitea) do(ctx context.Context, method, path string, body any, accept string) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1"+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "token "+g.token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &giteaError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data[:min(len(data), 300)]))}
	}
	return data, nil
}

func (g *gitea) repo(project string) string {
	return "/repos/" + url.PathEscape(g.org) + "/" + url.PathEscape(project)
}

// hasFile reports whether path exists on main.
func (g *gitea) hasFile(ctx context.Context, project, path string) (bool, error) {
	_, err := g.do(ctx, http.MethodGet, g.repo(project)+"/contents/"+escapePath(path)+"?ref=main", nil, "application/json")
	var ge *giteaError
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

type entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // file, dir
	Size int64  `json:"size"`
}

// list returns a directory's entries on main (nil if it doesn't exist).
func (g *gitea) list(ctx context.Context, project, dir string) ([]entry, error) {
	data, err := g.do(ctx, http.MethodGet, g.repo(project)+"/contents/"+escapePath(dir)+"?ref=main", nil, "application/json")
	var ge *giteaError
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []entry
	return out, json.Unmarshal(data, &out)
}

// raw returns a file's bytes on main.
func (g *gitea) raw(ctx context.Context, project, path string) ([]byte, error) {
	return g.do(ctx, http.MethodGet, g.repo(project)+"/raw/"+escapePath(path)+"?ref=main", nil, "application/octet-stream")
}

// items lists the item directories on main (newest first by name).
func (g *gitea) items(ctx context.Context, project string) ([]string, error) {
	data, err := g.do(ctx, http.MethodGet, g.repo(project)+"/contents/items?ref=main", nil, "application/json")
	var ge *giteaError
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ents []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &ents); err != nil {
		return nil, err
	}
	var out []string
	for i := len(ents) - 1; i >= 0; i-- {
		if ents[i].Type == "dir" && itemRe.MatchString(ents[i].Name) {
			out = append(out, ents[i].Name)
		}
	}
	return out, nil
}

type pull struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	State     string `json:"state"`
	Merged    bool   `json:"merged"`
	Mergeable bool   `json:"mergeable"`
	HTMLURL   string `json:"html_url"`
	Head      struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
}

// gate returns the newest PR from the session's branch (open or not).
func (g *gitea) gate(ctx context.Context, project, branch string) (*pull, error) {
	for page := 1; page <= 5; page++ {
		data, err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s/pulls?state=all&sort=newest&limit=50&page=%d", g.repo(project), page), nil, "application/json")
		if err != nil {
			return nil, err
		}
		var ps []pull
		if err := json.Unmarshal(data, &ps); err != nil {
			return nil, err
		}
		for i := range ps {
			if ps[i].Head.Ref == branch {
				return &ps[i], nil
			}
		}
		if len(ps) < 50 {
			break
		}
	}
	return nil, nil
}

func (g *gitea) diff(ctx context.Context, project string, number int) (string, error) {
	data, err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d.diff", g.repo(project), number), nil, "text/plain")
	return string(data), err
}

// merge merges PR number at exactly head (Gitea refuses if the branch moved
// since the owner looked at the diff), with a message naming who merged.
func (g *gitea) merge(ctx context.Context, project string, number int, head, user, session string) error {
	return g.mergeAs(ctx, project, number, head, fmt.Sprintf("Merge gate of session %s", session),
		fmt.Sprintf("Merged in sanctum by %s (Authelia), %s.", user, time.Now().UTC().Format(time.RFC3339)), false)
}

func (g *gitea) mergeAs(ctx context.Context, project string, number int, head, title, message string, deleteBranch bool) error {
	_, err := g.do(ctx, http.MethodPost, fmt.Sprintf("%s/pulls/%d/merge", g.repo(project), number), map[string]any{
		"Do":                        "merge",
		"head_commit_id":            head,
		"merge_title_field":         title,
		"merge_message_field":       message,
		"delete_branch_after_merge": deleteBranch,
	}, "application/json")
	return err
}

// lastCommit is the newest commit on main that touched path ("" if none).
func (g *gitea) lastCommit(ctx context.Context, project, path string) (string, error) {
	data, err := g.do(ctx, http.MethodGet, g.repo(project)+"/commits?sha=main&limit=1&stat=false&verification=false&files=false&path="+url.QueryEscape(path), nil, "application/json")
	if err != nil {
		return "", err
	}
	var cs []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(data, &cs); err != nil {
		return "", err
	}
	if len(cs) == 0 {
		return "", nil
	}
	return cs[0].SHA, nil
}

// addToMain puts a new file on main the only way this bot can: a branch of
// its own from main with the one commit, a pull request, and a merge at
// exactly that commit (the bot is on main's merge list, never its push
// list). It never replaces a file: Gitea refuses to create one that exists.
// The owner's tap in sanctum is the approval; the messages name them.
func (g *gitea) addToMain(ctx context.Context, project, path string, content []byte, title, message string) (string, error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	branch := "sanctum/" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
	data, err := g.do(ctx, http.MethodPost, g.repo(project)+"/contents/"+escapePath(path), map[string]any{
		"branch": "main", "new_branch": branch, "message": title + "\n\n" + message,
		"content": base64.StdEncoding.EncodeToString(content),
	}, "application/json")
	if err != nil {
		return "", err
	}
	var put struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(data, &put); err != nil || put.Commit.SHA == "" {
		return "", fmt.Errorf("gitea: no commit for %s", path)
	}
	data, err = g.do(ctx, http.MethodPost, g.repo(project)+"/pulls", map[string]any{
		"head": branch, "base": "main", "title": title, "body": message,
	}, "application/json")
	if err != nil {
		return "", err
	}
	var pr pull
	if err := json.Unmarshal(data, &pr); err != nil || pr.Number == 0 {
		return "", errors.New("gitea: no pull request")
	}
	if err := g.mergeAs(ctx, project, pr.Number, put.Commit.SHA, title, message, true); err != nil {
		return "", err
	}
	return put.Commit.SHA, nil
}
