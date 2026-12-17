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
	"regexp"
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
	var cmp comparison
	if err := api(http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=250", c.Push, c.Base, url.PathEscape(c.Branch)), nil, &cmp); err != nil {
		return 0, err
	}
	if cmp.Status != "ahead" {
		return 0, fmt.Errorf("branch is %q of its base, not only ahead", cmp.Status)
	}
	return recreate(api, c.Push, c.Branch, c.Base, cmp.Commits)
}

type comparison struct {
	Status    string `json:"status"`
	MergeBase struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
	Commits []compared `json:"commits"`
}

type compared struct {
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
}

// recreate re-creates a straight line of commits on base through the API
// (GitHub signs them) and force-points branch at the new tip.
func recreate(api func(method, path string, in, out any) error, pushRepo, branch, base string, commits []compared) (int, error) {
	if len(commits) == 0 {
		return 0, errors.New("no commits past the base")
	}
	if len(commits) >= 250 {
		return 0, errors.New("250 or more commits: left as pushed")
	}
	for i, cm := range commits {
		if len(cm.Parents) != 1 || (i == 0 && cm.Parents[0].SHA != base) || (i > 0 && cm.Parents[0].SHA != commits[i-1].SHA) {
			return 0, errors.New("not a straight line of commits from the base: left as pushed")
		}
	}
	allVerified := true
	for _, cm := range commits {
		allVerified = allVerified && cm.Commit.Verification.Verified
	}
	if allVerified {
		return 0, nil // already signed (a second push of the same commits)
	}
	parent := base
	for _, cm := range commits {
		var out struct {
			SHA string `json:"sha"`
		}
		// No author or committer: GitHub fills both in and signs the commit.
		if err := api(http.MethodPost, "/repos/"+pushRepo+"/git/commits", map[string]any{
			"message": assisted(cm.Commit.Message), "tree": cm.Commit.Tree.SHA, "parents": []string{parent},
		}, &out); err != nil {
			return 0, err
		}
		if !isOID(out.SHA) {
			return 0, errors.New("creating a commit: no SHA")
		}
		parent = out.SHA
	}
	if err := api(http.MethodPatch, "/repos/"+pushRepo+"/git/refs/heads/"+branch, map[string]any{"sha": parent, "force": true}, nil); err != nil {
		return 0, err
	}
	return len(commits), nil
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

// AssistedBy is the trailer on every commit a builder pushes (ADR-0014
// amendment, 2026-12-17): the work is an AI's, so it never carries a DCO
// sign-off. The maintainer signs off when merging (the pull request's
// description ends with it).
const AssistedBy = "Assisted-by: Familiar (GIDEON)"

// assisted drops any Signed-off-by line from a builder's commit message
// (a sign-off is a person's statement, which an AI can't make) and ends it
// with the AssistedBy trailer, in the final trailer paragraph.
func assisted(msg string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(msg, "\n"), "\n") {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "signed-off-by:") {
			keep = append(keep, l)
		}
	}
	for len(keep) > 0 && strings.TrimSpace(keep[len(keep)-1]) == "" {
		keep = keep[:len(keep)-1]
	}
	if len(keep) == 0 {
		return AssistedBy + "\n"
	}
	last := len(keep) - 1
	for last >= 0 && strings.TrimSpace(keep[last]) != "" {
		last--
	}
	para := keep[last+1:]
	trailers := last >= 0 // the subject alone is never a trailer block
	for _, l := range para {
		if !trailerRe.MatchString(l) {
			trailers = false
		}
		if strings.TrimSpace(l) == AssistedBy {
			return strings.Join(keep, "\n") + "\n"
		}
	}
	if trailers {
		return strings.Join(keep, "\n") + "\n" + AssistedBy + "\n"
	}
	return strings.Join(keep, "\n") + "\n\n" + AssistedBy + "\n"
}

var trailerRe = regexp.MustCompile(`^[A-Za-z0-9-]+: \S`)
