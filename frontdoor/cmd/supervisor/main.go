// SPDX-License-Identifier: Apache-2.0

// supervisor runs a session's engine (Goose, D52) as an ACP agent on stdio
// and stands between it and the session service (DESIGN §9.6, D56). It is
// the only thing in a session pod anything else talks to.
//
//   - Clients connect over TCP (ACP, newline-delimited JSON-RPC) and must
//     first send _supervisor/hello with the pod's secret; one client at a
//     time, the newest wins. The hello also carries the session's work token.
//   - Every message both ways goes to an event log on the data volume, with
//     secrets left out, for replay (_supervisor/replay) and crash recovery.
//   - Approvals: "always" options are removed before a client sees them, an
//     answer naming one is a denial, and an unanswered request is denied
//     after -perm-timeout. Requests wait for a client while none is attached.
//   - session/new and session/load get the profile's MCP servers (its mcp.json:
//     the work-repo broker with the session's token, and per profile others)
//     after a probe that each answers with its tools, and a fixed cwd;
//     set_mode and anything else not on the list are refused.
//   - Crash recovery: a session whose last turn the log shows as cut off is
//     loaded, whatever Goose resumes is cancelled and its approvals denied,
//     then the supervisor's own turn tells the model what was cut off.
//   - After every turn: the engine's request logs are deleted and its config
//     compared with the profile; a difference ends the session. A turn with
//     no engine traffic for -turn-idle (approval waits aside) is cancelled.
//   - Health on its own port: a probe on the ACP port would count as a client.
//
// It exits when the engine exits, so the pod restarts.
//
//	supervisor [flags] -- goose acp
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

var version = "dev"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	acpAddr := flag.String("listen", env("ACP_LISTEN", ":8090"), "ACP address (TCP)")
	healthAddr := flag.String("health", env("HEALTH_LISTEN", ":8091"), "health address (HTTP)")
	dataDir := flag.String("data", env("DATA_DIR", "/data"), "the session's volume")
	tokenFile := flag.String("client-token-file", env("CLIENT_TOKEN_FILE", "/secrets/client/token"), "the pod's client secret")
	profileDir := flag.String("profile", env("PROFILE_DIR", "/profile"), "read-only profile mount (config.yaml, permission.yaml)")
	gooseRoot := flag.String("goose-root", env("GOOSE_PATH_ROOT", "/data/goose"), "the engine's state root")
	broker := flag.String("broker", env("BROKER_URL", "http://work-repo.familiar-tools.svc.cluster.local:8080/mcp"), "work-repo broker MCP URL")
	permTimeout := flag.Duration("perm-timeout", 30*time.Minute, "deny an unanswered approval after this long")
	turnIdle := flag.Duration("turn-idle", 10*time.Minute, "cancel a turn with no engine traffic for this long")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	if flag.NArg() == 0 {
		fail("usage: supervisor [flags] -- engine args", nil)
	}
	tok, err := os.ReadFile(*tokenFile)
	tok = bytes.TrimSpace(tok)
	if err != nil || len(tok) < 32 {
		fail("client token missing or shorter than 32 bytes", err)
	}

	prof := &profile{src: *profileDir, dest: filepath.Join(*gooseRoot, "config"),
		files: []string{"config.yaml", "permission.yaml"}, logsGlob: filepath.Join(*gooseRoot, "state", "logs", "llm_request.*.jsonl")}
	if err := prof.install(); err != nil {
		fail("installing the profile", err)
	}
	for _, d := range []string{"acp", "work", "home", "tmp"} {
		d = filepath.Join(*dataDir, d)
		if err := os.MkdirAll(d, 0o700); err != nil {
			fail("data dirs", err)
		}
	}
	ev, err := openEventLog(filepath.Join(*dataDir, "acp", "events.jsonl"), time.Now)
	if err != nil {
		fail("event log", err)
	}
	st, err := ev.scan()
	if err != nil {
		fail("reading the event log", err)
	}
	if n, err := prof.prune(); err == nil && n > 0 {
		ev.event("pruned", map[string]any{"files": n})
	}

	cmd := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	cmd.Stderr = os.Stderr
	cmd.Dir = filepath.Join(*dataDir, "work")
	in, err := cmd.StdinPipe()
	if err != nil {
		fail("engine stdin", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		fail("engine stdout", err)
	}
	servers, err := loadServers(filepath.Join(*profileDir, "mcp.json"), *broker)
	if err != nil {
		fail("the profile's MCP servers", err)
	}
	s := newSup(config{
		clientToken: tok, servers: servers,
		workdir: filepath.Join(*dataDir, "work"), permTimeout: *permTimeout, turnIdle: *turnIdle,
		cancelGrace: 2 * time.Second, helloWait: 10 * time.Second, version: version,
	}, ev, st, in, log)
	s.prof = prof
	s.exit = func(reason string) {
		log.Error("exiting", "reason", reason)
		_ = cmd.Process.Kill()
		os.Exit(1)
	}
	cut := []string{}
	for sid := range st.interrupted {
		cut = append(cut, sid)
	}
	ev.event("start", map[string]any{"engine": strings.Join(flag.Args(), " "), "version": version,
		"interrupted": cut, "ended": st.ended})
	if err := cmd.Start(); err != nil {
		fail("starting the engine", err)
	}

	var ready atomic.Bool
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
		mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
			if !ready.Load() {
				http.Error(w, "starting", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, "ok\n")
		})
		srv := &http.Server{Addr: *healthAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		fail("health server", srv.ListenAndServe())
	}()

	ln, err := net.Listen("tcp", *acpAddr)
	if err != nil {
		fail("ACP listener", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.serve(ctx, ln)
	go s.watchdog(ctx, max(*turnIdle/20, time.Second))
	ready.Store(true)
	log.Info("supervisor up", "version", version, "acp", *acpAddr, "health", *healthAddr, "interrupted", len(cut), "ended", st.ended)

	s.readEngine(out)
	werr := cmd.Wait()
	ev.event("engine-exit", map[string]any{"err": fmt.Sprint(werr)})
	fail("engine exited", werr)
}
