// SPDX-License-Identifier: Apache-2.0

package main

// v3 mode (M3, ADR-0014). Two roles, each its own Deployment holding one
// GitHub App key, so the push credential and the pull-request credential
// never share a process (as in v2, D42):
//
//   - push: a git smart-HTTP proxy for v3 builders and verifiers. A request
//     carries a builder's broker token or a verifier's token as its Basic
//     password; the control plane (POST /b/build) says which repository it
//     may read and which one branch it may push. Every push is also decided
//     (forge.push through /b/decide), checked to update only that branch,
//     and its commits are recreated through the API so GitHub signs them.
//     The builder reads the signed head back with ls-remote.
//   - propose: opens the pull request for a verified candidate, called only
//     by the control plane (its key's hash is configured), after checking the
//     branch head is exactly the verified commit.
//
// Paths (push role):
//
//	/v3/git/<repo>/upstream.git/...  the owner's repository: fetch only
//	/v3/git/<repo>/work.git/...      the push copy on the forks org (a private
//	                                 repository: the repository itself, X-3):
//	                                 fetch, and push of the build's branch

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
	"github.com/runlevel-six/familiar/tools/internal/githubapp"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

type controlPlane interface {
	Binding(ctx context.Context, token string) (brokerkit.Binding, error)
	Decide(ctx context.Context, r brokerkit.Request) (brokerkit.Decision, error)
}

type v3Push struct {
	cp        controlPlane
	forksOrg  string
	githubURL string
	// Gitea (M3.4): the owner's private deploy repositories. Branches go in
	// the repository itself (no fork); the bot token is Write on the
	// allowed repositories, and main's protection keeps it off main.
	giteaURL   string
	giteaToken func() (string, error)
	githubAPI  string // empty: don't sign
	// push: the push App, installed on the forks org only.
	push tokenSource
	// pushPrivate (X-3, optional): a second push App (Contents write, no
	// Workflows), owned by the owner's account and installed only on the
	// private repositories meant for builds, where a private build's branch
	// goes (ADR-0018, amended). Nil: private builds are refused.
	pushPrivate tokenSource
	// read (X-3, optional): the read-only App (contents and metadata read),
	// installed on the owner's private repositories.
	// Nil: private repositories are refused.
	read    tokenSource
	privacy *privacyCheck
	http    *http.Client
	log     *slog.Logger
	now     func() time.Time
	maxPush int64
	metrics *promtext.Registry
}

var (
	v3PathRe   = regexp.MustCompile(`^/v3/git/([a-z0-9][a-z0-9-]{1,39})/(upstream|work)\.git(/.*)$`)
	upstreamRe = regexp.MustCompile(`^(github|gitea):([A-Za-z0-9][A-Za-z0-9_.-]{0,38})/([A-Za-z0-9._-]{1,100})$`)
)

func newV3Metrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("forge_broker_v3_requests_total", "v3 git requests, by remote, service and decision.")
	m.Counter("forge_broker_v3_refused_total", "v3 git requests refused.")
	m.Counter("forge_broker_v3_signed_commits_total", "Commits recreated through the API so GitHub signs them.")
	m.Counter("forge_broker_v3_sign_errors_total", "Pushes whose commits couldn't be signed (left as pushed).")
	m.Counter("forge_broker_v3_pulls_total", "Pull requests asked for, by outcome.")
	m.Zero("forge_broker_v3_refused_total")
	m.Zero("forge_broker_v3_signed_commits_total")
	m.Zero("forge_broker_v3_sign_errors_total")
	return m
}

func (b *v3Push) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := b.now()
	var assignment, remote, service, ref, reason string
	decision, status := "refused", 0
	defer func() {
		b.log.Info("git", "assignment", assignment, "remote", remote, "service", service, "ref", ref,
			"decision", decision, "reason", reason, "status", status, "ms", b.now().Sub(start).Milliseconds())
		b.metrics.Inc("forge_broker_v3_requests_total", "remote", remote, "service", service, "decision", decision)
		if decision == "refused" && status != http.StatusUnauthorized {
			b.metrics.Inc("forge_broker_v3_refused_total")
		}
	}()
	refuse := func(code int, why string) {
		status, reason = code, why
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge-broker"`)
		}
		http.Error(w, "forge-broker: "+why, code)
	}

	m := v3PathRe.FindStringSubmatch(r.URL.Path)
	if m == nil {
		refuse(http.StatusNotFound, "path must be /v3/git/<repo>/{upstream,work}.git/...")
		return
	}
	repoID, suffix := m[1], m[3]
	remote = m[2]
	switch {
	case r.Method == http.MethodGet && suffix == "/info/refs":
		service = r.URL.Query().Get("service")
		if service != serviceUpload && service != serviceReceive {
			refuse(http.StatusNotFound, "info/refs needs service=git-upload-pack or git-receive-pack")
			return
		}
	case r.Method == http.MethodPost && (suffix == "/"+serviceUpload || suffix == "/"+serviceReceive):
		service = suffix[1:]
	default:
		refuse(http.StatusNotFound, "only the git smart-HTTP protocol is served")
		return
	}
	_, tok, ok := r.BasicAuth()
	if !ok || tok == "" {
		refuse(http.StatusUnauthorized, "no token")
		return
	}
	bind, err := b.cp.Binding(r.Context(), tok)
	if errors.Is(err, brokerkit.ErrRefused) {
		refuse(http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		refuse(http.StatusServiceUnavailable, "authorization unavailable")
		return
	}
	assignment = bind.Assignment
	um := upstreamRe.FindStringSubmatch(bind.Upstream)
	if bind.Repo != repoID || um == nil {
		refuse(http.StatusForbidden, "repository not this build's")
		return
	}
	forge, owner, name := um[1], um[2], um[3]
	if forge == "gitea" && b.giteaURL == "" {
		refuse(http.StatusNotImplemented, "no Gitea configured")
		return
	}
	dest := "forge:" + forge
	if bind.Private {
		// X-3: private context may reach this repository only while GitHub
		// says it is private. Its branch goes in the repository itself
		// (ADR-0018, amended), so only familiar/ branches are ever pushed.
		if forge != "github" || b.read == nil || b.privacy == nil {
			refuse(http.StatusNotImplemented, "no read credential for private repositories")
			return
		}
		if b.pushPrivate == nil {
			refuse(http.StatusNotImplemented, "no push credential for private repositories")
			return
		}
		if bind.PushBranch != "" && !strings.HasPrefix(bind.PushBranch, "familiar/") {
			refuse(http.StatusForbidden, "a private build's branch must be under familiar/")
			return
		}
		if err := b.privacy.confirm(r.Context(), owner, name); err != nil {
			b.log.Warn("privacy", "assignment", assignment, "repo", repoID, "err", err.Error())
			refuse(http.StatusForbidden, "private repository check failed: "+err.Error())
			return
		}
		dest = "forge:github-private"
	}
	target := owner + "/" + name // upstream; a private build's work copy too
	if remote == "work" && forge == "github" && !bind.Private {
		target = b.forksOrg + "/" + name
	}
	if service == serviceReceive && (remote != "work" || bind.PushBranch == "") {
		refuse(http.StatusForbidden, "only a builder may push, and only to its branch of the work copy")
		return
	}
	// A builder's fetch is decided on every request of the operation: the
	// ref listing and each upload-pack POST, since a client may skip the
	// listing (protocol v2, a known want). A verifier has no execution, and
	// its token is fetch-only already.
	if bind.Execution != 0 && service == serviceUpload {
		if !b.allowed(w, r, tok, "forge.fetch", repoID, "", "fetch:"+remote+":"+start.Format("20060102T150405.000000000"), refuse) {
			return
		}
	}

	body, length := io.ReadCloser(r.Body), r.ContentLength
	var newHead string
	if service == serviceReceive && r.Method == http.MethodPost {
		var replay io.ReadCloser
		var n int64
		ref, newHead, replay, n, err = (&broker{maxPush: b.maxPush}).checkPush(r, bind.PushBranch)
		if err != nil {
			refuse(http.StatusForbidden, err.Error())
			return
		}
		if !b.allowed(w, r, tok, "forge.push", repoID, dest, "push:"+bind.Assignment+":"+newHead, refuse) {
			return
		}
		body, length = replay, n
	}

	base := b.githubURL
	if forge == "gitea" {
		base = b.giteaURL
	}
	up, err := url.Parse(strings.TrimRight(base, "/") + "/" + target + ".git" + suffix)
	if err != nil {
		refuse(http.StatusInternalServerError, "upstream URL")
		return
	}
	up.RawQuery = r.URL.RawQuery
	out, err := http.NewRequestWithContext(r.Context(), r.Method, up.String(), body)
	if err != nil {
		refuse(http.StatusInternalServerError, "upstream request")
		return
	}
	out.ContentLength = length
	for _, h := range []string{"Content-Type", "Content-Encoding", "Accept", "Accept-Encoding", "Git-Protocol"} {
		if v := r.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	out.Header.Set("User-Agent", "familiar-forge-broker/"+version)
	switch {
	case forge == "gitea":
		// Private repositories: every request carries the bot's token.
		t, err := b.giteaToken()
		if err != nil {
			b.log.Error("gitea credential", "assignment", assignment, "err", err.Error())
			refuse(http.StatusBadGateway, "no Gitea credential")
			return
		}
		out.SetBasicAuth("familiar-builder", t)
	case remote == "work":
		src, account := b.push, b.forksOrg
		if bind.Private {
			src, account = b.pushPrivate, owner // the private push App, on the owner's private repositories
		}
		t, err := src.InstallationToken(r.Context(), account)
		if err != nil {
			b.log.Error("push credential", "assignment", assignment, "err", err.Error())
			refuse(http.StatusBadGateway, "no credential for the work copy")
			return
		}
		out.SetBasicAuth("x-access-token", t)
	case bind.Private:
		// The owner's private repository, fetch only (pushes were refused
		// above): the read-only App's token.
		t, err := b.read.InstallationToken(r.Context(), owner)
		if err != nil {
			b.log.Error("read credential", "assignment", assignment, "err", err.Error())
			refuse(http.StatusBadGateway, "no read credential for "+owner)
			return
		}
		out.SetBasicAuth("x-access-token", t)
	}
	resp, err := b.http.Do(out)
	if err != nil {
		b.log.Error("upstream", "assignment", assignment, "err", err.Error())
		refuse(http.StatusBadGateway, "forge unreachable")
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "Expires", "Pragma"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if service == serviceReceive && r.Method == http.MethodPost && resp.StatusCode == http.StatusOK && b.githubAPI != "" && forge == "github" {
		// Hold the (small) reply until the commits are signed, so the
		// branch is final when git push returns.
		reply, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			refuse(http.StatusBadGateway, "reading the forge's reply")
			return
		}
		if n, err := b.sign(r.Context(), owner, name, bind.BaseBranch, bind.PushBranch, bind.Private); err != nil {
			b.log.Warn("signing", "assignment", assignment, "branch", bind.PushBranch, "err", err.Error())
			b.metrics.Inc("forge_broker_v3_sign_errors_total")
		} else if n > 0 {
			b.metrics.Add("forge_broker_v3_signed_commits_total", float64(n))
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(reply)
		status, decision = resp.StatusCode, "forwarded"
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	status, decision = resp.StatusCode, "forwarded"
}

// allowed asks the control plane; anything but allow refuses the request.
func (b *v3Push) allowed(w http.ResponseWriter, r *http.Request, tok, action, repoID, dest, op string, refuse func(int, string)) bool {
	d, err := b.cp.Decide(r.Context(), brokerkit.Request{ExecutionToken: tok, OperationID: op, Action: action,
		Resource: map[string]any{"id": "repo:" + repoID}, DestinationID: dest})
	if err != nil {
		refuse(http.StatusServiceUnavailable, "authorization unavailable")
		return false
	}
	if d.Outcome != "allow" {
		refuse(http.StatusForbidden, action+": "+d.Outcome+": "+d.Reason)
		return false
	}
	return true
}

// sign recreates the branch's commits past its merge base with the
// upstream base branch, so GitHub signs them (the owner's repositories
// require signed commits; v2 D45). A private build's branch is in the
// owner's repository itself (X-3), so it compares within that repository.
func (b *v3Push) sign(ctx context.Context, upOwner, name, baseBranch, branch string, private bool) (int, error) {
	src, account, work, base := b.push, b.forksOrg, b.forksOrg+"/"+name, url.PathEscape(upOwner+":"+baseBranch)
	if private {
		src, account, work, base = b.pushPrivate, upOwner, upOwner+"/"+name, url.PathEscape(baseBranch)
	}
	tok, err := src.InstallationToken(ctx, account)
	if err != nil {
		return 0, err
	}
	api := apiCaller(ctx, b.http, b.githubAPI, tok)
	var cmp comparison
	if err := api(http.MethodGet, fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=250", work,
		base, url.PathEscape(branch)), nil, &cmp); err != nil {
		return 0, err
	}
	if cmp.Status != "ahead" && cmp.Status != "diverged" {
		return 0, fmt.Errorf("branch is %q of its base", cmp.Status)
	}
	if !isOID(cmp.MergeBase.SHA) {
		return 0, errors.New("no merge base")
	}
	return recreate(api, work, branch, cmp.MergeBase.SHA, cmp.Commits)
}

// --- propose role ---

type v3Propose struct {
	callerSHA256 [32]byte // the control plane's key
	forksOrg     string
	githubAPI    string
	pr           tokenSource // the PR App: pull requests, no contents write
	read         tokenSource // X-3, optional: the read-only App, for private repositories
	privacy      *privacyCheck
	// Gitea (M3.4): the bot's token opens pull requests on the deploy repos.
	giteaURL   string
	giteaToken func() (string, error)
	http       *http.Client
	log        *slog.Logger
	metrics    *promtext.Registry
}

type pullReq struct {
	Assignment string `json:"assignment"`
	Upstream   string `json:"upstream"`
	Branch     string `json:"branch"`
	BaseBranch string `json:"base_branch"`
	Commit     string `json:"commit"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Private    bool   `json:"private"` // X-3
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (p *v3Propose) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	outcome := "refused"
	defer func() { p.metrics.Inc("forge_broker_v3_pulls_total", "outcome", outcome) }()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	sum := sha256.Sum256([]byte(key))
	if r.Method != http.MethodPost || key == "" || subtle.ConstantTimeCompare(sum[:], p.callerSHA256[:]) != 1 {
		reply(http.StatusUnauthorized, map[string]string{"error": "unknown caller"})
		return
	}
	var in pullReq
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		reply(http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	um := upstreamRe.FindStringSubmatch(in.Upstream)
	switch {
	case um == nil, !commitRe.MatchString(in.Commit), !strings.HasPrefix(in.Branch, "familiar/"), !validBranch(in.Branch), !validBranch(in.BaseBranch),
		in.Title == "" || len(in.Title) > 256, len(in.Body) > 32<<10:
		reply(http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if um[1] == "gitea" {
		p.giteaPull(w, r, in, um[2]+"/"+um[3], reply, &outcome)
		return
	}
	upstream, work, headOwner := um[2]+"/"+um[3], p.forksOrg+"/"+um[3], p.forksOrg
	tok, err := p.pr.InstallationToken(r.Context(), um[2])
	if err != nil {
		p.log.Error("pr credential", "assignment", in.Assignment, "err", err.Error())
		reply(http.StatusBadGateway, map[string]string{"error": "no pull-request credential for " + um[2]})
		return
	}
	api := apiCaller(r.Context(), p.http, p.githubAPI, tok)
	refAPI := api
	if in.Private {
		// X-3: the pull request carries private text, so the repository
		// must still be private. The branch is in the repository itself
		// (ADR-0018, amended), read with the read App.
		if p.read == nil || p.privacy == nil {
			reply(http.StatusNotImplemented, map[string]string{"error": "no read credential for private repositories"})
			return
		}
		if err := p.privacy.confirm(r.Context(), um[2], um[3]); err != nil {
			p.log.Warn("privacy", "assignment", in.Assignment, "upstream", upstream, "err", err.Error())
			reply(http.StatusForbidden, map[string]string{"error": "private repository check failed: " + err.Error()})
			return
		}
		rt, err := p.read.InstallationToken(r.Context(), um[2])
		if err != nil {
			reply(http.StatusBadGateway, map[string]string{"error": "no read credential for " + um[2]})
			return
		}
		refAPI = apiCaller(r.Context(), p.http, p.githubAPI, rt)
		work, headOwner = upstream, um[2]
	}
	// The branch must be exactly the verified commit.
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := refAPI(http.MethodGet, "/repos/"+work+"/git/ref/heads/"+in.Branch, nil, &ref); err != nil {
		reply(http.StatusBadGateway, map[string]string{"error": "reading the branch: " + err.Error()})
		return
	}
	if ref.Object.SHA != in.Commit {
		outcome = "head_moved"
		reply(http.StatusConflict, map[string]string{"error": "the branch is not at the verified commit"})
		return
	}
	type pull struct {
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	var pr pull
	err = api(http.MethodPost, "/repos/"+upstream+"/pulls", map[string]any{"title": in.Title, "body": in.Body,
		"head": headOwner + ":" + in.Branch, "base": in.BaseBranch, "maintainer_can_modify": false}, &pr)
	if err != nil && strings.Contains(err.Error(), "HTTP 422") {
		// Already open (a retry after a lost answer): return it if it is the
		// same commit.
		var open []pull
		if err2 := api(http.MethodGet, "/repos/"+upstream+"/pulls?state=open&head="+url.QueryEscape(headOwner+":"+in.Branch), nil, &open); err2 == nil && len(open) == 1 {
			pr, err = open[0], nil
		}
	}
	if err != nil {
		p.log.Error("pull request", "assignment", in.Assignment, "err", err.Error())
		reply(http.StatusBadGateway, map[string]string{"error": "opening the pull request failed"})
		return
	}
	if pr.Head.SHA != in.Commit {
		outcome = "head_moved"
		reply(http.StatusConflict, map[string]string{"error": "the pull request's head is not the verified commit", "url": pr.HTMLURL})
		return
	}
	outcome = "opened"
	p.log.Info("pull request", "assignment", in.Assignment, "upstream", upstream, "url", pr.HTMLURL, "commit", in.Commit)
	reply(http.StatusOK, map[string]string{"url": pr.HTMLURL})
}

// giteaPull opens the pull request on Gitea, from the build's branch in the
// same repository, after checking the branch is exactly the verified commit.
func (p *v3Propose) giteaPull(w http.ResponseWriter, r *http.Request, in pullReq, repo string, reply func(int, any), outcome *string) {
	if p.giteaURL == "" {
		reply(http.StatusNotImplemented, map[string]string{"error": "no Gitea configured"})
		return
	}
	tok, err := p.giteaToken()
	if err != nil {
		reply(http.StatusBadGateway, map[string]string{"error": "no Gitea credential"})
		return
	}
	call := func(method, path string, in, out any) (int, error) {
		var body io.Reader
		if in != nil {
			j, _ := json.Marshal(in)
			body = strings.NewReader(string(j))
		}
		req, err := http.NewRequestWithContext(r.Context(), method, strings.TrimRight(p.giteaURL, "/")+"/api/v1"+path, body)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "token "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := p.http.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode/100 == 2 && out != nil {
			return resp.StatusCode, json.Unmarshal(raw, out)
		}
		if resp.StatusCode/100 != 2 {
			return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %.200s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, raw)
		}
		return resp.StatusCode, nil
	}
	var br struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if _, err := call(http.MethodGet, "/repos/"+repo+"/branches/"+url.PathEscape(in.Branch), nil, &br); err != nil {
		reply(http.StatusBadGateway, map[string]string{"error": "reading the branch: " + err.Error()})
		return
	}
	if br.Commit.ID != in.Commit {
		*outcome = "head_moved"
		reply(http.StatusConflict, map[string]string{"error": "the branch is not at the verified commit"})
		return
	}
	type pull struct {
		HTMLURL string `json:"html_url"`
		Number  int    `json:"number"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	var pr pull
	code, err := call(http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": in.Title, "body": in.Body, "head": in.Branch, "base": in.BaseBranch}, &pr)
	if err != nil && (code == http.StatusConflict || code == http.StatusUnprocessableEntity) {
		var open []pull
		if _, err2 := call(http.MethodGet, "/repos/"+repo+"/pulls?state=open&limit=50", nil, &open); err2 == nil {
			for _, o := range open {
				if o.Head.Ref == in.Branch {
					pr, err = o, nil
				}
			}
		}
	}
	if err != nil {
		p.log.Error("pull request", "assignment", in.Assignment, "err", err.Error())
		reply(http.StatusBadGateway, map[string]string{"error": "opening the pull request failed"})
		return
	}
	if pr.Head.SHA != in.Commit {
		*outcome = "head_moved"
		reply(http.StatusConflict, map[string]string{"error": "the pull request's head is not the verified commit", "url": pr.HTMLURL})
		return
	}
	*outcome = "opened"
	p.log.Info("pull request", "assignment", in.Assignment, "upstream", "gitea:"+repo, "url", pr.HTMLURL, "commit", in.Commit)
	// The exact diff, for an exact-effect approval (ADR-0016): its start as
	// text, and a description of all of it (red-team F-1), so the owner is
	// told when the text is cut and sees every file it changes.
	out := map[string]any{"url": pr.HTMLURL, "number": pr.Number, "diff": ""}
	if req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, fmt.Sprintf("%s/api/v1/repos/%s/pulls/%d.diff", strings.TrimRight(p.giteaURL, "/"), repo, pr.Number), nil); err == nil {
		req.Header.Set("Authorization", "token "+tok)
		if resp, err := p.http.Do(req); err == nil {
			if resp.StatusCode == http.StatusOK {
				out["diff"], out["diff_info"] = describeDiff(resp.Body, diffTextMax, diffReadMax)
			}
			resp.Body.Close()
		}
	}
	reply(http.StatusOK, out)
}

const (
	diffTextMax  = 64 << 10 // diff text returned
	diffReadMax  = 16 << 20 // diff read to describe it
	diffFilesMax = 2000
)

type diffFile struct {
	Name string `json:"name"`
	Add  int    `json:"add"`
	Del  int    `json:"del"`
}

type diffInfo struct {
	Bytes         int64      `json:"bytes"`
	SHA256        string     `json:"sha256,omitempty"` // only when all of it was read
	Truncated     bool       `json:"truncated"`
	Files         []diffFile `json:"files"`
	FilesComplete bool       `json:"files_complete"`
}

// describeDiff reads up to readMax bytes of a unified diff: the first
// textMax bytes (cut at a line) as text, and its size, hash and files.
func describeDiff(r io.Reader, textMax, readMax int) (string, diffInfo) {
	info := diffInfo{Files: []diffFile{}, FilesComplete: true}
	h := sha256.New()
	var text strings.Builder
	br := bufio.NewReaderSize(io.LimitReader(r, int64(readMax)+1), 64<<10)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			info.Bytes += int64(len(line))
			if info.Bytes > int64(readMax) {
				info.FilesComplete, info.Truncated = false, true
				break
			}
			h.Write([]byte(line))
			if !info.Truncated && text.Len()+len(line) <= textMax {
				text.WriteString(line)
			} else {
				info.Truncated = true
			}
			switch {
			case strings.HasPrefix(line, "diff --git "):
				if len(info.Files) == diffFilesMax {
					info.FilesComplete = false
				}
				if !info.FilesComplete {
					break // the rest is counted in Bytes only
				}
				name := strings.TrimRight(line[len("diff --git "):], "\n")
				if i := strings.LastIndex(name, " b/"); i >= 0 {
					name = name[i+3:]
				}
				info.Files = append(info.Files, diffFile{Name: name})
			case len(info.Files) == 0, !info.FilesComplete, strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "--- "):
			case strings.HasPrefix(line, "+"):
				info.Files[len(info.Files)-1].Add++
			case strings.HasPrefix(line, "-"):
				info.Files[len(info.Files)-1].Del++
			}
		}
		if err != nil {
			break
		}
	}
	if info.FilesComplete {
		info.SHA256 = hex.EncodeToString(h.Sum(nil))
	}
	return text.String(), info
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

func validBranch(b string) bool {
	return branchRe.MatchString(b) && !strings.Contains(b, "..") && !strings.Contains(b, "//") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock")
}

// apiCaller is apiAs without a broker.
func apiCaller(ctx context.Context, c *http.Client, apiURL, tok string) func(method, path string, in, out any) error {
	b := &broker{githubAPI: apiURL, http: c}
	return b.apiAs(ctx, tok)
}

func keyHash(hexSum string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(strings.TrimSpace(hexSum))
	if err != nil || len(raw) != 32 {
		return out, errors.New("caller key hash must be 64 hex characters")
	}
	copy(out[:], raw)
	return out, nil
}

// runV3 serves one v3 role (V3_ROLE push or propose) with its metrics; it
// returns only on a fatal error.
func runV3(log *slog.Logger) error {
	forksOrg := mcp.Env("FORKS_ORG", "")
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`).MatchString(forksOrg) {
		return errors.New("FORKS_ORG: the GitHub organization holding the push copies")
	}
	appFrom := func(idEnv, keyEnv, keyDefault string) (*githubapp.App, error) {
		id, err := strconv.ParseInt(os.Getenv(idEnv), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New(idEnv + ": a GitHub App id")
		}
		pemBytes, err := os.ReadFile(mcp.Env(keyEnv, keyDefault))
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", keyEnv, err)
		}
		pk, err := githubapp.ParseKey(pemBytes)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", keyEnv, err)
		}
		return &githubapp.App{ID: id, Key: pk, API: mcp.Env("GITHUB_API", "https://api.github.com"), HTTP: &http.Client{Timeout: 30 * time.Second}}, nil
	}
	// Gitea (M3.4, optional): the in-cluster URL and the bot's token file,
	// read on use (a rotated Secret takes effect without a restart).
	giteaURL := mcp.Env("GITEA_URL", "")
	giteaTokenFile := mcp.Env("GITEA_TOKEN_FILE", "/secrets/gitea/token")
	giteaToken := func() (string, error) {
		b, err := os.ReadFile(giteaTokenFile)
		if err != nil {
			return "", err
		}
		t := strings.TrimSpace(string(b))
		if len(t) < 20 {
			return "", errors.New("gitea token too short")
		}
		return t, nil
	}
	// X-3 (optional): the read-only App, for private GitHub repositories.
	// Unset: builds on them are refused.
	var read tokenSource
	var privacy *privacyCheck
	if os.Getenv("GITHUB_READ_APP_ID") != "" {
		app, err := appFrom("GITHUB_READ_APP_ID", "GITHUB_READ_APP_KEY_FILE", "/secrets/github-read-app/key.pem")
		if err != nil {
			return err
		}
		read = app
		privacy = newPrivacyCheck(app, mcp.Env("GITHUB_API", "https://api.github.com"), &http.Client{Timeout: 30 * time.Second}, time.Now)
	}
	metrics := newV3Metrics()
	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	role := mcp.Env("V3_ROLE", "")
	switch role {
	case "push":
		decide := mcp.Env("V3_DECIDE_URL", "")
		if decide == "" {
			return errors.New("V3_DECIDE_URL required")
		}
		cp, err := brokerkit.New(decide, mcp.Env("V3_BROKER_KEY_FILE", "/secrets/v3-broker/key"))
		if err != nil {
			return err
		}
		app, err := appFrom("GITHUB_PUSH_APP_ID", "GITHUB_PUSH_APP_KEY_FILE", "/secrets/github-push-app/key.pem")
		if err != nil {
			return err
		}
		// X-3 (optional): the private push App. Unset: private builds are
		// refused at the push.
		var pushPrivate tokenSource
		if os.Getenv("GITHUB_PUSH_PRIVATE_APP_ID") != "" {
			pp, err := appFrom("GITHUB_PUSH_PRIVATE_APP_ID", "GITHUB_PUSH_PRIVATE_APP_KEY_FILE", "/secrets/github-push-private-app/key.pem")
			if err != nil {
				return err
			}
			pushPrivate = pp
		}
		maxPush, err := strconv.ParseInt(mcp.Env("MAX_PUSH_BYTES", strconv.Itoa(100<<20)), 10, 64)
		if err != nil || maxPush <= 0 {
			return errors.New("MAX_PUSH_BYTES")
		}
		mux.Handle("/v3/git/", &v3Push{cp: cp, forksOrg: forksOrg, githubURL: mcp.Env("GITHUB_URL", "https://github.com"),
			githubAPI: mcp.Env("GITHUB_API", "https://api.github.com"), push: app, pushPrivate: pushPrivate, read: read, privacy: privacy, http: &http.Client{Timeout: 10 * time.Minute},
			giteaURL: giteaURL, giteaToken: giteaToken,
			log: log, now: time.Now, maxPush: maxPush, metrics: metrics})
	case "propose":
		sum, err := keyHash(os.Getenv("V3_CALLER_KEY_SHA256"))
		if err != nil {
			return fmt.Errorf("V3_CALLER_KEY_SHA256: %w", err)
		}
		app, err := appFrom("GITHUB_PR_APP_ID", "GITHUB_PR_APP_KEY_FILE", "/secrets/github-pr-app/key.pem")
		if err != nil {
			return err
		}
		pp := &v3Propose{callerSHA256: sum, forksOrg: forksOrg, githubAPI: mcp.Env("GITHUB_API", "https://api.github.com"),
			pr: app, read: read, privacy: privacy, http: &http.Client{Timeout: time.Minute}, log: log, metrics: metrics, giteaURL: giteaURL, giteaToken: giteaToken}
		mux.Handle("/v3/pull", pp)
		mux.HandleFunc("/v3/pr-status", pp.servePRStatus)
		mux.HandleFunc("/v3/watch", pp.serveWatch)                  // ADR-0021 §2
		mux.HandleFunc("/v3/ci-log", pp.serveCILog)                 // ADR-0021 §3
		mux.HandleFunc("/v3/release-status", pp.serveReleaseStatus) // ADR-0021 §6
		mux.HandleFunc("/v3/merge", pp.serveMerge)
	case "deploy":
		// M4.3 (ADR-0016): Argo CD, for the listed applications only.
		sum, err := keyHash(os.Getenv("V3_CALLER_KEY_SHA256"))
		if err != nil {
			return fmt.Errorf("V3_CALLER_KEY_SHA256: %w", err)
		}
		apps := strings.Split(mcp.Env("DEPLOY_APPS", ""), ",")
		if len(apps) == 0 || apps[0] == "" {
			return errors.New("DEPLOY_APPS: the Argo applications this role may sync")
		}
		tokFile := mcp.Env("ARGO_TOKEN_FILE", "/secrets/argo/token")
		d := &v3Deploy{callerSHA256: sum, argoURL: mcp.Env("ARGO_URL", "http://argocd-server.argocd.svc.cluster.local"), apps: apps,
			argoToken: func() (string, error) {
				b, err := os.ReadFile(tokFile)
				if err != nil {
					return "", err
				}
				return strings.TrimSpace(string(b)), nil
			}, http: &http.Client{Timeout: time.Minute}, log: log, metrics: metrics}
		for _, op := range []string{"/v3/app", "/v3/sync", "/v3/rollback"} {
			mux.Handle(op, d)
		}
		// ADR-0021 §7 (optional): the Watch tier reads these applications'
		// sync and health with a get-only token of its own.
		if watch := mcp.Env("WATCH_APPS", ""); watch != "" {
			wf := mcp.Env("ARGO_WATCH_TOKEN_FILE", "/secrets/argo-watch/token")
			wd := &v3Deploy{callerSHA256: sum, argoURL: d.argoURL, apps: strings.Split(watch, ","), http: d.http, log: log, metrics: metrics,
				argoToken: func() (string, error) {
					b, err := os.ReadFile(wf)
					if err != nil {
						return "", err
					}
					return strings.TrimSpace(string(b)), nil
				}}
			mux.HandleFunc("/v3/app-status", wd.serveAppStatus)
		}
		// ADR-0021 §5 (optional): release tags, with their own App. Unset:
		// /v3/tag is not served and tag approvals fail with that reason.
		if os.Getenv("GITHUB_RELEASE_APP_ID") != "" {
			app, err := appFrom("GITHUB_RELEASE_APP_ID", "GITHUB_RELEASE_APP_KEY_FILE", "/secrets/github-release-app/key.pem")
			if err != nil {
				return err
			}
			mux.Handle("/v3/tag", &v3Release{callerSHA256: sum, githubAPI: mcp.Env("GITHUB_API", "https://api.github.com"), app: app,
				http: &http.Client{Timeout: time.Minute}, log: log, metrics: metrics})
		}
	default:
		return errors.New("V3_ROLE must be push, propose or deploy")
	}
	addr := mcp.Env("LISTEN", ":8090")
	log.Info("listening", "addr", addr, "version", version, "role", role)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}
