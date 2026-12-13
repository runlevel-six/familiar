// SPDX-License-Identifier: Apache-2.0

// forge-broker is Phase 4's only path to the forges (DESIGN §9.1a, D41, D42):
// a git smart-HTTP proxy for the prefetch, build and verify Jobs, which hold
// no forge credential of their own. Each request carries a per-build token
// (internal/buildtoken) as its HTTP Basic password. The broker:
//
//   - lets any step read the token's upstream repository (anonymously: on
//     GitHub the targets are public) and its push repository;
//   - lets only the build step push, and only to the push repository;
//   - reads the ref-update commands of a push before forwarding it, and
//     refuses anything but creating or updating the token's one branch:
//     no other ref, no tag, no delete, no second command;
//   - on GitHub, pushes as the push App's installation on the forks org, which
//     has no access to the upstream repository at all;
//   - writes one audit line per request.
//
// Gitea (private repositories) is not wired up yet: its tokens are refused.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
	"github.com/runlevel-six/familiar/tools/internal/designtoken"
	"github.com/runlevel-six/familiar/tools/internal/githubapp"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

var version = "dev"

// tokenSource gives the credential for pushing to (and reading) a repository
// owned by account.
type tokenSource interface {
	InstallationToken(ctx context.Context, account string) (string, error)
}

type broker struct {
	key       []byte
	githubURL string // https://github.com
	githubAPI string // https://api.github.com, for signing (sign.go); empty: don't sign
	push      tokenSource
	http      *http.Client
	log       *slog.Logger
	now       func() time.Time
	maxPush   int64
	// designKey verifies the drafts service's design tokens (D49); empty
	// disables /design.
	designKey []byte
	metrics   *promtext.Registry
}

func newMetrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("forge_broker_requests_total", "Git requests, by step, service and decision.")
	m.Counter("forge_broker_refused_total", "Git requests refused: a build pod asked for something its token doesn't allow.")
	m.Counter("forge_broker_signed_commits_total", "Commits recreated through the API so GitHub signs them.")
	m.Counter("forge_broker_sign_errors_total", "Pushes whose commits couldn't be signed (left as pushed).")
	m.Zero("forge_broker_refused_total")
	m.Zero("forge_broker_signed_commits_total")
	m.Zero("forge_broker_sign_errors_total")
	m.Counter("forge_broker_designs_total", "Design documents committed for the drafts service, by outcome (D49).")
	m.Zero("forge_broker_designs_total", "outcome", "refused")
	return m
}

const (
	serviceUpload  = "git-upload-pack"
	serviceReceive = "git-receive-pack"
)

// request is one parsed git smart-HTTP request.
type request struct {
	repo    string // owner/repo
	service string
	suffix  string // the path after owner/repo.git
}

// parsePath accepts /git/<owner>/<repo>.git/info/refs (GET, with ?service=)
// and /git/<owner>/<repo>.git/git-{upload,receive}-pack (POST).
func parsePath(r *http.Request) (request, error) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/git/")
	if !ok {
		return request{}, errors.New("not a git path")
	}
	repo, suffix, ok := strings.Cut(rest, ".git/")
	if !ok || strings.Count(repo, "/") != 1 || strings.Contains(repo, "..") {
		return request{}, errors.New("path must be /git/<owner>/<repo>.git/...")
	}
	q := request{repo: repo, suffix: "/" + suffix}
	switch {
	case r.Method == http.MethodGet && suffix == "info/refs":
		q.service = r.URL.Query().Get("service")
		if q.service != serviceUpload && q.service != serviceReceive {
			return request{}, errors.New("info/refs needs service=git-upload-pack or git-receive-pack")
		}
	case r.Method == http.MethodPost && (suffix == serviceUpload || suffix == serviceReceive):
		q.service = suffix
	default:
		return request{}, errors.New("only the git smart-HTTP protocol is served")
	}
	return q, nil
}

type audit struct {
	build, step, repo, service, ref, decision, reason string
	status                                            int
	bytes                                             int64
}

func (b *broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := b.now()
	a := audit{decision: "refused"}
	defer func() {
		b.log.Info("git", "build", a.build, "step", a.step, "repo", a.repo, "service", a.service,
			"ref", a.ref, "decision", a.decision, "reason", a.reason, "status", a.status,
			"bytes", a.bytes, "ms", b.now().Sub(start).Milliseconds())
		if b.metrics != nil {
			b.metrics.Inc("forge_broker_requests_total", "step", a.step, "service", a.service, "decision", a.decision)
			// A 401 is git's credential challenge, not a refusal: the build
			// scripts send their token up front, so it shouldn't happen at all.
			if a.decision == "refused" && a.status != http.StatusUnauthorized {
				b.metrics.Inc("forge_broker_refused_total")
			}
		}
	}()
	refuse := func(code int, reason string) {
		a.status, a.reason = code, reason
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge-broker"`)
		}
		http.Error(w, "forge-broker: "+reason, code)
	}

	q, err := parsePath(r)
	if err != nil {
		refuse(http.StatusNotFound, err.Error())
		return
	}
	a.repo, a.service = q.repo, q.service
	_, tok, ok := r.BasicAuth()
	if !ok || tok == "" {
		refuse(http.StatusUnauthorized, "no build token")
		return
	}
	c, err := buildtoken.Verify(b.key, tok, b.now())
	if err != nil {
		refuse(http.StatusForbidden, "build token: "+err.Error())
		return
	}
	a.build, a.step = c.Build, c.Step
	if c.Forge != "github" {
		refuse(http.StatusNotImplemented, "only GitHub is wired up")
		return
	}
	isPushRepo := strings.EqualFold(q.repo, c.Push)
	if !isPushRepo && !strings.EqualFold(q.repo, c.Upstream) {
		refuse(http.StatusForbidden, "repository not in this build's token")
		return
	}
	if q.service == serviceReceive && (!isPushRepo || c.Step != buildtoken.StepBuild) {
		refuse(http.StatusForbidden, "only the build step may push, and only to "+c.Push)
		return
	}

	body, length := io.ReadCloser(r.Body), r.ContentLength
	if q.service == serviceReceive && r.Method == http.MethodPost {
		ref, _, replay, n, err := b.checkPush(r, c.Branch)
		a.ref = ref
		if err != nil {
			refuse(http.StatusForbidden, err.Error())
			return
		}
		body, length = replay, n
	}

	up, err := url.Parse(strings.TrimRight(b.githubURL, "/") + "/" + q.repo + ".git" + q.suffix)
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
	out.ContentLength = length // git http-backend needs it; -1 (unknown) goes chunked
	for _, h := range []string{"Content-Type", "Content-Encoding", "Accept", "Accept-Encoding", "Git-Protocol"} {
		if v := r.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	out.Header.Set("User-Agent", "familiar-forge-broker/"+version)
	if isPushRepo {
		owner, _, _ := strings.Cut(c.Push, "/")
		t, err := b.push.InstallationToken(r.Context(), owner)
		if err != nil {
			b.log.Error("push credential", "build", c.Build, "err", err.Error())
			refuse(http.StatusBadGateway, "no credential for "+owner)
			return
		}
		out.SetBasicAuth("x-access-token", t)
	}
	resp, err := b.http.Do(out)
	if err != nil {
		b.log.Error("upstream", "build", c.Build, "err", err.Error())
		refuse(http.StatusBadGateway, "upstream unreachable")
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "Expires", "Pragma"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	// A build's push: hold the (small) response until its commits are
	// recreated and signed, so the branch is final when git push returns.
	if q.service == serviceReceive && r.Method == http.MethodPost && resp.StatusCode == http.StatusOK && c.Base != "" && b.githubAPI != "" {
		out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			refuse(http.StatusBadGateway, "reading the forge's reply")
			return
		}
		n, err := b.signBranch(r.Context(), c)
		if err != nil {
			b.log.Warn("signing", "build", c.Build, "branch", c.Branch, "err", err.Error())
			if b.metrics != nil {
				b.metrics.Inc("forge_broker_sign_errors_total")
			}
		} else if n > 0 {
			b.log.Info("signed", "build", c.Build, "branch", c.Branch, "commits", n)
			if b.metrics != nil {
				b.metrics.Add("forge_broker_signed_commits_total", float64(n))
			}
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(out)
		a.status, a.bytes, a.decision = resp.StatusCode, int64(len(out)), "forwarded"
		return
	}
	w.WriteHeader(resp.StatusCode)
	n, _ := io.Copy(w, resp.Body)
	a.status, a.bytes, a.decision = resp.StatusCode, n, "forwarded"
}

// checkPush reads the ref-update commands at the start of a receive-pack
// request: pkt-lines of "<old> <new> <ref>", the first with capabilities
// after a NUL, ended by a flush packet. It allows exactly one command, on
// refs/heads/<branch>, that doesn't delete it. It returns a reader that
// replays the whole body for forwarding.
func (b *broker) checkPush(r *http.Request, branch string) (ref, newID string, replay io.ReadCloser, n int64, err error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, b.maxPush+1))
	if err != nil {
		return "", "", nil, 0, errors.New("reading the push")
	}
	if int64(len(raw)) > b.maxPush {
		return "", "", nil, 0, fmt.Errorf("push larger than %d bytes", b.maxPush)
	}
	plain := raw
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", "", nil, 0, errors.New("push: bad gzip")
		}
		// Only the commands are needed; they come first and are small.
		plain, err = io.ReadAll(io.LimitReader(zr, 1<<20))
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", "", nil, 0, errors.New("push: bad gzip")
		}
	}
	cmds, err := readCommands(plain)
	if err != nil {
		return "", "", nil, 0, fmt.Errorf("push: %v", err)
	}
	if len(cmds) != 1 {
		return "", "", nil, 0, fmt.Errorf("push: %d ref updates, only one is allowed", len(cmds))
	}
	cmd := cmds[0]
	want := "refs/heads/" + branch
	if cmd.ref != want {
		return cmd.ref, "", nil, 0, fmt.Errorf("push: only %s may be updated", want)
	}
	if isZero(cmd.new) {
		return cmd.ref, "", nil, 0, errors.New("push: deleting the branch is not allowed")
	}
	return cmd.ref, cmd.new, io.NopCloser(bytes.NewReader(raw)), int64(len(raw)), nil
}

type command struct{ old, new, ref string }

func readCommands(p []byte) ([]command, error) {
	br := bufio.NewReader(bytes.NewReader(p))
	var cmds []command
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return nil, errors.New("truncated command list")
		}
		n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
		if err != nil {
			return nil, errors.New("bad pkt-line length")
		}
		if n == 0 { // flush: end of commands
			return cmds, nil
		}
		if n < 4 {
			return nil, errors.New("bad pkt-line length")
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(br, line); err != nil {
			return nil, errors.New("truncated pkt-line")
		}
		s := strings.TrimSuffix(string(line), "\n")
		s, _, _ = strings.Cut(s, "\x00") // capabilities on the first line
		if strings.HasPrefix(s, "shallow ") || strings.HasPrefix(s, "push-cert") {
			return nil, errors.New("shallow and signed pushes are not supported")
		}
		f := strings.Fields(s)
		if len(f) != 3 || !isOID(f[0]) || !isOID(f[1]) {
			return nil, errors.New("bad ref-update command")
		}
		cmds = append(cmds, command{f[0], f[1], f[2]})
		if len(cmds) > 16 {
			return nil, errors.New("too many ref updates")
		}
	}
}

func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func isZero(s string) bool { return strings.Trim(s, "0") == "" }

func main() {
	log := mcp.NewLogger()
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	// V3_ONLY (M3, ADR-0014): one v3 role, no v2 build tokens.
	if mcp.Env("V3_ONLY", "") == "true" {
		fail("v3", runV3(log))
	}
	key, err := os.ReadFile(mcp.Env("BUILD_TOKEN_KEY_FILE", "/secrets/build-token-key/key"))
	if err != nil {
		fail("reading the build-token key", err)
	}
	key = bytes.TrimSpace(key)
	if len(key) < buildtoken.MinKeyBytes {
		fail("build-token key too short", nil)
	}
	appID, err := strconv.ParseInt(os.Getenv("GITHUB_PUSH_APP_ID"), 10, 64)
	if err != nil || appID <= 0 {
		fail("GITHUB_PUSH_APP_ID", err)
	}
	pemBytes, err := os.ReadFile(mcp.Env("GITHUB_PUSH_APP_KEY_FILE", "/secrets/github-push-app/key.pem"))
	if err != nil {
		fail("reading the push App key", err)
	}
	pk, err := githubapp.ParseKey(pemBytes)
	if err != nil {
		fail("parsing the push App key", err)
	}
	maxPush, err := strconv.ParseInt(mcp.Env("MAX_PUSH_BYTES", strconv.Itoa(100<<20)), 10, 64)
	if err != nil || maxPush <= 0 {
		fail("MAX_PUSH_BYTES", err)
	}
	var designKey []byte
	if f := os.Getenv("DESIGN_TOKEN_KEY_FILE"); f != "" {
		designKey, err = os.ReadFile(f)
		if err != nil {
			fail("reading the design-token key", err)
		}
		designKey = bytes.TrimSpace(designKey)
		if len(designKey) < designtoken.MinKeyBytes {
			fail("design-token key too short", nil)
		}
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	b := &broker{
		key:       key,
		githubURL: mcp.Env("GITHUB_URL", "https://github.com"),
		githubAPI: mcp.Env("GITHUB_API", "https://api.github.com"),
		push:      &githubapp.App{ID: appID, Key: pk, API: mcp.Env("GITHUB_API", "https://api.github.com"), HTTP: &http.Client{Timeout: 30 * time.Second}},
		http:      client,
		log:       log,
		now:       time.Now,
		maxPush:   maxPush,
		designKey: designKey,
		metrics:   newMetrics(),
	}
	mux := http.NewServeMux()
	mux.Handle("/git/", b)
	mux.HandleFunc("/design", b.serveDesign)
	mux.Handle("/metrics", b.metrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	addr := mcp.Env("LISTEN", ":8090")
	log.Info("listening", "addr", addr, "version", version, "push_app", appID, "designs", len(designKey) > 0)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		fail("serve", err)
	}
}
