// SPDX-License-Identifier: Apache-2.0

// session is the front door's session service (DESIGN §9.6, D54), and
// sanctum, its web client. It starts one Kata pod per session in the
// sessions namespace (one running at a time), connects to the pod's
// supervisor, keeps every session's transcript, and lets the owner follow a
// session from any device, answer its approvals, and merge its gate.
//
//   - Sign-in is Authelia's (two-factor), in front of Traefik; the service
//     takes only the owner's Remote-User, same-site POSTs and CSRF tokens.
//   - Each session gets a work token for its project, item and profile,
//     signed here (WORK_TOKEN_KEY_FILE), sent fresh at every attach; and a
//     random secret its supervisor checks. A research session also gets a
//     web token (WEB_TOKEN_KEY_FILE, a key of its own) for the web brokers,
//     and its site requests are answered in its page, through web-read's
//     owner API (WEB_READ_OWNER_URL), with the owner's user.
//   - What a session pod may look like is fixed by an admission policy this
//     service can't change; its Role allows pods, PVCs and Secrets in the
//     sessions namespace only.
//   - Merging is done by its own Gitea bot, on the owner's tap, at the exact
//     commit the owner reviewed.
//   - Transcripts stay on its volume, out of git and backups, and are
//     deleted after TRANSCRIPT_DAYS. Idle session pods stop after IDLE.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = "dev"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func list(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	readSecret := func(name, def string, minLen int) []byte {
		b, err := os.ReadFile(env(name, def))
		b = bytes.TrimSpace(b)
		if err != nil || len(b) < minLen {
			fail(name+": missing or too short", err)
		}
		return b
	}
	owner := os.Getenv("OWNER_USER")
	public := os.Getenv("PUBLIC_URL")
	u, err := url.Parse(public)
	if owner == "" || err != nil || u.Scheme != "https" || u.Host == "" {
		fail("OWNER_USER and an https PUBLIC_URL are required", err)
	}
	projects := list(os.Getenv("PROJECTS"))
	for _, p := range projects {
		if !slugRe.MatchString(p) {
			fail("PROJECTS: not a project name: "+p, nil)
		}
	}
	if len(projects) == 0 {
		fail("PROJECTS is empty", nil)
	}
	days, err := strconv.Atoi(env("TRANSCRIPT_DAYS", "90"))
	if err != nil || days < 1 {
		fail("TRANSCRIPT_DAYS", err)
	}
	idle, err := time.ParseDuration(env("IDLE", "30m"))
	if err != nil || idle < time.Minute {
		fail("IDLE", err)
	}
	image := os.Getenv("SESSION_IMAGE")
	if !strings.Contains(image, "@sha256:") {
		fail("SESSION_IMAGE must be pinned by digest", nil)
	}

	st, err := newStore(env("DATA_DIR", "/data"))
	if err != nil {
		fail("data dir", err)
	}
	k, err := inCluster()
	if err != nil {
		fail("kubernetes", err)
	}
	p := &pods{k: k, cfg: podConfig{namespace: env("SESSION_NAMESPACE", "familiar-sessions"), image: image,
		brokerURL:    env("BROKER_URL", "http://work-repo.familiar-tools.svc.cluster.local:8080/mcp"),
		modelGate:    env("MODEL_GATE", "http://model-gate.familiar-system.svc.cluster.local"),
		storageClass: env("SESSION_STORAGE_CLASS", "ceph-block"), storage: env("SESSION_STORAGE", "1Gi"),
		builds: env("BUILD_NAMESPACE", "familiar-build")}}
	m := newManager(st, p, readSecret("WORK_TOKEN_KEY_FILE", "/secrets/work-token-key/key", 32), log)
	m.idle = idle
	// Research (milestone 3): web tokens, and web-read's owner API for the
	// site requests shown in a session's page. Without them, no research.
	var wr *webRead
	if wrURL := os.Getenv("WEB_READ_OWNER_URL"); wrURL != "" {
		m.webKey = readSecret("WEB_TOKEN_KEY_FILE", "/secrets/web-token-key/key", 32)
		wr = &webRead{base: strings.TrimRight(wrURL, "/"), token: string(readSecret("WEB_READ_OWNER_TOKEN_FILE", "/secrets/web-read-owner/token", 32)),
			http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	}
	g := &gitea{base: strings.TrimRight(env("GITEA_URL", "http://gitea.gitea.svc.cluster.local:3000"), "/"),
		org: env("WORK_ORG", "work"), token: string(readSecret("GITEA_TOKEN_FILE", "/secrets/gitea/token", 8)),
		http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	csrfKey := make([]byte, 32)
	_, _ = rand.Read(csrfKey)
	tmpl, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		fail("templates", err)
	}
	wb := &web{m: m, g: g, wr: wr, deny: loadDenylist(os.Getenv("DENYLIST_FILE")), owner: owner, origin: u.Scheme + "://" + u.Host, csrfKey: csrfKey, projects: projects,
		log: log, tmpl: tmpl, keep: time.Duration(days) * 24 * time.Hour}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		m.reconnect(ctx)
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.sweep(ctx, wb.keep)
			}
		}
	}()
	go func() {
		hs := &http.Server{Addr: env("HEALTH_LISTEN", ":8081"), ReadHeaderTimeout: 5 * time.Second,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })}
		fail("health server", hs.ListenAndServe())
	}()
	srv := &http.Server{Addr: env("LISTEN", ":8080"), Handler: wb.handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute} // no WriteTimeout: the transcript streams
	log.Info("sanctum up", "version", version, "public", public, "projects", projects, "idle", idle.String(), "transcriptDays", days, "web", wr != nil)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fail("serve", err)
	}
}
