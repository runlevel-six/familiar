// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
)

// signBranch recreates the commits a build pushed on top of its base through
// GitHub's Git Data API, as the push App, and points the branch at the new
// tip (D45 follow-up). GitHub signs commits an App creates through the API
// when it fills in the author itself (tested 2026-12-04), so the PR carries
// verified commits while the build pod never holds a key. Trees and messages
// are kept, so the content is the agent's byte for byte; the author becomes
// familiar-builder-push[bot].
//
// It only handles a straight line of commits from the base. Anything else
// (a merge, or a branch that doesn't descend from the base) is left as
// pushed, unsigned, and logged.
func (b *broker) signBranch(ctx context.Context, c buildtoken.Claims) (int, error) {
	owner, _, _ := strings.Cut(c.Push, "/")
	tok, err := b.push.InstallationToken(ctx, owner)
	if err != nil {
		return 0, err
	}
	api := b.apiAs(ctx, tok)

	var cmp struct {
		Status  string `json:"status"`
		Commits []struct {
			SHA     string `json:"sha"`
			Parents []struct {
				SHA string `json:"sha"`
			} `json:"parents"`
			Commit struct {
				Message string `json:"message"`
				Tree    struct {
					SHA string `json:"sha"`
				} `json:"tree"`
				Verification struct {
					Verified bool `json:"verified"`
				} `json:"verification"`
			} `json:"commit"`
		} `json:"commits"`
	}
	if err := api(http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=250", c.Push, c.Base, url.PathEscape(c.Branch)), nil, &cmp); err != nil {
		return 0, err
	}
	if cmp.Status != "ahead" || len(cmp.Commits) == 0 {
		return 0, fmt.Errorf("branch is %q of its base, not only ahead", cmp.Status)
	}
	if len(cmp.Commits) >= 250 {
		return 0, errors.New("250 or more commits: left as pushed")
	}
	parent := c.Base
	for i, cm := range cmp.Commits {
		if len(cm.Parents) != 1 || (i == 0 && cm.Parents[0].SHA != c.Base) || (i > 0 && cm.Parents[0].SHA != cmp.Commits[i-1].SHA) {
			return 0, errors.New("not a straight line of commits from the base: left as pushed")
		}
	}
	if allVerified := func() bool {
		for _, cm := range cmp.Commits {
			if !cm.Commit.Verification.Verified {
				return false
			}
		}
		return true
	}(); allVerified {
		return 0, nil // already signed (a second push of the same commits)
	}
	for _, cm := range cmp.Commits {
		var out struct {
			SHA string `json:"sha"`
		}
		// No author or committer: GitHub fills both in and signs the commit.
		if err := api(http.MethodPost, "/repos/"+c.Push+"/git/commits", map[string]any{
			"message": cm.Commit.Message, "tree": cm.Commit.Tree.SHA, "parents": []string{parent},
		}, &out); err != nil {
			return 0, err
		}
		if !isOID(out.SHA) {
			return 0, errors.New("creating a commit: no SHA")
		}
		parent = out.SHA
	}
	if err := api(http.MethodPatch, "/repos/"+c.Push+"/git/refs/heads/"+c.Branch, map[string]any{"sha": parent, "force": true}, nil); err != nil {
		return 0, err
	}
	return len(cmp.Commits), nil
}

// apiAs returns a GitHub API caller authenticated with tok (an installation
// token of the push App).
func (b *broker) apiAs(ctx context.Context, tok string) func(method, path string, in, out any) error {
	return func(method, path string, in, out any) error {
		var body io.Reader
		if in != nil {
			j, err := json.Marshal(in)
			if err != nil {
				return err
			}
			body = bytes.NewReader(j)
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.githubAPI, "/")+path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		resp, err := b.http.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("%s %s: HTTP %d: %.200s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, raw)
		}
		if out != nil {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
}
