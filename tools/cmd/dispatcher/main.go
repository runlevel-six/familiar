// SPDX-License-Identifier: Apache-2.0

// dispatcher runs Phase 4's builds (DESIGN §9.1a, D42). It is deterministic:
// no model runs here. Every poll it either advances the build in progress
// by one step, or starts the oldest approved issue:
//
//   - approval is an issue opened by the owner, labelled build-approved by
//     the owner (checked in the issue's timeline), naming a design doc that
//     is on the default branch;
//   - a build is three Kata Jobs in familiar-build, one after another:
//     prefetch (clone, download modules), build (Claude Code through
//     model-gate, no internet), verify (secret scan in an init container,
//     then the repository's checks on a fresh clone);
//   - each Job gets its own short-lived token for forge-broker, signed
//     here, in a Secret deleted when the step ends;
//   - the diff is checked here without running anything (size, paths), and
//     the PR is opened from the fork by the PR App, which can't push.
//
// The issue's text never reaches the agent, and nothing here holds a
// credential that can push code.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
	"github.com/runlevel-six/familiar/tools/internal/githubapp"
	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

var version = "dev"

func main() {
	once := flag.Bool("once", false, "run one tick and exit")
	flag.Parse()
	log := mcp.NewLogger()
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	cfg, err := loadConfig(mcp.Env("CONFIG_FILE", "/etc/dispatcher/config.json"))
	if err != nil {
		fail("config", err)
	}
	key, err := os.ReadFile(mcp.Env("BUILD_TOKEN_KEY_FILE", "/secrets/build-token-key/key"))
	if err != nil {
		fail("reading the build-token key", err)
	}
	key = bytes.TrimSpace(key)
	if len(key) < buildtoken.MinKeyBytes {
		fail("build-token key too short", nil)
	}
	appID, err := strconv.ParseInt(os.Getenv("GITHUB_PR_APP_ID"), 10, 64)
	if err != nil || appID <= 0 {
		fail("GITHUB_PR_APP_ID", err)
	}
	pemBytes, err := os.ReadFile(mcp.Env("GITHUB_PR_APP_KEY_FILE", "/secrets/github-pr-app/key.pem"))
	if err != nil {
		fail("reading the PR App key", err)
	}
	pk, err := githubapp.ParseKey(pemBytes)
	if err != nil {
		fail("parsing the PR App key", err)
	}
	var kc *kube.Client
	if p := os.Getenv("KUBE_DEV_PROXY_URL"); p != "" {
		kc, err = kube.DevProxy(p)
	} else {
		kc, err = kube.InCluster()
	}
	if err != nil {
		fail("kubernetes client", err)
	}
	api := mcp.Env("GITHUB_API", "https://api.github.com")
	hc := &http.Client{Timeout: 30 * time.Second}
	d := &dispatcher{
		cfg: cfg,
		gh: &github{api: api, account: cfg.Owner, http: hc,
			tokens: &githubapp.App{ID: appID, Key: pk, API: api, HTTP: hc}},
		kube:    &kubeAPI{c: kc, ns: cfg.Namespace},
		key:     key,
		now:     time.Now,
		log:     log,
		metrics: newMetrics(),
	}
	// /metrics and /healthz only; nothing else listens.
	mux := http.NewServeMux()
	mux.Handle("/metrics", d.metrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	go func() {
		srv := &http.Server{Addr: mcp.Env("METRICS_LISTEN", ":9090"), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		if err := srv.ListenAndServe(); err != nil {
			fail("metrics listener", err)
		}
	}()
	log.Info("starting", "version", version, "repos", len(cfg.Repos), "poll_seconds", cfg.PollSeconds, "pr_app", appID)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	t := time.NewTicker(time.Duration(cfg.PollSeconds) * time.Second)
	defer t.Stop()
	for {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		d.metrics.Inc("dispatcher_ticks_total")
		if err := d.tick(tctx); err != nil {
			log.Error("tick", "err", err.Error())
			d.metrics.Inc("dispatcher_tick_errors_total")
		} else {
			d.metrics.Set("dispatcher_last_success_timestamp_seconds", float64(time.Now().Unix()))
		}
		cancel()
		if *once {
			return
		}
		select {
		case <-ctx.Done():
			log.Info("stopping")
			return
		case <-t.C:
		}
	}
}
