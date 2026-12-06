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
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
)

// route is how a repository's design PRs are made. Only the fork route
// exists so far (public repositories, D42); private repositories come later
// (D49).
type route struct {
	Upstream  string `json:"upstream"`
	ForkOwner string `json:"fork_owner"`
}

func (r route) fork() string {
	_, name, _ := strings.Cut(r.Upstream, "/")
	return r.ForkOwner + "/" + name
}

// tokenSource gives the PR App's installation token for an account.
type tokenSource interface {
	InstallationToken(ctx context.Context, account string) (string, error)
}

type publisher struct {
	routes    map[string]route // lower-case upstream -> route
	broker    string           // forge-broker base URL
	designKey []byte
	pr        tokenSource
	api       string // https://api.github.com
	http      *http.Client
	now       func() time.Time
}

func (p *publisher) routeFor(repo string) (route, bool) {
	r, ok := p.routes[strings.ToLower(repo)]
	return r, ok
}

func (p *publisher) gh(ctx context.Context, tok, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		j, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.api, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("GitHub %s %s: HTTP %d: %.200s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type published struct {
	URL     string
	Number  int
	Existed bool
	Commit  string
}

// publish commits version v of d through forge-broker and opens (or reuses)
// the PR. who is the owner's Authelia user, recorded in the PR.
func (p *publisher) publish(ctx context.Context, d *Draft, v Version, content []byte, who string) (published, error) {
	r, ok := p.routeFor(d.Repo)
	if !ok {
		return published{}, fmt.Errorf("%s has no design route: Open PR works for the builder's repositories", d.Repo)
	}
	owner, _, _ := strings.Cut(r.Upstream, "/")
	tok, err := p.pr.InstallationToken(ctx, owner)
	if err != nil {
		return published{}, err
	}
	var up struct {
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := p.gh(ctx, tok, http.MethodGet, "/repos/"+r.Upstream, nil, &up); err != nil {
		return published{}, err
	}
	if up.Private {
		return published{}, errors.New("this repository is private: private design PRs aren't built yet (D49)")
	}
	c := designtoken.Claims{
		Draft: fmt.Sprintf("%s/%s/v%d", r.Upstream, d.Slug, v.N), Upstream: r.Upstream, Fork: r.fork(),
		Path: d.Path(), Branch: "familiar/design-" + d.Slug, SHA256: designtoken.Sum(content),
		Exp: p.now().Add(5 * time.Minute).Unix(),
	}
	dt, err := designtoken.Sign(p.designKey, c)
	if err != nil {
		return published{}, err
	}
	body, _ := json.Marshal(map[string]string{"token": dt, "content_base64": base64.StdEncoding.EncodeToString(content)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.broker, "/")+"/design", bytes.NewReader(body))
	if err != nil {
		return published{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.http.Do(req)
	if err != nil {
		return published{}, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return published{}, fmt.Errorf("forge-broker: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res struct {
		Commit string `json:"commit"`
	}
	_ = json.Unmarshal(raw, &res)

	// Reuse an open PR from this branch: the commit above updated it.
	head := r.ForkOwner + ":" + c.Branch
	var open []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := p.gh(ctx, tok, http.MethodGet, "/repos/"+r.Upstream+"/pulls?state=open&head="+url.QueryEscape(head), nil, &open); err != nil {
		return published{}, err
	}
	if len(open) > 0 {
		return published{URL: open[0].HTMLURL, Number: open[0].Number, Existed: true, Commit: res.Commit}, nil
	}
	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	text := fmt.Sprintf("Design document `%s`, drafted with JETHRO (familiar's designer) and released by %s from the drafts page (version %d).\n\n"+
		"Review it here, and add `ci-approved` before merging so CI (including the spell checker and other linters) checks the document: "+
		"the builder may not edit a design document, so one that fails the repository's checks stops its build. "+
		"Once it's merged, open an issue with the line\n\n    Design: %s\n\nand add `build-approved` for the builder to implement it.",
		d.Path(), who, v.N, d.Path())
	// maintainer_can_modify must be false for a cross-fork PR by an App (D42).
	if err := p.gh(ctx, tok, http.MethodPost, "/repos/"+r.Upstream+"/pulls", map[string]any{
		"title": "docs: design " + d.Slug, "head": head, "base": up.DefaultBranch, "body": text, "maintainer_can_modify": false,
	}, &pr); err != nil {
		return published{}, err
	}
	return published{URL: pr.HTMLURL, Number: pr.Number, Commit: res.Commit}, nil
}

// status is what the drafts page shows about a draft against GitHub: the
// recorded PR's state, and whether this version is already what the
// repository's default branch has. Fields are empty when unknown.
type status struct {
	PRState  string // "open", "merged", "closed" or ""
	Upstream string // "same", "different", "absent" or ""
}

var prNumberRe = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/pull/([0-9]+)$`)

func (p *publisher) status(ctx context.Context, d *Draft, content []byte) status {
	var st status
	r, ok := p.routeFor(d.Repo)
	if !ok {
		return st
	}
	owner, _, _ := strings.Cut(r.Upstream, "/")
	tok, err := p.pr.InstallationToken(ctx, owner)
	if err != nil {
		return st
	}
	if m := prNumberRe.FindStringSubmatch(d.PR); m != nil {
		var pr struct {
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		}
		if p.gh(ctx, tok, http.MethodGet, "/repos/"+r.Upstream+"/pulls/"+m[1], nil, &pr) == nil {
			switch {
			case pr.Merged:
				st.PRState = "merged"
			case pr.State == "open" || pr.State == "closed":
				st.PRState = pr.State
			}
		}
	}
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	err = p.gh(ctx, tok, http.MethodGet, "/repos/"+r.Upstream+"/contents/"+d.Path(), nil, &file)
	switch {
	case err != nil && strings.Contains(err.Error(), "HTTP 404"):
		st.Upstream = "absent"
	case err == nil && file.Encoding == "base64":
		b, derr := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
		if derr == nil {
			st.Upstream = "different"
			if bytes.Equal(b, content) {
				st.Upstream = "same"
			}
		}
	}
	return st
}
