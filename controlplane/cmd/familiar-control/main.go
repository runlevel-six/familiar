// SPDX-License-Identifier: Apache-2.0

// familiar-control is the v3 control plane (M1.1). It opens the database,
// activates the owner's policy document (fail-closed, audited), and serves
// the owner API and the worker API and the broker decision API on separate
// listeners, plus health and metrics, and runs the scheduler with
// resource admission.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/runlevel-six/familiar/controlplane/internal/provisioner"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/admission"
	"github.com/runlevel-six/familiar/controlplane/internal/api"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
	"github.com/runlevel-six/familiar/controlplane/internal/push"
)

// Migrations of the control plane database; the list only ever grows. (The
// fencing epoch lives in the controller's journal_state.) Migration 2 is
// frozen since the first deployment (controller.Migrations).
var migrations = append([]string{
	`CREATE TABLE meta(key TEXT PRIMARY KEY, value INTEGER NOT NULL);`,
}, controller.Migrations...)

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
	node := flag.String("node", "", "node whose capacity admission checks (empty: admission facts unknown, heavy work deferred)")
	kubeAPI := flag.String("kube-api", "https://kubernetes.default.svc", "Kubernetes API (read-only use)")
	kubeToken := flag.String("kube-token-file", "/var/run/secrets/kubernetes.io/serviceaccount/token", "service account token")
	kubeCA := flag.String("kube-ca-file", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt", "API server CA bundle")
	promURL := flag.String("prom-url", "", "Prometheus base URL")
	usedQuery := flag.String("prom-used-query", "1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)", "instant query: node memory used fraction")
	ageQuery := flag.String("prom-age-query", "time() - max(timestamp(node_memory_MemAvailable_bytes))", "instant query: age in seconds of the memory sample")
	heavyMiB := flag.Int64("heavy-request-mib", 2048, "memory one heavy execution adds to node requests, incl. pod overhead")
	admitEvery := flag.Duration("admission-interval", 30*time.Second, "resource facts refresh interval")
	tickEvery := flag.Duration("tick", 5*time.Second, "scheduler pass interval")
	historyEvery := flag.Duration("history-every", time.Hour, "resource history collection interval (ADR-0008); 0 disables")
	historySource := flag.Duration("history-source-retention", 15*24*time.Hour, "how far back Prometheus keeps data (backfill horizon)")
	workerImage := flag.String("worker-image", "", "worker image pinned by digest (empty: no worker pods are started)")
	workerNS := flag.String("worker-namespace", "familiar-v3-workers", "namespace for worker pods and their token Secrets")
	workerRuntime := flag.String("worker-runtime-class", "kata", "worker RuntimeClass")
	workerSA := flag.String("worker-service-account", "familiar-worker", "worker ServiceAccount (no token is mounted)")
	workerPriority := flag.String("worker-priority-class", "familiar-low", "worker PriorityClass")
	workerMemory := flag.String("worker-memory", "512Mi", "worker memory request and limit (OD-10)")
	workerCPU := flag.String("worker-cpu", "100m", "worker CPU request")
	// Fully qualified: with ndots:1 a shorter name is tried with search
	// suffixes first, which the workers' DNS policy refuses.
	workerControlURL := flag.String("worker-control-url", "http://familiar-control-worker.familiar-v3.svc.cluster.local:8082", "the worker API as workers reach it (fully qualified name)")
	modelGateURL := flag.String("model-gate-url", "", "the v3 model gateway as workers reach it")
	workerPolicyTemplate := flag.String("worker-policy-template", "tmpl-reasoning", "execution template id in the owner's policy")
	searchURL := flag.String("worker-search-url", "", "web-search's v3 endpoint as workers reach it (fully qualified name)")
	fetchURL := flag.String("worker-fetch-url", "", "web-read's v3 endpoint as workers reach it (fully qualified name)")
	workerOps := flag.String("worker-ops-urls", "", "read brokers' v3 base URLs, comma-separated (M2.2; each call still needs policy)")
	models := flag.String("models", "claude-opus-5-5", "comma-separated models the owner may choose per conversation (the gateway role must offer them; policy decides each call)")
	workerMode := flag.String("worker-mode", "normal", "worker mode: normal; synthetic or synthetic-measure (stand-in model, for tests)")
	workerTokenTTL := flag.Duration("worker-token-ttl", 2*time.Hour, "execution token lifetime (also the pod's active deadline)")
	// M3 (ADR-0014): build assignments.
	pushKey := flag.String("push-key-file", "/etc/familiar/keys/push-vapid", "phone notifications' signing key, P-256 PEM (ADR-0023 §6; missing: notifications off)")
	pushSubject := flag.String("push-subject", "", "how a push service can reach the sender: an https URL or mailto: (default: -origin)")
	replyPause := flag.Duration("reply-pause", 3*time.Second, "how long after the owner's message a conversation's turn starts, so quick messages are read together")
	approvalLife := flag.Duration("approval-lifetime", 30*24*time.Hour, "how long the owner's last approval or message keeps their builds and conversations alive (ADR-0022 §2; 0: off)")
	buildWork := flag.Duration("build-work-time", 9*time.Hour, "a build's work time, counted only while it holds compute (ADR-0022 §2; 0: no limit)")
	builderImage := flag.String("builder-image", "", "builder image (toolchain, git, worker) pinned by digest (empty: builds can't start)")
	builderMemory := flag.String("builder-memory", "1536Mi", "builder and verifier memory limit (to measure, ADR-0014)")
	buildMiB := flag.Int64("build-request-mib", 1344, "memory a starting build commits before metrics show it, MiB (builder request + Kata overhead)")
	builderMemoryRequest := flag.String("builder-memory-request", "", "builder and verifier memory request (empty: the limit); lower than the limit while their real use is measured (owner, 2026-12-13)")
	builderCPU := flag.String("builder-cpu", "500m", "builder and verifier CPU request")
	builderWorkspace := flag.String("builder-workspace", "4Gi", "builder and verifier workspace size limit")
	builderPolicyTemplate := flag.String("builder-policy-template", "tmpl-builder", "the builder's execution template id in the owner's policy")
	forgeURL := flag.String("forge-url", "", "the forge broker's push role as builders and verifiers reach it (fully qualified name)")
	goProxy := flag.String("go-proxy-url", "", "the in-cluster Go module proxy builders and verifiers use (fully qualified name): its strict listener, which never lets the module mirror fetch from an origin")
	goProxyOpen := flag.String("go-proxy-open-url", "", "the module proxy's open listener, for builds of public data only (empty: every build uses -go-proxy-url)")
	verifierDeadline := flag.Duration("verifier-deadline", 30*time.Minute, "a verifier pod's whole life")
	buildRuntimes := flag.String("build-runtimes", "", "comparison runtimes builds may name besides the builder's own, comma-separated (ADR-0014 §3; e.g. goose)")
	proposeURL := flag.String("propose-url", "", "the forge broker's propose role (…/v3/pull); empty: verified builds wait")
	deployURL := flag.String("deploy-url", "", "the forge broker's deploy role (base URL, M4.3); empty: no deployments run")
	proposeKey := flag.String("propose-key-file", "/secrets/forge-propose/key", "the control plane's key for the propose role")
	witnessFile := flag.String("witness-file", "/var/lib/familiar-witness/witness", "restore witness, outside the database's directory and backup set")
	retention := flag.Duration("artifact-retention", 30*24*time.Hour, "keep artifacts of finished assignments this long")
	monthlyUSD := flag.Float64("monthly-usd", 0, "the owner's budget for a month of model calls, shown on Home (0: show only what was spent); it stops nothing")
	monthDay := flag.Int("month-start-day", 1, "the day of the month (1-28, UTC) that budget starts over, to match the provider's billing cycle")
	buildEffort := flag.String("build-effort", "", "how hard a build's model works at first: low, medium, high, xhigh, max (empty: the model's default)")
	retryEffort := flag.String("build-retry-effort", "high", "with an effort set, the level for a build the verifier failed, if higher")
	summaryModel := flag.String("summary-model", "", "the model that compacts long conversations; the policy and the gateway must allow it (empty: the conversation's own)")
	flag.Parse()
	if !api.ValidEffort(*buildEffort) || !api.ValidEffort(*retryEffort) {
		fmt.Fprintln(os.Stderr, "-build-effort and -build-retry-effort: one of", strings.Join(api.Efforts, ", "))
		os.Exit(2)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	au := audit.New(os.Stdout)

	d, err := db.Open(*dbPath, db.Options{Migrations: migrations})
	if err != nil {
		log.Error("database", "err", err)
		os.Exit(1)
	}
	defer d.Close()

	// Set once the policy is loaded, before anything is scheduled.
	var parkTime func(origin string) time.Duration
	ctl := controller.New(d, controller.Config{ApprovalLifetime: *approvalLife, BuildWorkTime: *buildWork, ReplyPause: *replyPause,
		ParkTime: func(origin string) time.Duration {
			if parkTime == nil {
				return 0
			}
			return parkTime(origin)
		}})
	if rel, err := filepath.Rel(filepath.Dir(*dbPath), *witnessFile); err == nil && !strings.HasPrefix(rel, "..") {
		log.Error("the witness must not be in the database's directory (a restore would bring it back too)")
		os.Exit(2)
	}
	if err := os.MkdirAll(filepath.Dir(*witnessFile), 0o700); err != nil {
		log.Error("witness directory", "err", err)
		os.Exit(1)
	}
	ctl.Witness = controller.FileWitness{Path: *witnessFile}
	// Before anything else touches the database (ADR-0004 restore safety).
	rep, err := ctl.RecoverIfRestored(context.Background())
	if err != nil {
		log.Error("restore witness unreadable: not starting", "err", err)
		os.Exit(1)
	}
	restoreKill := rep.TerminateHolders
	if rep.Restored {
		au.Emit(audit.Event{Kind: "store.restore_recovered", Actor: "control-plane", Reason: rep.Reason, Outcome: fmt.Sprintf(
			"epoch=%d approvals_invalidated=%d executions_ended=%d operations_uncertain=%d assignments_suspended=%d terminate=%d",
			rep.Epoch, rep.ApprovalsInvalidated, rep.ExecutionsEnded, rep.OperationsUncertain, rep.AssignmentsSuspended, len(rep.TerminateHolders))})
	}
	engine := policy.NewEngine(pred.New(), policy.FailClosed)
	loader := &policy.Loader{Path: *policyPath, Engine: engine, Notify: func(v string, err error) {
		if err != nil {
			au.Emit(audit.Event{Kind: "policy.rejected", Actor: "control-plane", PolicyVersion: v, Reason: err.Error()})
			return
		}
		au.Emit(audit.Event{Kind: "policy.activated", Actor: "control-plane", PolicyVersion: v})
		// Approvals given under another version can't be revived by a
		// later revert to it.
		if n, err := ctl.InvalidatePolicyApprovals(context.Background(), v); err != nil {
			log.Error("invalidating approvals", "err", err)
		} else if n > 0 {
			au.Emit(audit.Event{Kind: "approval.invalidated", Actor: "control-plane", PolicyVersion: v, Outcome: fmt.Sprintf("%d approvals", n)})
		}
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
	brokersRaw, _ := os.ReadFile(*brokersFile)
	adm := &admission.Admitter{Source: unknownSource{}, HeavyRequestBytes: *heavyMiB << 20,
		Thresholds: func() (admission.Thresholds, bool) { return admission.ThresholdsFrom(engine) }}
	if *node != "" {
		// Metrics only (kube-state-metrics, node-exporter): admission needs no
		// Kubernetes API permission (M1.2 A1; validated by cmd/admission-check).
		adm.Source = &admission.KSMSource{PromURL: *promURL, Node: *node, UsedQuery: *usedQuery, AgeQuery: *ageQuery,
			Client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}}
	}
	// Heavy work admitted or started since the facts were sampled isn't in
	// them yet; count it (an error counts as no room: fail closed).
	adm.Pending = func(since time.Time) int64 {
		n, b, err := ctl.HeavyCommittedByKind(ctx, since)
		if err != nil {
			return 1 << 50
		}
		return int64(n-b)*(*heavyMiB<<20) + int64(b)*(*buildMiB<<20)
	}
	svc := &api.Service{Environment: adm.Environment, Brokers: brokers, Ctl: ctl, Policy: engine, Tokens: signer, Audit: au,
		Owner: *owner, Origin: *origin, CSRFKey: readKey(*csrfKey)}
	svc.MonthlyUSD, svc.MonthDay = *monthlyUSD, *monthDay
	svc.BuildEffort, svc.RetryEffort, svc.SummaryModel = *buildEffort, *retryEffort, *summaryModel
	parkTime = svc.ParkTime
	for _, m := range strings.Split(*models, ",") {
		if m = strings.TrimSpace(m); m != "" {
			svc.Models = append(svc.Models, m)
		}
	}
	var prov *provisioner.Provisioner
	if *workerImage != "" {
		var kc *http.Client
		if strings.HasPrefix(*kubeAPI, "http://") {
			// Only for local end-to-end runs against a fake API (worker/e2e).
			log.Warn("Kubernetes API over plain HTTP: test setups only", "url", *kubeAPI)
			kc = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
		} else if kc, err = admission.NewKubeClient(*kubeCA); err != nil {
			log.Error("kubernetes CA", "err", err)
			os.Exit(1)
		}
		t := provisioner.Template{Image: *workerImage, RuntimeClass: *workerRuntime, ServiceAccount: *workerSA, PriorityClass: *workerPriority,
			MemoryRequest: *workerMemory, MemoryLimit: *workerMemory, CPURequest: *workerCPU, ControlURL: *workerControlURL,
			ModelGateURL: *modelGateURL, PolicyTemplate: *workerPolicyTemplate, TokenTTL: *workerTokenTTL, Mode: *workerMode,
			SearchURL: *searchURL, FetchURL: *fetchURL, OpsURLs: *workerOps}
		if err := t.Validate(); err != nil {
			log.Error("worker template", "err", err)
			os.Exit(2)
		}
		prov = &provisioner.Provisioner{Svc: svc, Ctl: ctl, T: t, Audit: au,
			Kube: &provisioner.HTTPKube{APIServer: *kubeAPI, Namespace: *workerNS, TokenFile: *kubeToken, Client: kc}}
		if *builderImage != "" {
			b := t
			req := *builderMemoryRequest
			if req == "" {
				req = *builderMemory
			}
			b.Image, b.MemoryRequest, b.MemoryLimit, b.CPURequest = *builderImage, req, *builderMemory, *builderCPU
			b.PolicyTemplate, b.ForgeURL, b.WorkspaceSize, b.GoProxy, b.GoProxyOpen = *builderPolicyTemplate, *forgeURL, *builderWorkspace, *goProxy, *goProxyOpen
			b.SearchURL, b.FetchURL, b.OpsURLs = "", "", "" // a build reaches the model and the forge, nothing else
			if err := b.Validate(); err != nil {
				log.Error("builder template", "err", err)
				os.Exit(2)
			}
			v := provisioner.VerifierTemplate{Image: *builderImage, RuntimeClass: *workerRuntime, ServiceAccount: *workerSA, PriorityClass: *workerPriority,
				MemoryRequest: req, MemoryLimit: *builderMemory, CPURequest: *builderCPU, ForgeURL: *forgeURL,
				Deadline: *verifierDeadline, WorkspaceSize: *builderWorkspace, GoProxy: *goProxy, GoProxyOpen: *goProxyOpen}
			if err := v.Validate(); err != nil {
				log.Error("verifier template", "err", err)
				os.Exit(2)
			}
			prov.Builder, prov.Verifier = &b, &v
			prov.AdmitVerifier = func() (bool, string) {
				ok, _, why := adm.Admit("verifier", true)
				return ok, why
			}
			log.Info("builder and verifier", "template", b.Describe())
		}
		for _, r := range strings.Split(*buildRuntimes, ",") {
			if r = strings.TrimSpace(r); r != "" {
				svc.BuildRuntimes = append(svc.BuildRuntimes, r)
			}
		}
		if *proposeURL != "" {
			fp := &api.ForgeProposer{URL: *proposeURL, Key: strings.TrimSpace(string(readKey(*proposeKey))),
				HTTP: &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil}}}
			svc.Propose = fp
			svc.Watcher = fp
			if *deployURL != "" {
				bd := &api.BrokerDeployer{ProposeBase: strings.TrimSuffix(*proposeURL, "/v3/pull"), DeployBase: strings.TrimRight(*deployURL, "/"), F: fp}
				svc.Deploy, svc.Release, svc.AppWatch = bd, bd, bd
			}
		}
		prov.Kill(ctx, restoreKill) // executions ended by restore recovery
		svc.Terminate = func(holders []string) { prov.Kill(context.Background(), holders) }
		log.Info("worker provisioner", "namespace", *workerNS, "template", t.Describe())
	}
	// One reading before the scheduler starts: otherwise its first pass can
	// find no facts yet and defer heavy work for a whole retry interval after
	// every restart (seen as a flaky e2e test, 2026-12-13).
	{
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := adm.Refresh(rctx); err != nil && *node != "" {
			log.Warn("resource facts at start", "err", err)
		}
		cancel()
	}
	// Phone notifications (ADR-0023 §6): content-free notices to the owner's
	// devices, when something new needs them or their work ended.
	if raw, err := os.ReadFile(*pushKey); err != nil {
		log.Info("phone notifications off", "reason", "no push key at "+*pushKey)
	} else if k, err := push.LoadKey(raw); err != nil {
		log.Error("phone notifications off", "err", err)
	} else {
		sub := *pushSubject
		if sub == "" {
			sub = *origin
		}
		svc.Push = push.New(k, sub)
		svc.Push.Client.Transport = &http.Transport{Proxy: nil}
		log.Info("phone notifications on")
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(30 * time.Second):
				}
				if err := svc.PushTick(ctx); err != nil && ctx.Err() == nil {
					log.Warn("phone notifications", "err", err)
				}
			}
		}()
	}
	go func() {
		lastState := ""
		for {
			if err := adm.Refresh(ctx); err != nil && *node != "" {
				log.Warn("resource facts", "err", err)
			}
			if st, why, _ := adm.State(); st != lastState {
				au.Emit(audit.Event{Kind: "admission.state", Actor: "control-plane", Outcome: st, Reason: why})
				lastState = st
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(*admitEvery):
			}
		}
	}()
	go func() {
		for {
			if n, err := ctl.ExpireArtifacts(ctx, time.Now().Add(-*retention)); err != nil && ctx.Err() == nil {
				log.Error("artifact retention", "err", err)
			} else if n > 0 {
				au.Emit(audit.Event{Kind: "artifact.expired", Actor: "control-plane", Outcome: fmt.Sprintf("%d artifacts", n)})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Hour):
			}
		}
	}()
	// The brokers file is a mounted Secret: when it changes (a broker added,
	// a key rotated) the new set takes over without a restart; an invalid
	// file keeps the current set (logged), as the policy does.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
			raw, err := os.ReadFile(*brokersFile)
			if err != nil || bytes.Equal(raw, brokersRaw) {
				continue
			}
			next, err := api.LoadBrokers(*brokersFile)
			if err != nil {
				log.Error("brokers file changed but is invalid; keeping the current set", "err", err)
				brokersRaw = raw
				continue
			}
			brokers.Replace(next)
			brokersRaw = raw
			au.Emit(audit.Event{Kind: "brokers.reloaded", Actor: "control-plane", Outcome: strings.Join(brokers.Names(), ",")})
		}
	}()
	if *historyEvery > 0 && *promURL != "" {
		go runHistory(ctx, log, au, ctl.DB(), *promURL, *historyEvery, *historySource, adm)
	}
	go func() {
		for {
			svc.RunResponsibilities(ctx) // due responsibilities queue first, then admission
			svc.RunAlertResponsibilities(ctx)
			svc.SweepReadOnlyVerifying(ctx)
			rep, err := ctl.Tick(ctx, adm.Admit)
			if err != nil && ctx.Err() == nil {
				log.Error("scheduler", "err", err)
			}
			if prov != nil {
				prov.Kill(ctx, rep.Kill)
				if err := prov.Pass(ctx); err != nil && ctx.Err() == nil {
					log.Error("provisioner", "err", err)
				}
				if err := prov.VerifyPass(ctx); err != nil && ctx.Err() == nil {
					log.Error("verifiers", "err", err)
				}
				svc.ProposeBuilds(ctx)
				svc.WatchPass(ctx)
				svc.DeployPass(ctx)
			}
			if rep.Admitted+rep.Deferred+rep.LeasesExpired+rep.Failed+rep.DeadlinesHit+rep.ApprovalsExpired > 0 {
				au.Emit(audit.Event{Kind: "scheduler.pass", Actor: "control-plane", Outcome: fmt.Sprintf(
					"admitted=%d deferred=%d leases_expired=%d failed=%d deadlines=%d approvals_expired=%d terminate=%d",
					rep.Admitted, rep.Deferred, rep.LeasesExpired, rep.Failed, rep.DeadlinesHit, rep.ApprovalsExpired, len(rep.Kill))})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(*tickEvery):
			}
		}
	}()
	servers := []*http.Server{
		// Bounded reads and writes: a slow client can't hold a connection
		// (artifacts are ≤ 8 MiB, decisions small).
		{Addr: *ownerListen, Handler: svc.OwnerHandler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute},
		{Addr: *workerListen, Handler: api.Limit(svc.WorkerHandler(), 16), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10},
		{Addr: *brokerListen, Handler: api.Limit(svc.BrokerHandler(), 32), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10},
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
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) { writeMetrics(w, adm, d) })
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
