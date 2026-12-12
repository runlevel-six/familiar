// SPDX-License-Identifier: Apache-2.0

// familiar-control is the v3 control plane (M1.1). It opens the database,
// activates the owner's policy document (fail-closed, audited), and serves
// the owner API and the worker API and the broker decision API on separate
// listeners, plus health. Admission arrives in S5.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/api"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

// Migrations of the control plane database. The controller's tables arrive
// with S2; the list only ever grows.
var migrations = []string{
	`CREATE TABLE meta(key TEXT PRIMARY KEY, value INTEGER NOT NULL);
	 INSERT INTO meta(key,value) VALUES('epoch',1);`,
	controller.Schema,
}

func readKey(path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 32 {
		slog.Error("key file missing or shorter than 32 bytes", "path", path)
		os.Exit(1)
	}
	return b
}

func main() {
	syscall.Umask(0o077) // the database, WAL and backups are owner-only
	dbPath := flag.String("db", "/var/lib/familiar/control.db", "SQLite database (local NVMe volume)")
	policyPath := flag.String("policy", "/etc/familiar/policy.json", "owner policy document (read-only mount)")
	health := flag.String("health", ":8081", "health listener")
	reload := flag.Duration("policy-reload", 10*time.Second, "policy file check interval")
	ownerListen := flag.String("owner-listen", ":8080", "owner API (reached only through the authenticating ingress)")
	workerListen := flag.String("worker-listen", ":8082", "worker API (reached only by worker pods)")
	owner := flag.String("owner", "", "the owner identity the ingress asserts in Remote-User")
	origin := flag.String("origin", "", "the owner UI's origin, e.g. https://familiar.example.org")
	execKey := flag.String("exec-key-file", "/etc/familiar/keys/execution", "execution token key (32+ bytes)")
	brokerListen := flag.String("broker-listen", ":8083", "broker decision API (reached only by brokers)")
	brokersFile := flag.String("brokers-file", "/etc/familiar/brokers.json", "brokers, hashed keys and action domains")
	csrfKey := flag.String("csrf-key-file", "/etc/familiar/keys/csrf", "CSRF key (32+ bytes)")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	au := audit.New(os.Stdout)

	d, err := db.Open(*dbPath, db.Options{Migrations: migrations})
	if err != nil {
		log.Error("database", "err", err)
		os.Exit(1)
	}
	defer d.Close()

	engine := policy.NewEngine(pred.New(), policy.FailClosed)
	loader := &policy.Loader{Path: *policyPath, Engine: engine, Notify: func(v string, err error) {
		if err != nil {
			au.Emit(audit.Event{Kind: "policy.rejected", Actor: "control-plane", PolicyVersion: v, Reason: err.Error()})
			return
		}
		au.Emit(audit.Event{Kind: "policy.activated", Actor: "control-plane", PolicyVersion: v})
	}}
	if err := loader.Reload(); err != nil {
		log.Warn("no active policy: every decision is deny until a valid document loads", "err", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go loader.Watch(*reload, ctx.Done())

	if *owner == "" || *origin == "" {
		log.Error("-owner and -origin are required")
		os.Exit(2)
	}
	signer, err := identity.NewSigner(readKey(*execKey))
	if err != nil {
		log.Error("execution key", "err", err)
		os.Exit(1)
	}
	brokers, err := api.LoadBrokers(*brokersFile)
	if err != nil {
		log.Error("brokers", "err", err)
		os.Exit(1)
	}
	svc := &api.Service{Brokers: brokers, Ctl: controller.New(d, controller.Config{}), Policy: engine, Tokens: signer, Audit: au,
		Owner: *owner, Origin: *origin, CSRFKey: readKey(*csrfKey)}
	servers := []*http.Server{
		{Addr: *ownerListen, Handler: svc.OwnerHandler(), ReadHeaderTimeout: 10 * time.Second},
		{Addr: *workerListen, Handler: svc.WorkerHandler(), ReadHeaderTimeout: 10 * time.Second},
		{Addr: *brokerListen, Handler: svc.BrokerHandler(), ReadHeaderTimeout: 10 * time.Second},
	}
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("serve", "addr", s.Addr, "err", err)
				os.Exit(1)
			}
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if engine.Version() == "" {
			http.Error(w, "no active policy", http.StatusServiceUnavailable)
			return
		}
		if err := d.W.PingContext(context.Background()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok " + engine.Version() + "\n"))
	})
	srv := &http.Server{Addr: *health, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
		for _, s := range servers {
			_ = s.Shutdown(shut)
		}
	}()
	log.Info("familiar-control", "health", *health, "owner_api", *ownerListen, "worker_api", *workerListen, "broker_api", *brokerListen, "policy", engine.Version())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
