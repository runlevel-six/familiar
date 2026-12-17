// SPDX-License-Identifier: Apache-2.0

package main

// Release tags (ADR-0021 §5, Tier A), deploy role, optional: create one
// release tag on a commit already on the repository's default branch, after
// the owner approved exactly that tag on exactly that commit. Nothing else:
// no other ref, no move, no delete. It holds its own GitHub App (Contents:
// write on the repositories it releases), unset by default; without it,
// /v3/tag is not served. Called only by the control plane.
//
//	POST /v3/tag {upstream, tag, commit, message} → {tag, commit, created}

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var releaseTagRe = regexp.MustCompile(`^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z][0-9A-Za-z.-]{0,40})?$`)

type v3Release struct {
	callerSHA256 [32]byte
	githubAPI    string
	app          tokenSource
	http         *http.Client
	log          *slog.Logger
	metrics      interface{ Inc(string, ...string) }
}

type tagReq struct {
	Upstream string `json:"upstream"`
	Tag      string `json:"tag"`
	Commit   string `json:"commit"`
	Message  string `json:"message"`
}

func (d *v3Release) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	outcome := "refused"
	defer func() { d.metrics.Inc("forge_broker_v3_tags_total", "outcome", outcome) }()
	if !callerOK(r, d.callerSHA256) {
		replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in tagReq
	if err := decodeStrict(r, &in); err != nil || !releaseTagRe.MatchString(in.Tag) || !commitRe.MatchString(in.Commit) ||
		len(in.Message) > 2000 || strings.ContainsRune(in.Message, 0) {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: tag vX.Y.Z[-pre], commit (40 hex), message up to 2000 bytes"})
		return
	}
	um := upstreamRe.FindStringSubmatch(in.Upstream)
	if um == nil || um[1] != "github" {
		replyJSON(w, http.StatusBadRequest, map[string]string{"error": "release tags on GitHub repositories only"})
		return
	}
	repo := um[2] + "/" + um[3]
	tok, err := d.app.InstallationToken(r.Context(), um[2])
	if err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "no release credential for " + um[2]})
		return
	}
	api := apiCaller(r.Context(), d.http, d.githubAPI, tok)
	var rp struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := api(http.MethodGet, "/repos/"+repo, nil, &rp); err != nil || rp.DefaultBranch == "" {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading the repository failed"})
		return
	}
	// The commit must be on the default branch: the branch is identical to
	// it or ahead of it.
	var cmp struct {
		Status string `json:"status"`
	}
	if err := api(http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s...%s", repo, in.Commit, url.PathEscape(rp.DefaultBranch)), nil, &cmp); err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "comparing with the default branch failed"})
		return
	}
	if cmp.Status != "identical" && cmp.Status != "ahead" {
		outcome = "not_on_default"
		replyJSON(w, http.StatusConflict, map[string]string{"error": "the commit is not on " + rp.DefaultBranch + " (" + cmp.Status + ")"})
		return
	}
	// An existing tag: the same commit is a retry, anything else a refusal.
	var ref struct {
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	switch err := api(http.MethodGet, "/repos/"+repo+"/git/ref/tags/"+url.PathEscape(in.Tag), nil, &ref); {
	case err == nil:
		target := ref.Object.SHA
		if ref.Object.Type == "tag" {
			var tg struct {
				Object struct {
					SHA string `json:"sha"`
				} `json:"object"`
			}
			if err := api(http.MethodGet, "/repos/"+repo+"/git/tags/"+ref.Object.SHA, nil, &tg); err != nil {
				replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading the existing tag failed"})
				return
			}
			target = tg.Object.SHA
		}
		if target != in.Commit {
			outcome = "exists"
			replyJSON(w, http.StatusConflict, map[string]string{"error": in.Tag + " already exists on another commit"})
			return
		}
		outcome = "already"
		replyJSON(w, http.StatusOK, map[string]any{"tag": in.Tag, "commit": in.Commit, "created": false})
		return
	case !strings.Contains(err.Error(), "HTTP 404"):
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "reading tags failed"})
		return
	}
	msg := in.Message
	if msg == "" {
		msg = in.Tag
	}
	var obj struct {
		SHA string `json:"sha"`
	}
	if err := api(http.MethodPost, "/repos/"+repo+"/git/tags", map[string]any{"tag": in.Tag, "message": msg, "object": in.Commit, "type": "commit"}, &obj); err != nil || !commitRe.MatchString(obj.SHA) {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "creating the tag object failed"})
		return
	}
	if err := api(http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/tags/" + in.Tag, "sha": obj.SHA}, nil); err != nil {
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": "creating the tag ref failed"})
		return
	}
	outcome = "created"
	d.log.Info("release tag", "repo", repo, "tag", in.Tag, "commit", in.Commit)
	replyJSON(w, http.StatusOK, map[string]any{"tag": in.Tag, "commit": in.Commit, "created": true})
}
