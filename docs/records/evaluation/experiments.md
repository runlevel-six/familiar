# M0.3 experiment plan (E-01 – E-08)

Status of each experiment, what v2 already proves, what the experiment still has to show, and the
order. Generic text only; site measurements go to the private record (`local/docs/v3/`).
Each experiment ends in an ADR (see [../decisions/](../../decisions/)).

Statuses as in design §0.2. "Baseline evidence" is what the current implementation already shows;
it is not a substitute for the experiment's pass evidence.

## Order and dependencies

1. **E-02 policy** and **E-06 model gateway**: no cluster or spend needed; fixture tests on the laptop.
   They shape M1.1 directly.
2. **E-05 storage** and **E-03 durable execution**: laptop prototypes first (crash/restart fixtures),
   then a measured footprint. E-03 depends on E-05's storage choice.
3. **E-01 runtime**: needs a scratch model key (owner) and a small spend; the reasoning-path half
   gates M1.2. The coding half can wait for M3.
4. **E-08 UI**: an evaluation of sanctum against v3's single front door, after E-03 fixes the
   assignment model it has to show.
5. **E-07 capacity**: the method can be fixture-tested now (T-19); the real run is M2.4 and needs the
   inventory/metrics read path.
6. **E-04 sandbox**: deferred to M3.2 as the design allows ("Complete E-04 if needed"). Kata Jobs and
   Kata session pods stay the baseline. Installing Agent Sandbox would be a cluster change for the owner.

## E-01 Runtime

- Status: implemented 2026-12-12 for the reasoning path ([e01-runtime.md](e01-runtime.md), ADR-0009 proposed: OD-11); coding path (OpenHands vs builder) deferred to M3
- Baseline evidence: three engines are in production today, against v3's non-goal of "multiple
  production coding runtimes": Hermes (GIDEON, the watch officer), Goose behind our ACP supervisor
  (sanctum sessions; v2 D52, spike `docs/spikes/engine-hands-on.md`), Claude Code (the builder Jobs).
  S4 compared Goose with OpenCode 2 hands-on (crash resume, approvals, allow-always persistence, egress).
  The supervisor's controls (block resumed in-flight turns, deny on timeout, strip allow_always, profile
  tamper check, fs/terminal capability removal) are runtime-independent and reusable.
- To show: Pydantic AI as the reasoning candidate against Goose on the same tasks (architecture
  research, external scope, diagnosis, denied tool, cancel, restart). OpenHands only as coding challenger
  at M3. Inspect writable skill/memory paths, direct egress, credentials, provider compatibility.
- Note: Pydantic AI is a library, not an engine: our Go control plane would host a Python worker.
  The comparison must count the supervisor work it replaces as well as what it would need.
- Needs from the owner: a scratch model key and a spend ceiling for the runs.

## E-02 Application policy

- Status: verified (spike, two runs 2026-12-12: [e02-policy.md](e02-policy.md)); ADR-0002 accepted by the owner (Go predicates, R1–R9). Production evaluator is M1.1 work
- Baseline evidence: no policy engine. Each broker hard-codes its rules in Go tables (e.g. work-repo's
  per-profile path table, repo-read's allowlist, web-read's approval file). Decisions are pure-ish
  and fail closed, but there is no shared typed decision contract, no `require_approval`/`defer`
  outcome, no policy version and no activation audit.
- To show: typed policy cases (deny precedence, missing/invalid inputs, approval-bound digest,
  resource defer, version/reload, evaluation cost limits) against (a) embedded `cel-go`, (b) plain Go
  rules behind the same contract, (c) OPA embedded or Kyverno Authz as a reference point only.
  Measure binary size, dependency count, and evaluation latency.
- Constraint to weigh: the `tools` module has no third-party dependencies (v2 threat T8, "minimal broker
  deps"). `cel-go` brings protobuf and others. Run the experiment in a separate module under `spikes/`
  so `tools/go.mod` is untouched until an ADR is accepted.
- Workload admission: native ValidatingAdmissionPolicy is already in use (sanctum session pods);
  Kyverno is not installed. Default: stay with native CEL unless a requirement needs mutation/generation.

## E-03 Durable execution

- Status: verified 2026-12-12 ([e03-durable-execution.md](e03-durable-execution.md), ADR-0005: narrow persisted controller; §6.1 amendments proposed)
- Baseline evidence: no workflow engine. State is files on PVCs (sanctum sessions: meta.json +
  events.jsonl) and Gitea issue labels (the build dispatcher). The supervisor's crash recovery and the
  dispatcher's Job deadlines are the nearest equivalents. No leases/fencing tokens, no outbox.
- To show: crash/restart, durable approval wait with no live worker, cancellation, event dedupe,
  ambiguous side effect, lease fencing, child budget, history data policy; resident overhead.
  Candidates: a narrow persisted controller in Go on E-05's store (expected default), Temporal, Restate.
  Temporal's server plus its database is a large resident cost on this node; measure, don't assume.

## E-04 Sandbox lifecycle

- Status: closed 2026-12-13 by ADR-0015 (provisioner-made Kata pods; Agent Sandbox not adopted)
- Baseline evidence: Kata Jobs (builder, feed-reader) and Kata session pods with a pinned pod shape
  enforced by ValidatingAdmissionPolicy; the build namespace has no such admission policy yet.
- Kept for v3 regardless: Jobs for short deterministic tasks; no warm pools.

## E-05 Storage

- Status: verified 2026-12-12 ([e05-storage.md](e05-storage.md): laptop, Linux container, cluster Job); ADR-0004 accepted by the owner (SQLite/ncruces on local NVMe, S1–S10). Remaining validation is M1 work, listed in the ADR
- Baseline evidence: JSON/JSONL files on ceph-block PVCs, written by tmp+rename. No database.
- Candidates: SQLite on the owner-provisioned NVMe (a static local PV exists for the builder's
  workspace), or on ceph-block; existing PostgreSQL: there is no shared instance, only app-owned ones,
  so this means a new service. Filesystem artifacts vs the cluster's object store.
- To show: concurrent transactions, migrations, consistent backup (SQLite online backup / `VACUUM INTO`,
  not a raw copy) and restore after interruption; how the site's PVC backup reaches the chosen volume.
- Constraint: a Go SQLite driver is a new dependency (pure-Go driver is large; cgo driver complicates
  the static distroless builds). Weigh with E-02's dependency question.

## E-06 Model gateway

- Status: verified on the laptop 2026-12-12 ([e06-model-gateway.md](e06-model-gateway.md), ADR-0003); reservation code on `v3`, not deployed
- Baseline evidence (code-verified): model-gate holds keys from files, strips client auth headers,
  per-role listeners, exact model and beta allowlists, `max_tokens` cap/clamp, hosted/server tools and
  URL/file sources refused, strict JSON, no cross-provider fallback, per-role USD hour/day budgets.
  **Gap:** budgets are check-then-add: concurrent requests all pass the check, so overspend grows with
  concurrency; `count_tokens` skips the check. Design §4.3 and T-10 require reservation.
  **Gap:** no data-class/destination check (all roles go to one approved provider today).
- To show: reservation before forwarding (estimated max cost from `max_tokens` × output price + input
  estimate), reconcile on completion, concurrency limit per role; destination/class policy input.
  LiteLLM stays rejected unless a real need appears (v2 §4.1 records two 2026 supply-chain compromises).

## E-07 Capacity and right-sizing method

- Status: implemented 2026-12-12 ([e07-rightsizing.md](e07-rightsizing.md), ADR-0006 proposed; policy values OD-9, history OD-3). VPA comparison not run (not installed)
- Baseline evidence: node memory requests are the binding constraint (site record), physical usage far
  lower. Familiar has quotas per namespace and low non-preempting PriorityClasses; no dynamic admission.
- Finding: the site's Prometheus retention is shorter than the design's 30/90-day windows. Options:
  report on the available window with coverage stated; recording rules for daily per-container
  aggregates; or a retention change (owner).
- To show: fixture-tested aggregation (T-19), then the real read-only run in M2.4. VPA in
  recommendation mode only if its footprint fits (not installed).

## E-08 UI

- Status: implemented 2026-12-12 (desk + code review, [e08-ui.md](e08-ui.md), ADR-0007: evolve sanctum)
- Baseline evidence: sanctum: Authelia owner auth, Origin + CSRF checks, strict CSP, inert Markdown
  rendering (DOM + textContent, links not clickable), SSE with Last-Event-ID replay, image uploads,
  approval cards, merge at the reviewed head SHA.
- v3 gap: the owner picks a phase/profile per session (v2 D57/D58); v3 R-01/D-01 want one conversation
  that delegates without choosing profiles or relaying handoffs. Approval cards bind to the engine's
  request id, not to an effect fingerprint (S-05).
- Expected outcome: evolve sanctum (least effort), replacing the phase picker with conversation +
  assignment views, and approval objects issued by the control plane.
