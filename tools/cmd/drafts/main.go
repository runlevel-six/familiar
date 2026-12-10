// SPDX-License-Identifier: Apache-2.0

// drafts holds the designer's design documents until the owner publishes
// them (D49, DESIGN §9.4a). Two sides, on two ports, that never mix:
//
//   - MCP (LISTEN_MCP): design sessions save, list and read drafts. Only the
//     designer's pod may connect. Nothing on this side can reach a forge.
//   - Web (LISTEN_WEB): the owner, through the ingress and Authelia, reviews
//     each draft (rendered, source, diff), copies or downloads it, and may
//     click Open PR. Only the ingress controller may connect, and every
//     request must carry the owner's Remote-User. Open PR is the only way a
//     draft leaves the cluster: it gets a design token, forge-broker commits
//     the document to the fork, and the PR App opens the PR.
//
// Agent text is data: the web side never interprets it as HTML.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
	"github.com/runlevel-six/familiar/tools/internal/githubapp"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

var version = "dev"

func newMetrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("drafts_saved_total", "Draft versions saved by the designer.")
	m.Counter("drafts_prs_total", "Open PR attempts by the owner, by outcome.")
	m.Counter("drafts_web_denied_total", "Web requests refused for not carrying the owner's user.")
	m.Zero("drafts_prs_total", "outcome", "failed")
	m.Zero("drafts_web_denied_total")
	return m
}

// loadRoutes reads the builder's repositories from the dispatcher's config:
// Open PR uses the same forks (D42). Other fields are ignored.
func loadRoutes(path string) (map[string]route, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Repos []route `json:"repos"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	out := map[string]route{}
	for _, r := range cfg.Repos {
		if !repoRe.MatchString(r.Upstream) || r.ForkOwner == "" {
			return nil, fmt.Errorf("bad repo entry %+v", r)
		}
		out[strings.ToLower(r.Upstream)] = r
	}
	return out, nil
}

func main() {
	log := mcp.NewLogger()
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	public := os.Getenv("PUBLIC_URL")
	origin, err := originOf(public)
	if err != nil {
		fail("PUBLIC_URL", err)
	}
	owner := os.Getenv("OWNER_USER")
	if owner == "" {
		fail("OWNER_USER", errNoOwner)
	}
	designKey, err := os.ReadFile(mcp.Env("DESIGN_TOKEN_KEY_FILE", "/secrets/design-token-key/key"))
	if err != nil {
		fail("reading the design-token key", err)
	}
	designKey = bytes.TrimSpace(designKey)
	if len(designKey) < designtoken.MinKeyBytes {
		fail("design-token key too short", nil)
	}
	appID, err := strconv.ParseInt(os.Getenv("GITHUB_PR_APP_ID"), 10, 64)
	if err != nil || appID <= 0 {
		fail("GITHUB_PR_APP_ID", err)
	}
	pem, err := os.ReadFile(mcp.Env("GITHUB_PR_APP_KEY_FILE", "/secrets/github-pr-app/key.pem"))
	if err != nil {
		fail("reading the PR App key", err)
	}
	pk, err := githubapp.ParseKey(pem)
	if err != nil {
		fail("parsing the PR App key", err)
	}
	routes, err := loadRoutes(mcp.Env("ROUTES_FILE", "/config/dispatcher/config.json"))
	if err != nil {
		fail("reading the repositories", err)
	}
	csrfKey := make([]byte, 32)
	if _, err := rand.Read(csrfKey); err != nil {
		fail("csrf key", err)
	}

	m := newMetrics()
	st := &store{dir: mcp.Env("DATA_DIR", "/data"), now: time.Now, pending: map[string][]byte{}}
	api := mcp.Env("GITHUB_API", "https://api.github.com")
	client := &http.Client{Timeout: 60 * time.Second}
	pub := &publisher{routes: routes, broker: mcp.Env("BROKER_URL", "http://forge-broker.familiar-system.svc.cluster.local:8090"),
		designKey: designKey, api: api, http: client, now: time.Now,
		pr: &githubapp.App{ID: appID, Key: pk, API: api, HTTP: &http.Client{Timeout: 30 * time.Second}}}
	pt, it, err := mustTemplates()
	if err != nil {
		fail("templates", err)
	}
	wb := &web{st: st, pub: pub, owner: owner, origin: origin, csrfKey: csrfKey,
		repoRead: mcp.Env("REPO_READ_URL", "http://repo-read.familiar-tools.svc.cluster.local:8080"),
		deny:     loadDenylist(os.Getenv("DENYLIST_FILE")),
		http:     &http.Client{Timeout: 5 * time.Second}, log: log, metrics: m, now: time.Now, pageTmpl: pt, indexTmpl: it}

	ms := &mcp.Server{
		Name: "drafts", Version: version, Log: log, RatePerMinute: 60,
		Instructions: "Saves design documents as drafts for the owner to review and publish. Nothing here publishes.",
		Tools:        tools(st, public, m),
		// A draft is returned whole: keep the redaction rules, not the
		// default 2000-character cut.
		Redact: redact.Options{MaxString: 600 << 10}, MaxResultBytes: 1 << 20,
	}
	mcpMux := http.NewServeMux()
	mcpMux.Handle("/", ms.Handler())
	mcpMux.Handle("/metrics", m.Handler())

	servers := []*http.Server{
		{Addr: mcp.Env("LISTEN_MCP", ":8080"), Handler: mcpMux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 2 * time.Minute},
		{Addr: mcp.Env("LISTEN_WEB", ":8081"), Handler: wb.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute},
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func() { errc <- s.ListenAndServe() }()
	}
	log.Info("listening", "server", "drafts", "version", version, "mcp", servers[0].Addr, "web", servers[1].Addr,
		"routes", len(routes), "public_url", public)
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			fail("serve", err)
		}
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shut)
	}
}
