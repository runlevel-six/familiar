// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
)

// errForkSync means the fork couldn't be brought up to upstream (D43).
var errForkSync = errors.New("fork not synced")

// maxDesignBytes caps one design document.
const maxDesignBytes = 512 << 10

type designRequest struct {
	Token   string `json:"token"`
	Content string `json:"content_base64"`
}

type designResult struct {
	Commit string `json:"commit"`
	Base   string `json:"base"`
	Branch string `json:"branch"`
}

// serveDesign commits one design document to its branch on the fork (D49).
// The drafts service calls it when the owner clicks Open PR, with a design
// token that binds the fork, the path, the branch and the content's digest.
// It never writes anywhere but familiar/design-<slug> on the token's fork,
// and only the token's one path changes.
//
// The commit is based on the fork's own default branch, not upstream's: a
// commit there carries no upstream workflow changes, which the push App may
// not write (D43), and the PR against upstream still shows only this file
// while the fork is an ancestor of upstream. No author is given, so GitHub
// signs it as the push App.
func (b *broker) serveDesign(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, why string, kv ...any) {
		b.log.Warn("design", append([]any{"decision", "refused", "reason", why}, kv...)...)
		if b.metrics != nil {
			b.metrics.Inc("forge_broker_designs_total", "outcome", "refused")
		}
		http.Error(w, why, status)
	}
	if len(b.designKey) == 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		refuse(http.StatusMethodNotAllowed, "POST only")
		return
	}
	var req designRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxDesignBytes*2))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		refuse(http.StatusBadRequest, "bad request body")
		return
	}
	c, err := designtoken.Verify(b.designKey, req.Token, b.now())
	if err != nil {
		refuse(http.StatusForbidden, "design token: "+err.Error())
		return
	}
	content, err := base64.StdEncoding.DecodeString(req.Content)
	switch {
	case err != nil:
		refuse(http.StatusBadRequest, "content is not base64", "draft", c.Draft)
		return
	case len(content) == 0 || len(content) > maxDesignBytes:
		refuse(http.StatusBadRequest, "content empty or over 512 KiB", "draft", c.Draft)
		return
	case designtoken.Sum(content) != c.SHA256:
		refuse(http.StatusForbidden, "content doesn't match the token", "draft", c.Draft)
		return
	}
	res, err := b.commitDesign(r, c, content)
	if err != nil {
		b.log.Warn("design", "decision", "failed", "draft", c.Draft, "fork", c.Fork, "branch", c.Branch, "err", err.Error())
		if b.metrics != nil {
			b.metrics.Inc("forge_broker_designs_total", "outcome", "failed")
		}
		status := http.StatusBadGateway
		if errors.Is(err, errForkSync) {
			status = http.StatusConflict
		}
		http.Error(w, "committing the design failed: "+err.Error(), status)
		return
	}
	b.log.Info("design", "decision", "committed", "draft", c.Draft, "fork", c.Fork, "branch", c.Branch,
		"path", c.Path, "commit", res.Commit, "base", res.Base, "bytes", len(content))
	if b.metrics != nil {
		b.metrics.Inc("forge_broker_designs_total", "outcome", "committed")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (b *broker) commitDesign(r *http.Request, c designtoken.Claims, content []byte) (designResult, error) {
	ctx := r.Context()
	owner, _, _ := strings.Cut(c.Fork, "/")
	tok, err := b.push.InstallationToken(ctx, owner)
	if err != nil {
		return designResult{}, err
	}
	api := b.apiAs(ctx, tok)
	var repo struct {
		DefaultBranch string `json:"default_branch"`
		Fork          bool   `json:"fork"`
		Parent        struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	if err := api(http.MethodGet, "/repos/"+c.Fork, nil, &repo); err != nil {
		return designResult{}, err
	}
	// The fork must really be a fork of the PR's upstream.
	if !repo.Fork || !strings.EqualFold(repo.Parent.FullName, c.Upstream) {
		return designResult{}, fmt.Errorf("%s is not a fork of %s", c.Fork, c.Upstream)
	}
	// Bring the fork's default branch up to upstream's first, so the design
	// PR is one file against current upstream, not a whole-file conflict
	// against a stale base. GitHub refuses this for the App when upstream's
	// workflows changed (D43): then the owner syncs the fork by hand.
	if err := api(http.MethodPost, "/repos/"+c.Fork+"/merge-upstream", map[string]any{"branch": repo.DefaultBranch}, nil); err != nil {
		return designResult{}, fmt.Errorf("%w: syncing %s with %s failed (%v); sync the fork at https://github.com/%s and try again",
			errForkSync, c.Fork, c.Upstream, err, c.Fork)
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := api(http.MethodGet, "/repos/"+c.Fork+"/git/ref/heads/"+repo.DefaultBranch, nil, &ref); err != nil {
		return designResult{}, err
	}
	base := ref.Object.SHA
	var head struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := api(http.MethodGet, "/repos/"+c.Fork+"/git/commits/"+base, nil, &head); err != nil {
		return designResult{}, err
	}
	var blob, tree, commit struct {
		SHA string `json:"sha"`
	}
	if err := api(http.MethodPost, "/repos/"+c.Fork+"/git/blobs", map[string]any{
		"content": base64.StdEncoding.EncodeToString(content), "encoding": "base64"}, &blob); err != nil {
		return designResult{}, err
	}
	if err := api(http.MethodPost, "/repos/"+c.Fork+"/git/trees", map[string]any{
		"base_tree": head.Tree.SHA,
		"tree":      []map[string]any{{"path": c.Path, "mode": "100644", "type": "blob", "sha": blob.SHA}},
	}, &tree); err != nil {
		return designResult{}, err
	}
	slug := designtoken.Slug(c.Path)
	msg := fmt.Sprintf("docs: design %s\n\nDrafted by JETHRO (familiar's designer) and released by the owner\nfrom drafts %s.", slug, c.Draft)
	if err := api(http.MethodPost, "/repos/"+c.Fork+"/git/commits", map[string]any{
		"message": msg, "tree": tree.SHA, "parents": []string{base}}, &commit); err != nil {
		return designResult{}, err
	}
	if !isOID(commit.SHA) {
		return designResult{}, errors.New("creating the commit: no SHA")
	}
	// Update the branch if it exists (a later version of the same draft),
	// otherwise create it.
	err = api(http.MethodPatch, "/repos/"+c.Fork+"/git/refs/heads/"+c.Branch, map[string]any{"sha": commit.SHA, "force": true}, nil)
	if err != nil {
		if err2 := api(http.MethodPost, "/repos/"+c.Fork+"/git/refs", map[string]any{"ref": "refs/heads/" + c.Branch, "sha": commit.SHA}, nil); err2 != nil {
			return designResult{}, fmt.Errorf("updating the branch: %v; creating it: %v", err, err2)
		}
	}
	return designResult{Commit: commit.SHA, Base: base, Branch: c.Branch}, nil
}
