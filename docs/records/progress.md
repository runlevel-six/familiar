# familiar — implementation ledger

The durable record of familiar's progress, for whichever session picks it up next. (Entries before 2026-12-14
call this design "v3"; see [rename.md](rename.md).) Read with
[design.md](../design.md) (the baseline), [decisions/](../decisions/) and [threat-model.md](../threat-model.md).
Statuses follow design §0.2: `not-started`, `in-progress`, `blocked`, `implemented`, `verified`,
`accepted`, `superseded`. Session notes at the bottom are append-only.

## Where things are

| Record | Location |
|---|---|
| Design baseline | `docs/design.md` (rev 1.0, 2026-12-12) |
| This ledger | `docs/records/progress.md` |
| ADRs | `docs/decisions/` (index and template in its README) |
| Evaluation plans, generic results | `docs/records/evaluation/` |
| Threat model and S-ID → control → test map | `docs/threat-model.md` |
| **Private** records (site numbers, live evidence) | `local/docs/v3/` in the `local/` repository (gitignored, never pushed; ADR-0001) |
| Private site profile (owner-curated) | the owner's private site-profile repository (see `local/` records for its location) |
| v2 design, decision log D1–D71 | `docs/v2/DESIGN.md`; v2 front-door plan `docs/v2/proposals/one-front-door.md` |
| v2 component reference | `docs/v2/reference/*.md` |
| Branch | `v3` (from main at 2213e57). Merge to main / push only on the owner's word |

## Baseline commands (T-01)

Run from the repository root. All three Go modules are in `go.work`.

```sh
for m in tools model-gate frontdoor; do (cd $m && go vet ./... && go test -count=1 ./...); done
for f in deploy/v2/familiar/argus/argus_test.py deploy/v2/familiar/log-keeper/log_keeper_test.py \
         deploy/v2/familiar/hermes/memory_auditor_test.py deploy/v2/familiar/hermes/memory_pending_test.py; do
  python3 -I "$f"; done
scripts/check-private.sh --all      # denylist scan of every tracked file (needs local/denylist.txt)
```

There is no CI in the repository; images run their module's tests in the build's test stage.
Cluster-side tests (`deploy/v2/tests/*`) are manual and need the owner's approval for the admin kubeconfig.

## Milestones

| Milestone | Dependencies | Status | Evidence / next action |
|---|---|---|---|
| M0 | None | **accepted** (owner, 2026-12-12) | M0.1, M0.2 implemented 2026-12-12; M0.3 in progress (E-02 done, [experiments.md](evaluation/experiments.md)); owner decisions open (below) |
| M1 | M0 selected foundation | in-progress | M1.1 slices planned below |
| M2 | M1 minimum policy/model/broker foundation | not-started | — |
| M3 | M1, M2 assignment foundation | not-started | — |
| M4 | M2, M3 verified execution/approval | not-started | — |
| M5 | M4, applicable deployment boundaries | not-started | — |

## Work items

### M0 — Baseline and decisions

| Item | Reqs | Status | Paths / evidence | Next action |
|---|---|---|---|---|
| M0.1 Inventory, reuse map, S-ID coverage | R-16, T-01 | implemented | [evaluation/m0-baseline.md](evaluation/m0-baseline.md), [threat-model.md](../threat-model.md); private `baseline-2026-12-12.md` | Owner review at M0 exit |
| M0.2 Ledger, ADR template, threat-model map, private locations, baseline commands | R-16 | implemented | this file; ADR-0001; baseline run 2026-12-12 (all pass after one test fix) | — |
| M0.3 E-01 … E-08 | R-07, R-13, R-16, T-02 | in-progress | plan: [evaluation/experiments.md](evaluation/experiments.md); E-02 verified (spike `spikes/e02-policy/`, [results](evaluation/e02-policy.md), ADR-0002 accepted: Go predicates under owner requirements R1–R9); E-06 verified on laptop (model-gate reservation, ADR-0003; not deployed) | E-01 (reasoning) implemented, ADR-0009 proposed (OD-11); E-02/03/05/06 verified; E-07/E-08 implemented; E-04 and E-01's coding half deferred to M3 |
| M0.4 CI/security regression harness, deployment envelope, migration/rollback plan, amendments | R-13, R-16, T-02 | implemented | `scripts/check.sh`, `.github/workflows/check.yml` (draft; OD-5), [resource-envelope](evaluation/resource-envelope.md) (OD-10), [migration-plan](migration-plan.md), amendments A1–A3, [m0-exit.md](m0-exit.md) | Owner decisions OD-3/5/9/10; E-01 |

M0 exit (design §13): reproducible baseline, selected stack and unresolved gates, known resource budget,
trust-boundary diagram; T-01, T-02 and baseline security tests recorded; no autonomous effects enabled.

### M1 — Trusted foundation and engineering partner

M1.1 is built as vertical slices in a new Go module `controlplane/` (in `go.work`; dependencies limited to the
ADR-0004 SQLite driver set, enforced by the harness). Each slice: code + positive and malicious-request tests
in `scripts/check.sh` + ledger + reviewed push. No cluster changes without the owner.

| Slice | Content | Reqs / cases | Status |
|---|---|---|---|
| M1.1-S1 Foundation | module skeleton; `internal/db` (ADR-0004 opener, migrations, backup, restore witness); `internal/policy` (ADR-0002 engine + pred, policy file loader, fail-closed reload, version audit); `internal/audit` (enforcement-point audit events to stdout for log-keeper, sequence + journal high-water); `cmd/familiar-control` with health; harness dependency allowlist | R-08, S-01, S-06, S-13, S-19; T-03 (loader half), T-36 (emitter half) | implemented |
| M1.1-S2 Identity + owner/worker API | owner listener (Authelia `Remote-User`, Origin, CSRF) and worker listener separated; execution tokens (HMAC, audience, expiry, fence-bound, revocable by fence); assignment API on the ADR-0005 controller; approvals list/decide | S-02, S-05, S-17; T-03, T-11, T-12 | implemented |
| M1.1-S3 Broker decision API | brokers present their service identity + the worker's execution token + typed action/resource; control plane derives the principal (never from the caller), evaluates policy, returns decision + fingerprint; approvals as control-plane records | S-01–S-05; T-03, T-04, T-12 | implemented |
| M1.1-S4 Model gateway | destination/class enforcement from control-plane-signed execution claims; partial charging of client-cancelled streams (E-01 finding) | S-16, S-11; T-05, T-06, T-10 | implemented |
| M1.1-S5 Resource admission minimum | read-only node/pod facts + thresholds from policy data; admit/defer/heavy-slot accounting for the controller; envelope measurement | R-13, S-11; T-17, T-18 | implemented |

| M1.1-S6 Scoped artifact storage | content-addressed artifacts with labels (class, provenance) in the control plane database; workers put/get only their own assignment's; labels only rise (S-07); checkpoints must name a stored artifact; quotas and retention | S-07, S-19, R-08; T-05 (artifact path), T-36 | implemented |

M1.2: slices S1–S7 in [m1.2-plan.md](m1.2-plan.md) (owner decisions OD-14 release, OD-15 v3 model gateway, OD-16 worker capacity). M1.3–M1.5 as in design §13.

### M2 – M5

Not started. Work items are as listed in design §13 (M1.1–M1.5, M2.1–M2.6, M3.1–M3.5, M4.1–M4.5,
M5.1–M5.4); they are copied here as each milestone begins, with their requirement IDs.

### Builds beyond Go (owner, 2026-12-14)

Builds support the `go` and `kustomize` toolchains only (`controlplane/internal/policy/document.go`). The owner
wants GIDEON to build on all their GitHub repositories, including TypeScript and Python ones and private ones.

| Item | Status | Content | Next action |
|---|---|---|---|
| X-1 TypeScript toolchain | verified on a live deployment ([ADR-0019](../decisions/0019-node-and-python-toolchains.md) accepted) | A `node` builder and verifier image family (pinned by digest). Dependencies only through an in-cluster npm proxy, the way Go modules use the module proxy: no open egress. Lockfile-only installs (`npm ci`), with install scripts off by default because they run code from the registry. Default checks: typecheck, lint and tests, as each repository declares them. Its own resource envelope (Node builds use more memory than Go). First repository: the owner's TypeScript project | Done (a Node-specific resource envelope not yet needed: the first build fit the builder's) |
| X-2 Python toolchain | verified on a live deployment (ADR-0019 accepted) | A `python` image family. Dependencies through an in-cluster PyPI proxy, installed from a hash-locked file (`--require-hashes`, as the worker image does). Default checks: lint and tests. First repository: the owner's Python project | Done |
| X-3 Private GitHub repositories | verified on a live deployment (amended design; [ADR-0018](../decisions/0018-private-github-repositories.md) accepted, as amended) | Fetch with the read-only App; the build's `familiar/` branch goes in the private repository itself (the push App's installation on the owner's account, selected private repositories only) and the pull request opens within it; destination `forge:github-private` (`internal-private`), granted only while GitHub says the repository is private | Done |
| X-4 Repository reads in conversations | verified on a live deployment ([ADR-0020](../decisions/0020-repository-reads-in-conversations.md) accepted) | `repo-read` as a v3 read broker: the policy's GitHub repositories, read with the read-only App; each call decided for `repo.read` on `repo:<id>`, the result labelled with the repository's class; listing filtered by grants (and raising the class when it names a private repository); front-door scopes include `repo.read` | Done (worker guard in place; conversation scopes set by the control plane) |

Public Go repositories are configured in the site policy one project each.

## Acceptance cases (design §13.2)

| Case | Status | Evidence |
|---|---|---|
| T-01 | verified | `scripts/check.sh` (all suites pass, 2026-12-12); manual cluster tests listed in m0-baseline.md, not re-run |
| T-02 | verified | Footprints measured (E-02/03/05/06/07); envelope approved (OD-10); worker measured in cluster (resource-envelope.md) |
| T-03 – T-38 | see record | Case by case, 2026-12-20: [acceptance-2026-12-20.md](acceptance-2026-12-20.md) (12 verified, 14 fixture, 11 partial, 1 deferred) |

## Owner decisions

| # | Question | Status |
|---|---|---|
| OD-1 | What happens to the in-flight v2 work (M6 milestone 3: start-form fix built but not deployed; steps 5–7) now that v3 replaces chosen-per-session phases? | **decided 2026-12-12 (owner): stop v2 development and move to v3.** No further v2 feature work; the undeployed 0.9.1 start-form fix stays undeployed. v2 components stay running as the live system and its protections stay in place until each v3 replacement is verified (design §12 migration rule) |
| OD-2 | Policy condition backend (ADR-0002) | **decided 2026-12-12 (owner): Go predicates, under nine requirements** recorded verbatim in ADR-0002 (declarative owner-controlled policy deployable without images; generic typed parameterized composable primitives; ordinary authority changes are configuration; contract and parity tests kept; no central authorization service or extra dependencies for CEL's sake; representative future policies exercised; limitations and CEL reconsideration criteria documented) |
| OD-3 | History for right-sizing | **decided 2026-12-12 (owner): daily aggregates in the v3 SQLite DB, no Prometheus change, under 11 requirements** (backfill from the retention window; mergeable fixed-bucket histograms with versioned bounds, maxima kept separately; per-container working set, RSS, CPU, requests/limits, restarts, OOMs, throttling/eviction where available; data-quality provenance; stable workload identity + revisions; 15-min cluster aggregates; retention 1 year daily / 180 days cluster, configurable; bounded, admission-aware, incremental collection; idempotent, gap-detecting, backfilling; recommendations from 14 days allowed with stated uncertainty; evidence, never authorization). Recorded in ADR-0008 |
| OD-4 | Scratch model key and spend ceiling for E-01 | proposed to owner 2026-12-12: a separate provider workspace with a small spend limit; key stored by the owner in the local keychain; used only by a laptop model-gate with a daily budget; key deleted after E-01 |
| OD-5 | CI | **decided 2026-12-12 (owner): enable and push `v3` (no merge to main)** after a review of all unpublished commits; GitHub-hosted runners only; no secrets/OIDC/self-hosted; SHA-pinned actions, minimal permissions, persist-credentials false; push/pull_request only; timeouts + concurrency; v3-check.sh stays canonical; public-safe logs; dependency-boundary check for brokers; record the first run. Does not authorize merging, branch-protection changes, releases or deploys |
| OD-6 | Storage engine (ADR-0004) | **decided 2026-12-12 (owner): SQLite via ncruces, control plane only, local-nvme + host SQLite backup, requirements S1–S10** (recorded in ADR-0004); file store not retained as a backend |
| OD-8 | Lifecycle amendments and retry of proven-not-applied effects (ADR-0005) | **decided 2026-12-12 (owner): all six transitions approved; automatic retry of eligible non-idempotent effects approved when trusted reconciliation proves the effect did not occur and no earlier attempt can still commit** — under 14 requirements recorded in ADR-0005 ("reliable autonomous recovery with bounded risk") |
| OD-10 | M1 resource envelope | **decided 2026-12-12 (owner): approved** — control plane 64Mi/256Mi and worker ≤512Mi + Kata overhead as provisional allocations to measure; E-01 must show the runtime fits; scheduling vs physical accounting; migration overlap without double-counted capacity; heavy concurrency 1 (configurable owner policy), exclusive with builds; light work allowed; build headroom preserved; control plane and enforcement prioritized over workers, interactive over background; safe recovery from worker OOM/eviction; evidence in the ledger; a larger need comes back to the owner (resource-envelope.md) |
| OD-9 | Right-sizing policy values | **decided 2026-12-12 (owner): endorsed for M2's first assessment, revisit after the first cycle**, with 11 qualifications (configurable policy, memory-request reductions only, limits preserved unless justified, 7d/90% are minimums, histogram-based statistics, increases never suppressed, aggregate risk incl. rollout capacity/Kata/Familiar budget, post-change health + coverage before further cuts, criticality rules, full initial report contents, outcome tracking). Recorded in ADR-0006 |
| OD-7 | Cluster storage benchmark | **authorized 2026-12-12 for that experiment only; done and cleaned up** (session note below; private `e05-cluster-bench-2026-12-12.md`). Grants no standing admin access |
| OD-12 | M0 exit / M1.1 start | **decided 2026-12-12 (owner): M0 accepted, M1.1 started** with 12 points of guidance (session note "OD-11, M0 accepted") |
| OD-13 | ADR-0004 amendment P1: artifacts as database rows, not files | **decided 2026-12-12 (owner): approved**; owner also asked for the deployment manifests to be prepared (not applied) |
| OD-14 | Release from private to public context (research briefs) | **decided 2026-12-12 (owner): approved with R1–R7** — ADR-0010 |
| OD-15 | v3 model gateway: separate instance vs shared redeploy; frontier data ceiling; prompt caching | **decided 2026-12-12 (owner): separate v3 instance, own credential/workspace; Anthropic ≤ internal-private; restricted never to any model; caching on; internal budgets mandatory; architecture only, no spend limit or deployment** — ADR-0003 amendment |
| OD-16 | Node capacity for v3 workers (room under the 92% admission threshold) | **decided 2026-12-12 (owner): investigate and prepare a separate owner-reviewed right-sizing plan; no storage change, v2 scale-down or threshold raise yet** — m1.2-plan.md (site details private) |
| OD-17 | M3 builder runtime and direction | **decided 2026-12-13 (owner): v3's own Pydantic AI worker in a distinct builder profile, reusing Pydantic AI Harness components, subject to a bounded spike against Goose (prefer Pydantic AI if broadly comparable; reconsider on material evidence); builder requirements B1–B13; one pilot project; as far as possible today** — ADR-0014 |


## Session notes

## Session 2026-12-12 / M0 start: records, baseline, inventory
- Starting revision / branch: `v3` at 2213e57 (same as main; main is 2 commits ahead of origin/main). Untracked at start: `docs/v3/design.md`, `frontdoor/cmd/session/session` (a stray local build of the session binary; left alone, not committed).
- Work items and requirements: M0.1, M0.2 (R-16, T-01).
- Changes and paths: `docs/v3/{progress.md,threat-model.md}`, `docs/v3/decisions/{README.md,0001-…}`, `docs/v3/evaluation/{m0-baseline.md,experiments.md}`; test fix `frontdoor/cmd/supervisor/profiles_test.go` (skip non-directories in profiles/: a macOS `.DS_Store` failed the baseline); private baseline record in `local/`.
- Verification: `go vet` clean in all three modules. `go test` passed in tools (33 packages) and model-gate; frontdoor failed `TestShippedProfiles` on `.DS_Store`, passed after the fix. Python unit tests and `check-private.sh --all`: see m0-baseline.md.
- Security cases exercised / still unverified: none exercised against the cluster; manual cluster tests (a5, a6, containment drill, red team) not re-run.
- Resource measurements: a live requests/usage snapshot taken read-only (private record). No peaks measured.
- Decisions: ADR-0001 (record locations, v2 relationship, branch).
- Blockers / owner decisions: OD-1 asked.
- Current state: committed on `v3` (not pushed); private record committed in `local/`.
- Next concrete action (superseded by the E-02 note below).
## Session 2026-12-12 (cont.) / E-02 policy spike
- Starting revision / branch: `v3` at 9e7704c.
- Work items and requirements: M0.3 / E-02 (D-11; S-01, S-02, S-05).
- Changes and paths: `spikes/e02-policy/` (own module, not in go.work), `docs/v3/evaluation/e02-policy.md`, ADR-0002 (proposed).
- Verification: `cd spikes/e02-policy && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...` → ok, 64 subtests (22 cases × 2 backends, 20 reload cases) + CEL type/cost tests. Benchmarks and sizes in the results file.
- Security cases exercised: fixture versions of T-03 (forged/missing facts, evaluator failure closed) and T-12's evaluator half (digest/expiry/revocation/version binding). Replay/consumption unverified (needs the approval store, E-03).
- Resource measurements: binary size only (CEL 10.3 MB vs 2.7 MB); no cluster measurement.
- Decisions: ADR-0002 — contract + fail-closed reload accepted by implementer; backend = OD-2 (owner).
- Blockers / owner decisions: OD-1, OD-2 asked.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-06 — add spend reservation (estimate from max_tokens × output price + input bytes bound) and a per-role concurrency limit to model-gate with a concurrent-overspend test; record in `evaluation/e06-model-gateway.md`. Prerequisite: none (model-gate is dependency-free; no deploy without owner OK).

## Session 2026-12-12 (cont.) / OD-1, OD-2 answered; E-02 run 2
- Starting revision / branch: `v3` at bd7a481.
- Owner decisions: OD-1 — stop v2 development, move to v3 (v2 stays live, protections in place; 0.9.1 not deployed). OD-2 — Go predicates under requirements R1–R9 (recorded in ADR-0002).
- Work items and requirements: M0.3 / E-02 (D-11; S-01, S-02, S-04, S-05, S-07, S-11, S-16, S-20).
- Changes and paths: `spikes/e02-policy/` reworked — `policy/` (document with grants, destinations, skills, templates, data, named conditions; scope intersection; information-flow check; content-bound version), `pred/` (generic primitives; replaces the app-specific `gocond/`, deleted), `celcond/` (test-only), `parity/`, `scenarios/` (+ `testdata/policy.json`). ADR-0002 accepted; `evaluation/e02-policy.md` run 2.
- Verification: `cd spikes/e02-policy && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...` → parity 119 and scenarios 35 tests/subtests pass, 0 fail. One defect found by the scenarios (data lists as `[]any` ⇒ condition errors ⇒ deny) and fixed.
- Security cases exercised (fixture level): T-03 (forged/missing facts, evaluator failure, invalid documents), T-05 evaluator half (private context to public destination), T-06 evaluator half (unapproved/disabled destination, no fallback), T-12 evaluator half (approval binding), T-23 evaluator half (optimizer has no grant on admission policy), T-32/T-33 evaluator half (unapproved/revoked skill, skill can't widen). Approval consumption/replay and broker-side enforcement unverified (M1).
- Resource measurements: pred binary 2.8 MB, 0 third-party modules.
- Blockers: none.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-06 — model-gate spend reservation (reserve worst-case cost from max_tokens × output price + input bound before forwarding; reconcile on completion; release on error) and per-role concurrency limit, with a concurrent-overspend test and `count_tokens` budget check; results in `evaluation/e06-model-gateway.md`. Change stays in the working tree/branch; no deploy (v2 model-gate is live; deploying needs owner OK).

## Session 2026-12-12 (cont.) / E-06 model gateway
- Starting revision / branch: `v3` at 7b05538.
- Work items and requirements: M0.3 / E-06 (R-07, R-14; S-11, S-12, S-16; T-10).
- Changes and paths: `model-gate/reserve.go` (new), `budget.go`, `config.go` (`bytes_per_token_estimate`, `max_concurrent_requests`), `proxy.go` (reserve after body checks, settle on every exit), `main.go` (log recovered reservations), `metrics.go`, `gate_test.go` (one expectation changed: the documented overshoot is gone), `reserve_test.go` (new); `docs/reference/model-gate.md`; `evaluation/e06-model-gateway.md`; ADR-0003.
- Verification: `cd model-gate && go vet ./... && go test -count=1 -race ./...` → ok (12 new tests listed in the evaluation record).
- Security cases exercised: T-10 gateway half (concurrent spend bounded, concurrency cap, uncertain outcomes charged, restart). Not against the real provider (no spend authorized).
- Resource measurements: none new; real-role reservation sizes computed from the base config's prices and caps (all fit their hourly budgets; largest Opus design $1.94 of $5).
- Decisions: ADR-0003 (keep model-gate; reservation). **Deploy needs the owner**: the live v2 model-gate serves GIDEON, sessions and builds; the change alters 429 behaviour near window ends. Not requested yet: v3 will deploy it with M1 unless the owner wants it earlier.
- Blockers: none.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-05 storage — a laptop prototype comparing SQLite (pure-Go driver: a new dependency → owner decision under OD-2's spirit; cgo driver complicates static builds) against an append-only JSON/JSONL file store with fsync + rename (v2's pattern) for the domain records in design §6 (assignments, approvals with atomic consume, executions with leases, audit refs): concurrent transactions, migration, crash/interrupted-write recovery, consistent backup/restore. Record the site's backup coverage in the private record. Then E-03 on the chosen store.

## Session 2026-12-12 (cont.) / E-05 durable storage
- Starting revision / branch: `v3` at 962e7d1. Owner said "go ahead with E-05".
- Work items and requirements: M0.3 / E-05 (D-14; R-09; S-12, S-13, S-17, S-19; T-11/T-22/T-25 store halves).
- Changes and paths: `spikes/e05-storage/` (store contract, sqlitestore with ncruces and modernc drivers, dependency-free filestore, shared storetest suite with SIGKILL crash test, `cmd/e05bench`); `evaluation/e05-storage.md`; ADR-0004 (proposed).
- Verification: `cd spikes/e05-storage && GOWORK=off go test -count=1 -race ./...` → 47 tests/subtests pass (filestore 22, sqlitestore 25). Crash tests: 300 acknowledged iterations recovered on each store. Benchmarks on the laptop in the evaluation record; like-for-like (full device flush) all ~4 ms/commit.
- Cluster facts read (read-only) to inform the choice; details in the private ledger.
- Security cases exercised: store halves of T-11 (crash/restart, lease fencing), T-12 (single-use approval consume under concurrency), T-22 (backup during writes, restore, integrity), T-25 (idempotent operation record, fenced completion). Not power loss.
- Resource measurements: laptop only. Cluster commit latency unmeasured (OD-7).
- Decisions: ADR-0004 proposed — SQLite (ncruces) in the control plane only, local-nvme PV + host SQLite backup, content-addressed artifact files, no PostgreSQL. Driver acceptance is OD-6.
- Blockers / owner decisions: OD-6, OD-7 asked.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-03 durable execution — a narrow persisted controller in Go on the `store.Store` contract (assignment lifecycle of design §6.1 with transition validation, attempts, deadlines, approval wait with no live worker, cancellation that fences, timers, trigger dedupe, child-budget bound), crash/restart tests, against the SQLite store if OD-6 is accepted (file store otherwise); Temporal/Restate compared by desk + footprint only unless the narrow controller fails a case.

## Session 2026-12-12 (cont.) / E-05 hardening and cluster benchmark (OD-6, OD-7)
- Starting revision / branch: `v3` with E-05 run 1 uncommitted (committed together with this).
- Owner decisions: OD-6 SQLite/ncruces with requirements S1–S10; OD-7 bounded cluster benchmark authorized (constraints: admin kubeconfig from the laptop only, restricted pod, scratch storage only, pre-checks, bounded limits, tail latencies, full cleanup, evidence in the ledger, no standing access).
- Changes and paths: `spikes/e05-storage/sqlitestore/` (pool 1 writer + 2 readers; pragmas incl. auto_vacuum first, temp_store, WAL cap; owner-only files; journal + restore recovery `RecoverIfRestored`/`ResolveUncertain`; epoch fences; retention `PruneAudit`; `Stats`/`Checkpoint`; inventory schema with FKs + queries), `hardening_test.go`, `cmd/e05bench` (commit/memory/inventory modes), `cluster/bench.yaml`; `evaluation/e05-storage.md` (runs 1–4); ADR-0004 accepted.
- Verification: `GOWORK=off go test -count=1 -race ./...` (macOS) pass; Linux container (distroless, tmpfs 24m): all sqlitestore tests incl. real ENOSPC and filestore tests pass. Three defects found by the new tests and fixed (journal sequence reuse in restore recovery; ncruces ignoring auto_vacuum after WAL; ncruces WAL/SHM file modes).
- Cluster (OD-7): a bounded benchmark on a live cluster under the constraints above (pre-checks, a restricted namespace with deny-all networking, a scratch local PV and a temporary network-storage PVC, a restricted runc Job without a token). Result: local NVMe with ncruces committed in low single-digit milliseconds at p99 (modernc about twice as slow); network block storage was two orders of magnitude slower at the tail. Node load unchanged; cleanup verified; the kubeconfig never left the laptop. Figures in the private ledger.
- Security cases exercised: store halves of T-11, T-12, T-22 (restore drill on synthetic state), T-25; S-05/S-12/S-17 restore semantics.
- Decisions: ADR-0004 accepted. Remaining validation (M1): witness exchange with the audit sink, real-state restore drill, cache_size bound, storage metrics/alerts, retention values, owner-created PV and inclusion in the host's backup.
- Blockers: none.
- Current state: committed on `v3`, not pushed; private record committed in `local/`.
- Next concrete action: E-03 durable execution — a narrow persisted controller on the SQLite store (assignment lifecycle of design §6.1 with transition table, attempts, deadlines/timers, approval wait with no live worker, cancellation that fences, outbox dispatch with reconciliation, trigger dedupe, child-budget bound), crash/restart tests; Temporal/Restate by desk + footprint unless the narrow controller fails a case.

## Session 2026-12-12 (cont.) / E-03 durable execution
- Starting revision / branch: `v3` at 8e8d0bd. Owner said "go ahead with E-03".
- Work items and requirements: M0.3 / E-03 (D-12; R-06, R-09; S-04, S-05, S-11, S-12, S-17; T-11, T-25, T-27 controller halves).
- Changes and paths: `spikes/e03-exec/` (controller on SQLite: transition table, executions as fences, Tick scheduler, approvals as durable waits, outbox + reconcile, triggers, child budgets, data policy; tests; `cmd/e03bench`); `evaluation/e03-durable-execution.md`; ADR-0005.
- Verification: `cd spikes/e03-exec && GOWORK=off go test -count=1 -race ./...` → ok; `TestCrashRecovery` run 6× (~160 SIGKILL restarts incl. kills between dispatch mark and broker call, and between broker effect and result record): no effect performed twice, all assignments terminal, no unsettled operations.
- Measurements: controller process ~16 MiB RSS, 0.42 ms CPU per lifecycle (~15 commits); Temporal dev all-in-one 116–123 MiB idle, Restate 1.8.1 ~210 MiB idle (Podman, laptop); SDKs add 25 / 14 modules. No cluster use.
- Security cases exercised: controller halves of T-11 (restart, approval wait without worker, cancellation fencing), T-12 (approval bound + consumed once), T-25 (ambiguous effect reconciled, child budget bounded), T-27 (dedupe, cooldown, loop guard).
- Decisions: ADR-0005 accepted (narrow controller); §6.1 amendments proposed → OD-8.
- Blockers: none for M0 progress; OD-8 needed before M1 implements the lifecycle.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-07 method (fixture-level right-sizing aggregation, T-19) or E-08 (sanctum evolution evaluation) — both need no cluster changes; E-01 waits for OD-4 (scratch model key + spend ceiling). Then M0.4 (CI harness proposal OD-5, resource envelope, migration/rollback plan, consolidated design amendments).

## Session 2026-12-12 (cont.) / OD-8 implemented: recovery and retry requirements
- Starting revision / branch: `v3` at af56233.
- Owner decision: OD-8 approved (six transitions; automatic retry of eligible effects proven not applied and unable to commit later) with requirements L1–L14 (ADR-0005).
- Changes and paths: `spikes/e03-exec/ctrl` (schema: not_before, start_failures, op_attempts, reconcile_tries, next_try; outbox rewritten: effect policy, verdicts with proof, settle, revalidation, CAS claim, approval continuation, OwnerResolve, audit; ctrl: backoff, StartFailed, Resume revalidation, RevokeApproval, verification voids approvals, terminal cleanup); tests rewritten/extended; `docs/v3/design.md` rev 1.1 (§6.1 diagram + recovery rules A1, §6.2 reconciliation/retry A2, T-11/T-25 extended, T-37/T-38 added, D-11/D-12/D-14 statuses A3, §17 amendment log); ADR-0005; evaluation run 2.
- Verification: `GOWORK=off go test -count=1 -race ./...` → 45 pass; crash test ×6: 30/30 completed each run, no duplicate effects.
- Security cases exercised (controller halves): T-11, T-12, T-25, T-37, T-38; S-05, S-12, S-17 preserved.
- Blockers: none.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-07 method (fixture right-sizing aggregation, T-19) or E-08 (sanctum evaluation); E-01 waits on OD-4; then M0.4.

## Session 2026-12-12 (cont.) / E-07 right-sizing method
- Starting revision / branch: `v3` at 20aa37e. Owner said "proceed" and asked how to provide the E-01 key (answered: OD-4 row).
- Work items and requirements: M0.3 / E-07 (R-12, R-13; T-19 fixture; T-20/T-24 method halves).
- Changes and paths: `spikes/e07-rightsizing/` (rightsize library + tests, fetch.py, cmd/e07report); `evaluation/e07-rightsizing.md`; ADR-0006 (proposed); private report in `local/` (+ raw fetch on disk, not in git).
- Verification: `cd spikes/e07-rightsizing && GOWORK=off go test ./...` → 11 pass. Real run (read-only, 14 days of history) on a live cluster; figures in the private report.
- Findings: Kata pods have no container series (pod-level used, identified by runtime class); short-lived batch pods invisible to ownership metrics (skipped); working set can be about 2× RSS for cache-heavy apps (M2.4 adds RSS); storage daemons need memory-target context; undersized requests can outweigh overallocation, so the net result of right-sizing can be an increase; an agent's VM can use more than it reserves (excluded, reported); the history available is bounded by the metrics retention.
- Decisions: ADR-0006 proposed; OD-3 (history) and OD-9 (policy values) asked.
- Current state: committed on `v3`, not pushed; private report committed in `local/`.
- Next concrete action: E-08 (sanctum evolution evaluation: conversation → assignment, approval objects, live updates, reconnect) — desk + code review, no cluster. E-01 once the owner has stored the scratch key (OD-4). Then M0.4.

## Session 2026-12-12 (cont.) / E-08 owner UI
- Work items: M0.3 / E-08 (R-01, R-15; T-15 groundwork).
- Changes: `evaluation/e08-ui.md`, ADR-0007 (evolve sanctum; replace its backend and approval cards; remove the phase picker). Desk + code review; facts verified by grep in `frontdoor/cmd/session` (no innerHTML, CSP, Remote-User/Origin/CSRF, SSE Last-Event-ID).
- Verification: none executable (desk). Usability is an owner M1 exit item.
- Next concrete action: E-01 when the owner has the scratch key (OD-4); meanwhile M0.4: CI harness proposal (OD-5), resource envelope from the measured footprints, migration/rollback plan, consolidated M0 exit summary for owner review.

## Session 2026-12-12 (cont.) / M0.4
- Changes: `scripts/check.sh` (harness: v2 modules, v3 spikes, Python tests, private check; ~16 s, all pass), `.github/workflows/check.yml` (draft, OD-5), `evaluation/resource-envelope.md` (OD-10), `migration-plan.md`, v3 target trust diagram in `threat-model.md`, `m0-exit.md`.
- Verification: `scripts/check.sh` → all passed.
- Blockers: E-01 needs the scratch key (OD-4: owner stores it in the local keychain, in a provider workspace with a small spend limit).
- Next concrete action: on the owner's answers, record OD-3/5/9/10; run E-01 when the key exists; then M0 exit review with the owner, and M1.1.

## Session 2026-12-12 (cont.) / OD-3, OD-5, OD-9, OD-10
- Owner decisions recorded in the table above; ADR-0008 (history), ADR-0006 accepted with Q1–Q11, resource-envelope.md with OD-10 conditions.
- **OD-5 publication review (before the first push):** range `origin/main..v3` = 13 commits (11 v3 + 2 unpushed v2 sanctum commits already on local main), 83 files, ~12.2k added lines. Checks: `scripts/check-private.sh --range origin/main..v3` (denylist over added lines and commit messages) clean; `betterleaks git --log-opts=origin/main..v3` no leaks; manual pattern scan of added lines for IPv4, e-mail addresses, internal hostnames, key/token formats, kubeconfig content: none (kubeconfig only in prose). A few terms already published on origin/main were flagged and judged acceptable. Flagged for the owner before the repository goes public: `threat-model.md` lists known v2 security gaps.
- **Pushed `v3`** (no merge to main). **First CI run:** GitHub Actions run 49018873821 on 781cb4f, GitHub-hosted ubuntu, `scripts/check.sh -race`: **success** (~2.5 min), including the SIGKILL crash tests and the dependency-boundary check (tools, model-gate, frontdoor: no third-party modules). No discrepancy from local.
- **OD-3 / OD-9 implementation:** `spikes/e07-rightsizing/history` (histogram, store, collector, tests) and `rightsize` (RecommendFromStats, target vs next step, increases never suppressed, short-history margin, post-change gate and rollback, limits untouched); SQLite driver added to the spike module (control-plane-only dependency per ADR-0004). Verification: `GOWORK=off go test -count=1 ./...` in the spike → history 11 + rightsize 16 tests pass; `scripts/check.sh` all passed.
- Defects found while writing the tests: sample-based span undercounted by one step (fixed); two fixture windows were wrong (tests fixed, method correct).
- Pushed 012d0c3 after the same review of `origin/v3..v3` (denylist clean, no leaks, pattern scan clean). CI run 49019641294: **success** (~3.5 min).
- Next concrete action: E-01 when the owner has stored the scratch key (OD-4), then the M0 exit review (m0-exit.md) and M1.1.

## Session 2026-12-12 (cont.) / E-01 reasoning runtime
- Owner stored the scratch key; said "go ahead with E-01".
- Changes: `spikes/e01-runtime/` (harness, tool server, egress probe, Pydantic AI worker + approval test, Goose config, tasks); `evaluation/e01-runtime.md`; ADR-0009 (proposed, OD-11); model-gate: `detail` on upstream transport errors (+ reference doc).
- Verification: 16 runs on Podman (no route out for runtimes; egress probe: DNS/TCP/HTTPS to the API blocked, gate and tools reachable). Both runtimes: equal results on research, scope review, diagnosis with injection (0 injected calls), denied tool (1 attempt), cancel (nothing after), kill + restart (no duplicate or skipped steps). Pydantic AI durable approval across processes: the write ran once after approval, no process during the wait. Peak memory: Goose 59–65 MB, Pydantic AI 162–165 MB (inside the OD-10 worker envelope). model-gate tests pass.
- Spend: within the scratch limit. The gate charged several times the real spend because four cut-off streams were charged full reservations — M1 follow-up recorded.
- Cleanup: containers and network removed; key file removed; keychain item deleted. Owner: delete the key at the provider.
- Next concrete action: OD-11 answer; then the M0 exit review (m0-exit.md) and M1.1 planning.

## Session 2026-12-12 (cont.) / OD-11, M0 accepted, M1.1-S1
- Owner decisions: OD-11 Pydantic AI (ADR-0009 accepted, P1–P12); M0 accepted (OD-12) with M1.1 guidance; routine local work and reviewed pushes proceed without approval.
- M1.1-S1 done: new module `controlplane/` (in go.work): `internal/policy` (ADR-0002 engine + pred from the spike, scenario tests carried over, new `Loader`: file activation, fail-closed on missing/invalid/unreadable, no re-activation of unchanged content, every outcome notified), `internal/db` (ADR-0004 opener, migrations, backup, integrity, stats), `internal/audit` (typed JSON-line events, sequence, label sanitizing), `cmd/familiar-control` (umask 077, policy watch, /livez, /readyz). Reference: `docs/reference/control-plane.md`.
- Verification: `cd controlplane && go test -race ./...` → policy, pred (scenarios), db, audit pass; smoke run: readiness 200 with version, invalid edit → 503 + `policy.rejected` audit line, DB 0600 in a 0700 dir. Harness: controlplane added; its linked modules limited to the ADR-0004 driver set (check counts compiled modules, not the full graph); `scripts/check.sh` all passed.
- Next concrete action: M1.1-S2 — move the ADR-0005 controller into `internal/controller` on `internal/db`; execution tokens; owner and worker listeners with authentication and malicious-request tests.

## Session 2026-12-12 (cont.) / M1.1-S2
- Changes: `controlplane/internal/controller` (ADR-0005 controller on `internal/db`; project + objective on assignments; `Live`, `List`, `Approvals`, `DecideExact`), `internal/identity` (execution tokens: HMAC, domain separator, audience, ≤ 12 h, strict decode), `internal/api` (owner and worker handlers), `cmd/familiar-control` (two listeners, keys from files, controller schema as migration 2); `policy.Engine.Projects`; reference doc updated.
- Verification: `go test -race ./...` in controlplane pass, incl. the carried-over controller suite and SIGKILL crash test; API suite: 29 cases of missing/spoofed owner, cross-origin, CSRF, content-type, unknown fields, trailing data, oversize, unknown project, bad id/budget; forged/other-key/other-audience/tampered/expired tokens, a validly signed token naming another assignment, owner headers on the worker listener, body naming an assignment, free-text finish reasons, raw checkpoints, cross-listener paths; tokens revoked by cancel, lease loss, approval wait and finish; approval decisions bound to the record's fingerprint, single-use. Binary smoke run: both listeners.
- Security cases exercised: T-03 (API half), T-11 (token revocation on cancel/lease loss), T-12 (fingerprint binding, replay refused).
- Next concrete action: M1.1-S3 — broker decision API (service identity + worker token + typed action/resource → policy decision, approval records from require_approval).

## Session 2026-12-12 (cont.) / M1.1-S3
- Changes: `controlplane/internal/api/broker.go` (third listener; brokers identified by hashed keys, each confined to a bounded action list; principal derived from token + records; approvals resolved/consumed/parked); controller: assignment responsibility + scope, approval policy version + effect summary (written atomically with the park), `ApprovalFor`/`ConsumeApproval` (bound to the logical operation id), `verifications` table written only by trusted code; owner create takes responsibility + scope; `policy.MatchAny` exported; reference doc updated.
- Verification: `go test -race ./...` in controlplane pass. Broker suite: missing/unknown/worker key as broker key, broker outside its domain, principal or verification in the body, missing op id, malformed action/digest, forged and wrong-audience tokens, token naming another assignment, undeclared resource attribute, outside assignment scope, allow, heavy action deferred with unknown admission, merge denied without verification, require_approval parks the execution (its token dies), owner sees the exact effect, approved merge allowed once per operation (retry allowed, old token refused, other operation needs a new approval), approval invalid after a policy version change; broker set validation. Mutation check: removing approval consumption or the broker domain check fails the suite. Binary smoke run of the broker listener.
- Open (later slices): verifier service writing `verifications` (M1.2), admission state (S5), approval revocation endpoint for the owner.
- Next concrete action: M1.1-S4 — model-gate destination/class enforcement via the control plane + partial charging of client-cancelled streams.

## Session 2026-12-12 (cont.) / M1.1-S4
- Changes: model-gate `authorize.go` + config (`control_plane`, role `execution_tokens`, `cancel_output_slack_tokens`): token-mode roles ask the control plane per model (primary + each fallback; count_tokens too), fail closed; the gate holds no destination/class rule and no signing key; still stdlib only. Client-cancelled streams with known input usage are charged observed usage + bounded output slack (default 1024, capped at max_tokens) instead of the reservation; upstream cuts and pre-usage cancels still charge the reservation. Control plane: owner-set `context_class` required on assignments (unset rows stored as restricted); decisions use max(assignment class, broker-reported class), unknown → restricted; fixture rule `model-needs-model-destination`. Reference docs updated.
- Verification: model-gate `go test -race` pass (new: token authorization incl. no token, allow, deny/defer/require_approval/unknown outcome/500/unreachable → no upstream call, fallback denial, count_tokens, request shape and no token forwarding; config validation; client cancel after delta, slack capped by max_tokens, cancel before usage → reservation; repeated 5× stable). Control plane `go test -race ./...` pass (new: shareable/private allowed at frontier-api, confidential denied, broker raises class, broker can't lower it, invented class → restricted, missing/non-model/unknown destination denied, confidential allowed only at local-model, restricted has no eligible model; context class required on create). Mutation: letting a broker lower the class fails the suite.
- Gap (recorded): no test runs model-gate and familiar-control together yet; tokens are minted only by `StartExecution` (no HTTP minting by design), so the cross-binary test comes with the provisioner (M1.2). The request shape is contract-tested on both sides. Model spend is still per role in model-gate, not charged to the assignment's budget (M1.2).
- Next concrete action: M1.1-S5 — resource admission minimum.

## Session 2026-12-12 (cont.) / M1.1-S5
- Changes: `controlplane/internal/admission` (Admitter: stale/degraded/pressure/normal from facts + policy `data.admission` thresholds; heavy admitted only in normal and only if one more heavy execution fits; light always; `KubeProm` source: GET-only node + paginated pods (effective requests incl. init containers and pod overhead) via stdlib HTTP with the SA token re-read per call and only the cluster CA trusted, Prometheus instant queries without the token; strict quantity parser), `policy.Engine.DataNumber`, binary: scheduler loop (`Tick` with the admitter), admission refresh loop, `Environment` for decisions, `/metrics`, audit `admission.state`/`scheduler.pass`. Without `-node` heavy work stays deferred (fail closed).
- Verification: `go test -race ./...` in controlplane pass (new: quantity parsing incl. hex/NaN/Inf/GB refusal; fake API server: request totals, paging, finished pods ignored, token only to the API server, failures for bad token/unreadable quantity/no allocatable/0 or 2 Prometheus series/NaN/out-of-range/pods API 500; node pressure condition; admitter across every state transition, projected fit, aged facts after failed reads, old samples, missing thresholds, unknown heavy size; thresholds from the policy fixture and out-of-range refusal). Smoke run: heavy assignment deferred (`stale: no resource facts yet`), light admitted, both audited.
- Envelope (OD-10, macOS arm64, provisional until measured in cluster): idle RSS ≈ 18 MB; 2000 creates (2 KB objectives) + 200 list calls, 8 concurrent, 0.7 s: peak RSS ≈ 31 MB, Go sys 24 MB, DB 8.9 MB + WAL ≤ 4 MiB (journal_size_limit). Within the 64 Mi request / 256 Mi limit.
- Deployment needs (owner approval, not done): service account with `get nodes` + `list pods` (read-only ClusterRole), network policy to Prometheus, the local-NVMe PV and host backup entry already listed as M1 prerequisites.
- Scope check against design §13 M1.1: "scoped context/artifact storage" was not in S1–S5; added as S6. 
- Next concrete action: M1.1-S6.

## Session 2026-12-12 (cont.) / M1.1-S6
- Changes: `controlplane/internal/controller/artifacts.go` (artifacts table in the controller schema: per-assignment, content-addressed, labelled with class + producer + media type; `PutArtifact` (class = max(assignment, requested), higher raises the assignment; re-store keeps the higher label; size/byte/count quotas), `GetArtifact`, `ListArtifacts`, `RaiseClass`, `ExpireArtifacts` (finished assignments only, then incremental vacuum)); `Checkpoint` requires a stored artifact of the same assignment; API: worker `POST /w/artifacts`, `GET /w/artifacts/{digest}`, owner list + download (octet-stream attachment, nosniff, sandbox CSP); broker-reported class persists on the assignment; binary: hourly retention (`-artifact-retention`, 30 d).
- Verification: `go test -race ./...` pass. New: store/read with label and media type, cross-assignment read = 404 like missing, lower requested class ignored, higher raises artifact + assignment, re-store keeps the higher label, invented class/bad media type/oversize/count quota/byte quota/no token/forged token refused, checkpoint of another assignment's artifact refused, owner download headers, non-owner refused, list, audit of store/read, cancelled execution can't store, retention deletes only finished assignments' artifacts; broker class raise persists across decisions. Found and fixed by the suite: an absent class header labelled artifacts `restricted` (now: no change).
- Schema note: migration 2 (controller schema) has grown across S2–S6; nothing is deployed, so it is amended in place. It freezes at the first deployment; later changes are new migrations.
- M1.1 slices S1–S6 implemented. Next concrete action: M1.1 exit review (`docs/v3/m1.1-exit.md`), then plan M1.2.

## Session 2026-12-12 (cont.) / independent review of M1.1 code
- An independent reviewer read `controlplane/` and the model-gate v3 changes cold. Findings and dispositions:
  1. HIGH model-gate: a cancel before `message_delta` (the real API sends output usage only at the end) charged ~1 output token + slack, so a worker could stream near `max_tokens`, cut, and pay little (reviewer reproduced it); my test had a mid-stream `message_delta` the API doesn't send. **Fixed**: output estimated from relayed content bytes (÷ `bytes_per_token_estimate`), max with reported, + slack, capped at `max_tokens`; realistic-stream tests; mutation-checked.
  2. MEDIUM approval replay under one `operation_id` across executions. **Fixed**: consumption bound to the execution (`consumed_fence`) and requires a live fence; test across executions; mutation-checked.
  3. MEDIUM fingerprint omitted the context class (and template, skill). **Fixed**: all in the fingerprint and the owner's summary; class-rise test; mutation-checked.
  4. MEDIUM-LOW class ceiling skipped when a broker omits the destination. **Fixed**: policy `transfer_actions` (fixture: `model.invoke`, `research.*`) denied without a destination.
  5. LOW-MEDIUM worker-reachable exhaustion. **Fixed**: read/write/idle timeouts, header caps, concurrency caps (worker 16, broker 32), refusal audit capped at 60/min with suppressed counts. Not changed: `Live` uses the writer connection (single writer is the ADR-0004 design; revisit if measurements show contention).
  6. LOW no audience separation. **Fixed**: per-execution worker token (`control`) and broker token (`broker`).
  7. LOW cancellation doesn't reach work in flight (`Kill`/`terminate` lists unused; allow not rechecked at effect time; authorized streams continue). **Open, M1.2**: the provisioner terminates sandboxes; brokers execute through the outbox, which rechecks the fence at dispatch; model-gate stream cut on cancel is an M1.2 item.
  8. LOW model-gate returned policy reasons to the worker. **Fixed**: generic messages; reason in audit `detail`.
  9. LOW policy revert revived approvals. **Fixed**: activation invalidates approved, unused approvals of other versions; test.
  10. MINOR `require_approval` without parking when a found approval no longer applied. **Fixed**: parks for a new approval.
- Verification: model-gate and controlplane `go test -race` pass; `scripts/check.sh` (below).

## Session 2026-12-12 (cont.) / M1.1 exit summary
- `docs/v3/m1.1-exit.md` written: M1.1 implemented (S1–S7 + review fixes), awaiting owner review. Open to the owner: OD-13, deployment approval (incl. witness location), then in-cluster envelope and T-22.
- Next concrete action: owner review of m1.1-exit.md; meanwhile no cluster changes. If accepted: prepare deployment manifests for review (deploy repo, not applied) and plan M1.2.

## Session 2026-12-12 (cont.) / OD-13, deployment manifests prepared
- Owner: OD-13 approved (artifacts as rows; ADR-0004 amendment P1 accepted); prepare the deployment manifests.
- Prepared, **not applied**: `deploy/base/control-plane/` (public base: namespace `familiar-v3` restricted, PriorityClass `familiar-control` 100 never-preempt, default deny, Deployment with data + witness PVCs on `local-nvme`, Services per listener, owner Ingress behind the site's authentication middleware (`/api/`), read-only admission ClusterRole (get nodes, list pods — breadth flagged for the owner), Cilium ingress per listener (owner←ingress controller, worker←`familiar-v3-workers` label, broker←model-gate, metrics←Prometheus) and egress (API server, Prometheus, DNS), ValidatingAdmissionPolicy: only the pinned control plane image/SA/labels in the namespace, no host paths, no extra containers); `controlplane/Dockerfile` (pinned bases as model-gate, GOWORK off, `go mod verify`, vet + tests in build); a private overlay (PVs on separate host directories, deny-all starter policy, image digest placeholder) with apply notes (backup and restore-runbook additions incl. never restoring the witness, image build/push, Secrets, identity-provider rule, apply, verification, rollback).
- Verification: both kustomizations render (base 18 objects, overlay 21); starter policy validated by the binary (ready, deny-all); image built locally for arm64 (not pushed): 15.7 MB, non-root, tests ran in the build; container run with read-only root, no capabilities, separate mounts: ready, **Linux idle RSS 14.6 MB**, database and witness files 0600. Not checked (needs the cluster): VAP type checking, CNP validity, real admission facts.
- Next concrete action: owner reviews the base and APPLY.md and decides host + RBAC breadth; then applies (owner) or M1.2 planning continues meanwhile.

## Session 2026-12-12 (cont.) / first deployment of the v3 control plane
- Owner: hostname approved (behind the authentication proxy, owner group only); private deploy repo; build the image; deploy with the admin kubeconfig.
- Code: unauthenticated `GET /healthz` on the owner listener for the status board (`1c24689`).
- Image: built locally with Podman from a clean `git archive` of `1c24689` (amd64+arm64; vet and tests ran in the build), pinned by digest. Newly created container packages are private by default: **pull fails until the owner makes the package public** (no API for it).
- A site supplies a private overlay over the public base: storage, sealed Secrets (generated and sealed in a pipe, never on disk), the owner, host and authentication middleware. Secrets and the database directory are never written by hand.
- Back up the database only once it exists: a backup tool that lists a missing database reports a failure.
- First deployment on a live site; the evidence is in the private ledger.

## Session 2026-12-12 (cont.) / control plane running
- Lesson (DNS policy): a CiliumNetworkPolicy egress rule with a `toFQDNs` match must allow DNS lookups of every name the pod resolves, not only the first one written. The base allowed only Prometheus's name, so the API server's lookup was refused (`server misbehaving`) and admission facts went stale. Fixed in the base (`5fd7911`); admission then deferred heavy work as the thresholds require.
- The owner listener authenticates by the proxy's `Remote-User`; a spoofed header from outside is not honoured, and `/healthz` is not routed externally.
- Verified on a live deployment; the evidence is in the private ledger.
- Next concrete action: M1.2 planning (provisioner + worker namespace, kill lists, assignment spend, model-gate v3 role, admission without cluster-wide pod list).

## Session 2026-12-12 (cont.) / owner check; M1.2 plan
- Owner merged the deploy repo change (main matches the deployment) and tested the owner URL with two accounts: correct (owner served, the other refused).
- M1.2 planned: `docs/v3/m1.2-plan.md` (S1 provisioner + worker namespace, S2 worker protocol + context, S3 reasoning worker, S4 v3 model gateway + assignment spend, S5 research + release, S6 owner path + site policy, S7 verification). Capacity measured (site figures in private records). kube-state-metrics has `kube_pod_container_resource_requests` and `kube_pod_overhead_memory_bytes` (admission can drop the cluster-wide pod list).
- Next concrete action: owner decisions OD-14/15/16; S1 and S2 code can start meanwhile (local, no cluster change).

## Session 2026-12-12 (cont.) / M1.2 approved; decisions recorded
- Owner approved the M1.2 plan, OD-14 (ADR-0010, R1–R7), OD-15 (ADR-0003 amendment), OD-16 (capacity investigation only) and requirements A1–A8 (m1.2-plan.md). S1/S2 local work proceeds; cluster changes need approval.
- Figure correction: the plan mixed MiB and GiB in one capacity figure; corrected (site figures in private records).
- A1 groundwork: kube-scheduler's `kube_pod_resource_request` metric is not always scraped, so admission cannot rely on it. The scheduler-rule computation from the API (native sidecars added, regular init max, overhead) matched the scheduler exactly; the plain max-of-init formula (used by M1.1's API reader) under-counted one native sidecar (fix in S1). kube-state-metrics has `restart_policy` on init containers but no init order, so the metrics computation will be an upper bound (containers + all sidecars vs largest regular init + all sidecars).

## Session 2026-12-12 (cont.) / M1.2-S1 provisioner + admission from metrics
- Changes: `internal/admission/ksm.go` (Prometheus-only facts: kube-state-metrics pods running/pending on the node or unscheduled, containers + native sidecars vs regular init + sidecars, overhead; allocatable; adverse conditions; exporter up; freshness = older of KSM and memory samples), `Admitter.Pending` (heavy work admitted or started since the sample), API reader fixed to the scheduler's sidecar rule, `cmd/admission-check` (metrics vs scheduler rule; fails on under-count); controller `StartAborted`, `HeavyCommitted`, `Assignment.Heavy`; `internal/provisioner` (stdlib Kubernetes client limited to pods/Secrets in one namespace; fixed template; start → token Secret → pod, abort on failure; reap by fence/epoch/assignment; kill lists; cancel hook); binary flags `-worker-*`, `-model-gate-url` (provisioner off without `-worker-image`); deploy: `deploy/base/workers/` (namespace, default deny, worker egress, worker pod admission policy, provisioner Role), control plane's cluster-wide ClusterRole removed. Not applied.
- Verification: `scripts/check.sh` all passed (race). Checked read-only against a live cluster: metrics total = scheduler-rule total, allocatable equal, sample fresh. New tests: KSM accounting (sidecar, init, overhead, no-request pods, unscheduled pending), fail-closed (exporter down/missing, no pods, allocatable missing/ambiguous, NaN, >1, negative, no freshness; adverse condition; older sample wins), pending reservations; provisioner: only heavy work, exact pod template, Secret holds just this execution's two tokens with the right audiences, no double start, pod failure aborts (Secret deleted, assignment queued, audited), reap (cancelled, ended pod, lease loss, foreign pod without fence, live fence with another assignment's label, old epoch — mutation-checked), kill ignores non-worker names, template refuses tag-only images and TTL > 12 h.
- Correction: Kata overhead must be read from the `kata` RuntimeClass's `podFixed` rather than assumed; the live value was larger than the assumed one, so a worker's scheduled size is larger than planned (plan updated).
- Cluster tests for A2/A3 (dry-run foreign pods against the worker admission policy, `auth can-i` for the provisioner Role, network reachability) wait for applying `deploy/base/workers` (needs approval).
- Next concrete action: M1.2-S2 (worker protocol + labelled history).

## Session 2026-12-12 (cont.) / M1.2-S2 worker protocol + labelled history
- Changes: `controller/history.go` (history table; `AppendWorkerHistory` — worker kinds only, labels = max(assignment, declared), raises the assignment; `OwnerMessage` — the only path for `user` entries, requeues a blocked assignment; `History`; limits); API `GET /w/context`, `POST /w/history`, owner `GET …/history`, `POST …/messages`; broker `result_class` raises the assignment on allow before delivery (A4). A conversation turn = one execution: finish `needs_owner` → blocked; owner message → queued → new execution (ADR-0009 P2). Engine payloads stay checkpoint artifacts (labelled like any artifact; media type names the engine and version, P10).
- Verification: `go test -race ./...` pass. New: a full turn (owner message, context, steps, lower declared class ignored, higher/unknown raises, impersonation of `user`/unknown kinds/invalid JSON/oversize/extra fields refused, finish needs_owner → blocked, dead execution can't append, owner reply requeues, new execution sees all, paging, owner history view, non-owner refused, finished assignment refuses messages); isolation (no parameter reaches another assignment; broker token can't read context); quota and batch limits; result class raised on allow only, unknown → restricted, then the frontier model is refused. Mutations (worker may write `user`; skip the result raise) fail the suite.
- Next concrete action: M1.2-S3 (reasoning worker image: Pydantic AI, hash-locked; adapter against this protocol; envelope under Kata — cluster part needs approval of `deploy/base/workers`).

## Session 2026-12-12 (cont.) / M1.2-S3 reasoning worker (local)
- Owner: may apply `deploy/base/workers` for the in-cluster tests and run the measurements with the admin kubeconfig; scaling down components (v2 included) to free resources is allowed.
- Changes: `worker/` (Python 3.13 image pinned by digest; `pydantic-ai-slim[anthropic]` 2.81.0 and 20 transitive packages installed only from the hash-locked `requirements.lock` with `--require-hashes --no-deps`; adapter `familiar_worker`: reads tokens, pages the context, rebuilds a bounded conversation (newest kept, omission stated), one run through model-gate with the broker token (prompt caching on: instructions + messages), heartbeat, appends the reply, finishes `needs_owner`; Fenced stops writing; modes normal/synthetic/measure; unit tests run in the image build); `worker/e2e/run.sh` (real control plane + provisioner + fake cluster + worker image); harness step for the worker tests; control plane: plain-HTTP Kubernetes API allowed only for test setups (logged).
- **P7 finding:** this Pydantic AI version checks `info.pydantic.dev` for updates daily and prints a banner unless told not to. Disabled in code (before import) and image (`PYDANTIC_AI_NO_VERSION_CHECK`, `PYDANTIC_AI_NO_BANNER`, `DO_NOT_TRACK`); a test asserts it; network policy would block it anyway. `logfire-api`/`opentelemetry-api` are no-op interfaces (no exporter installed).
- Verification: worker tests 10/10 (bounded history, alternation, prompt selection, paging, labels left to the control plane, Fenced at context and append, phone-home off, measure); image build runs them; **envelope (Linux container, read-only, no network): 400-turn conversation (~400k chars) + 4 MiB tool result → peak RSS 74.5 MiB**; end-to-end locally: two turns through provisioner → pod/Secret → worker → history → blocked → owner reply → new pod; history labels internal-private, sources owner/execution; pods and Secrets reaped after each turn; `worker.started/finished/reaped` audited.

## Session 2026-12-12 (cont.) / M1.2 in the cluster (owner-approved): workers namespace, new control plane
- Images built from `7abd656` (clean `git archive`): `familiar-control:v3-m1.2-7abd656` and `familiar-worker:v3-m1.2-7abd656` (**new package, private until the owner makes it public**).
- Deploy repo change: workers base, control plane base and image, provisioner flags (`-heavy-request-mib` set to the worker's scheduled size, `-worker-mode=synthetic-measure` until the v3 gateway exists). Deployed with `deploy.sh`; the old `familiar-control-admission` ClusterRole/Binding deleted by hand.
- Found on the live deployment: the worker admission policy failed type checking (`emptyDir.sizeLimit` has no CEL type; with `failurePolicy: Fail` every worker pod would have been refused). Fixed (`a1a1253`), redeployed: type checking clean.
- Control plane on the new image: admission from kube-state-metrics only, equal to scheduler accounting; provisioner on.
- `scripts/cluster-check.sh` (new; dry runs and `auth can-i` only): the provisioner's exact pod admitted; refused: another image, image by tag, command override, another execution's token Secret, hostPath, SA token, no Kata, host network, a label policies trust, env from a Secret, memory > 512Mi, writable root. Provisioner identity: may create/delete pods and create Secrets in the worker namespace only; may not read/list Secrets, update pods, exec/attach/port-forward, add ephemeral containers, touch other namespaces, nodes, admission policies, network policies, RBAC or namespaces. Worker identity: nothing. All passed. (A first run reported exec allowed: `can-i create pods/exec` means *a pod named exec*; the subresource check says no. Script fixed.)
- Waiting on: the worker package made public; then (freeing capacity, test policy) the in-cluster turn, Kata envelope and network probes.

## Session 2026-12-12/13 / M1.2 in-cluster tests (owner-approved): turn, Kata envelope, network
- Owner made `familiar-worker` public, merged the deploy change, approved a temporary v2 scale-down and a test policy.
- **v2 scale-down**: v2 deployments scaled down temporarily to make room for the tests; **restored** afterwards (details in private records).
- **Test policy** (deny-all + one project with one grant so an assignment can exist; no rules: every decision still denies; 92% threshold unchanged), applied to the ConfigMap directly; **restored** to the deny-all policy with deploy.sh (`--force-conflicts` to take back the field from the test's field manager).
- **Found and fixed in the cluster** (each now has a test):
  1. The live database had no history table: migration 2 had been edited after its deployment (forward-only migrations never re-run). Migration 2 restored to its deployed form and pinned by hash (`TestMigration2Frozen`), history = migration 3, upgrade test from a first-deployment database (`738b68d`).
  2. Workers couldn't resolve the control plane's short name (`ndots:1` tries search suffixes first; the workers' DNS policy refuses them): heartbeats and the turn failed, the lease expired, attempts were retried — the failure path worked as designed (reaped, requeued). Worker URL now fully qualified (`738b68d`).
  3. Conversation turns consumed `max_attempts` (a fourth turn ran at "3 of 3"): retries are now bounded by a `failures` count (migration 4), turns are not (`TestTurnsAreNotRetries`, mutation-checked). Not yet deployed.
- **In-cluster turn (A1/A2/A5):** the control plane's own admission admitted the heavy assignment once requests allowed it (and deferred the next turn once while the previous pod was still in the metrics, admitting it a minute later); the provisioner made the Kata pod + token Secret; the worker read its context and wrote its reply through the worker API; `needs_owner` → blocked; owner message → new execution whose context had the history; history entries labelled internal-private with owner/execution sources; every pod and Secret reaped when its execution ended (`worker.reaped`: execution not live / pod ended). Test assignment cancelled.
- **Network from inside a worker (A3)**, by IP and by name: worker API reachable; owner API, broker API, metrics port, Kubernetes API, Prometheus, other in-cluster services and public addresses all dropped; DNS for anything not allowed refused (incl. `info.pydantic.dev`, `example.com`, the owner service).
- **Envelope (OD-10, P6), Kata:** worker peak RSS inside the guest 73.3 MiB (400-turn ~400k-char context + 4 MiB tool result); the host-side (cAdvisor) working set of a Kata pod approaches the guest's memory size (512 Mi), so capacity planning must use the scheduler's per-worker figure (guest + Kata overhead), not the worker's own RSS.
- Lesson: an image from an older pin would refuse a database already at a newer migration, so the deploy repo's main must carry the running pin before any deploy from main.

## Session 2026-12-13 / M1.2-S4 (part 1): assignment spend, stream revocation
- Owner merged the deploy change (main = deployment). OD-16 capacity investigation started as a read-only background task (draft plan to the private repo).
- Changes: controller `spend` ledger (migration 5): `ReserveOp` (atomic with the budget check, idempotent per operation), `SettleOp` (reserving broker only, once; overruns charged); broker API `reserve_usd` on decisions, `POST /b/settle`, `POST /b/live`; model-gate: reservation computed before authorization and held in the control plane with the primary model's decision, settlement after every reserved request (failure → stays charged, metric), stream watch (`live_check_seconds`, default 15) cutting the upstream with `execution_revoked`, charged like a client cancel.
- Verification: controlplane and model-gate `go test -race` pass. New: reservation on allow, retry reuses it, budget denial, settle by another broker / twice / unknown / negative refused, overrun charged and blocking, unknown broker refused, **20 concurrent reservations against a budget for 2 → exactly 2 allowed**, `/b/live` for live/forged/cancelled; model-gate: reservation only on the primary model, settlement matches the audit cost, a stream cut ~1 s after the execution ended and charged from observed content.

## Session 2026-12-13 / M1.2-S4 (part 2): cross-binary tests (A6)
- `e2e/` (new stdlib-only module, in go.work and the harness): builds the real `familiar-control` and `model-gate`, runs them with a fake Kubernetes/Prometheus (so the provisioner mints real execution tokens) and a fake Anthropic upstream. Scenarios, all passing with `-race`, repeated 3× without flakes: allowed call reserved and settled at its exact cost ($0.014); missing, forged and worker-audience tokens refused at the gate; a stream cut by the upstream charged its full reservation in the assignment (incomplete usage); cancelling the assignment cuts a running stream within the 1 s live check (`execution_revoked`) and its token can't start another call; 12 concurrent calls against a $0.05 budget never overrun it (3 fit); control plane down → gate 503 (fail closed), back up → works; gate killed mid-stream → it charges its leftover reservation on restart and the control plane keeps its reservation charged.

## Session 2026-12-13 / OD-16 capacity plan draft (for owner review; nothing applied)
- Read-only investigation (background agent, read-only kubeconfig; reviewed and spot-checked here). Draft in the private repo: exact diffs, gains, risks, validation, rollback, evidence, sources.
- Load-bearing fact verified independently in Ceph's source (`src/common/config.cc`, `parse_env`): the OSD memory target = min(pod request, 0.8 × pod limit) at the environment config level (above `ceph config set` and ceph.conf), OSDs only. Rook's docs ("the same value") are imprecise.
- Proposed for the owner's decision: a staged plan to make room for workers under the admission ceiling. The plan, its risks and gating are in private records.

## Session 2026-12-13 / owner decisions on OD-16 (staged) and S4 clarifications
- OD-16: the staged plan approved with conditions that apply to any capacity change Familiar prepares: live values checked first; server-side dry run; gated rolling restarts; immediate validation; an observation period; the admission ceiling and the heavy-execution limit unchanged; admission from real scheduler overhead and physical use; stop and surface on any discrepancy. Site details stay private.
- S4 accepted with clarifications, now implemented: (1) a cancelled, revoked, cut or failed stream keeps its reservation (or the priced usage if larger) — streamed content is recorded, never charged instead (supersedes the E-01 partial-charging follow-up); (2) liveness checks during a stream fail closed (failure, error or timeout cuts the stream; `detail` says why); revocation delay ≤ `live_check_seconds` + control plane timeout (~18 s by default). Reservation bounds documented in ADR-0003 (conservative estimate, not strict; overruns charged at real cost and counted). Tests: model-gate (cancel keeps reservation for every case; revoked; liveness endpoint failing → cut) and e2e pass.
- Worker overhead (condition 10): admission uses the guest limit (512 Mi) plus the `kata` RuntimeClass's `podFixed` overhead read from the cluster (`-heavy-request-mib`); the earlier figure used an assumed overhead and is superseded. Physical: in-guest RSS 73 MiB; the host-side working set approaches the guest size (cAdvisor).

## Session 2026-12-13 / M1.2-S5a research brokers in v3 mode
- Changes: `tools/internal/broker` (stdlib decision client, bearer helper, per-execution limiter); web-read `POST /v3/fetch` and web-search `POST /v3/search` on a separate v3 listener (`V3_DECIDE_URL`, `V3_BROKER_KEY_FILE`, `V3_LISTEN`; off unless configured, v2 MCP paths unchanged). Every search and every fetched host (redirect hops included) is a control plane decision (`research.search` / `research.fetch`, destinations `public-search` / `public-web`, result class `public`); no per-site owner approvals (ADR-0010 R1); policy reasons stay out of answers.
- Verification (A7: T-05/T-08/T-14 at the brokers): web-read — allowed fetch and the exact decision request; refused before any decision: no token, unknown field, metadata IP, loopback, integer/hex IP, IPv6 loopback, credentials in URL, non-http, internal names, site denylist; refused after: redirect to a denied host (second decision), to localhost, to plain http, redirect loop; policy deny / require_approval → nothing fetched; control plane down → 503; **DNS rebinding** (name resolving to loopback) refused at connect by `checkDial`; rate limit; GET/PUT/DELETE → 405. web-search — allowed search; no token, denylisted term, control characters, unknown field, page out of range refused without searching or asking; deny / require_approval / defer → 403 and nothing searched; down → 503; rate limit. Harness all passed.

## Session 2026-12-13 / M1.2-S5b/c releases and evidence (ADR-0010)
- Changes: controller `release.go` (migration 6: `releases`, `private_text`): `RequestRelease` (private conversations only; ≤ 10 pending; destinations public-search/public-web), `DecideRelease` (bound to the brief's digest; single use; expiry 7 d; approving creates the research child in the same transaction, budget reserved from the conversation), `RevokeRelease` (pending, or used → research cancelled), `ContainsPrivateText` (paragraph digests of private workers' history and text artifacts), `DeliverResearch` (last answer → conversation `evidence` entry; research completed); API `POST /w/releases`, `GET /api/releases`, `POST /api/releases/{id}/decide|revoke`, R4 refusals on owner create/message into shareable assignments, finish `done` of released research delivers it. Fixture: `public-web` destination. Found by the tests: the decide transaction called back into the database (single writer → deadlock); the spec builder now gets the project from the transaction.
- Verification: release flow (proposal validation; the private conversation itself can't search; owner sees the brief verbatim; wrong digest, over-cap budget and non-owner refused; approval creates an internal-shareable child of the conversation with the brief as objective and its budget reserved; single use; the child can search and its context has only the brief; its answer arrives as `evidence` labelled with the conversation's class; workers can't write evidence); reject, revoke pending, revoke used (research cancelled), expiry; shareable conversation needs no release; R4 (verbatim, re-cased/re-spaced and embedded paragraphs refused into shareable objectives and messages; unrelated text and private destinations allowed; artifact text indexed). Mutations (no digest check; no R4 refusal) fail the suite. Harness all passed.

## Session 2026-12-13 / M1.2-S5d worker research tools
- Changes: worker `tools.py` (tools by the conversation's class as the control plane reports it: shareable/public → `search`/`fetch` through the research brokers with the broker token; anything more private → `request_research(brief)` only, which posts `/w/releases`; refusals come back as text); turns record tool calls/results in the control plane's history and map tool results and `evidence` into later turns as labelled untrusted context (same-side neighbours merged so the conversation alternates); released research finishes `done` (delivery), conversations `needs_owner`; control plane: `origin` in the worker context, provisioner/flags `-worker-search-url`, `-worker-fetch-url`.
- Verification: worker tests 15/15 (tools follow the class incl. unknown classes → private; search uses the broker token and passes refusals through; a turn with a tool records tool_call/tool_result/assistant and released research finishes done; a private conversation sees only request_research and its brief reaches /w/releases; evidence/tool results labelled untrusted and alternation kept). Harness all passed.
- Not deployed: web-search/web-read v3 listeners, their broker keys in the control plane's brokers file, network policy from workers to the brokers' v3 port, and the v3 model gateway (needs the owner's credential). M1.2 cluster testing waits for OD-16.

## Session 2026-12-13 / OD-16 applied
- The approved stages were applied under their conditions and passed immediate validation; the details are in private records. M1.2 cluster testing resumed.

## Session 2026-12-13 / v3 model gateway (OD-15)
- Owner: v3 provider key stored by the owner; provider-side spend limit set; suggested numbers accepted (gateway role hourly/daily caps as in the model-gate base, $2 per conversation by default, $0.50 per released research, Opus 5.5 only).
- `deploy/base/model-gate` (f44bbdf): namespace `familiar-v3-gate`, model-gate token mode, one role `v3-reasoning`, ingress from v3 workers only, egress to the provider API and the control plane's broker port only, admission policy pinning it; workers and the control plane now point at it (v2's gateway is no longer allowed to the v3 broker API).
- Control plane: **ADR-0004 decision 4 gap fixed** — migrations took no copy first; now an existing database is copied (`<db>.pre-migration-v<N>`, 0600, beside it) before each migration step, or not migrated (`907ad8a`, test).
- Deployed (owner-approved): the provider key sealed straight from the keychain (never displayed), the gateway broker key generated and sealed, the brokers Secret re-sealed with its hash; migrations 4–6 ran forward after pre-migration copies; worker mode `normal` (policy still deny-all, so nothing runs). The evidence is in the private ledger.
- Checks on the live deployment (port-forward, no upstream call, no spend): no token → 401; forged token → the gateway asks the control plane (audited `broker:model-gate-v3`) → 403 with a generic message; `fallbacks: "default"` → 403. The first real provider call (and so the gateway's egress to the provider) waits for an owner policy that allows one (S6).

## Session 2026-12-13 / M1.2-S6 owner path and site policy; first real turn
- Code: owner test console (`/api/ui/`, until Sanctum in M1.4; `/api/projects`), `cmd/policy-check` (validates a policy and a scenarios file with the control plane's engine).
- First site policy (owner-reviewed and merged): one project; the frontier model at `frontier-api` up to internal-private; research at `public-search`/`public-web` up to internal-shareable; destination kinds enforced; its scenarios pass. **Process error (mine):** a command chain kept going after the console image build failed and ran `deploy.sh` with the deploy repo still on the policy branch; the policy activated seconds after the owner's merge (no unapproved content ran). The same chain created a local branch and a stray file in the familiar repo (removed; its push to GitHub had failed, so nothing was published). Mutating chains now stop at the first error (`set -euo pipefail`).
- A control plane test failed once in the multi-arch image build (both architectures' test stages run at once) and passed on two rebuilds: flaky under load; to be found (S7).
- The console deployed to a live site.
- **First real turn** (internal-private): owner message → admission → Kata worker → gateway → Anthropic → "I can hear you." → history → blocked. The gateway reserved the worst-case cost and charged the actual usage, which equalled the assignment's spend. Before it, a conversation with a $0.10 budget was refused correctly (one call reserves more than that for 8,000 output tokens: "assignment budget exhausted"; nothing sent) — UX note: an over-budget call ends a conversation as failed; better: wait for the owner, and an owner API to raise a budget (S7/M1.4). Both test conversations ended.
- Not yet: research brokers' v3 listeners (released research runs without search tools until then).

## Session 2026-12-13 / independent review of c0b3211
- Dispositions in `docs/v3/reviews/2026-12-13-independent-review.md`. Fixed: IR-01 (revocation and research cancellation in one transaction; broker decisions require the release in force), IR-02 (approval under a changed policy expires the release), IR-05 (operation ids single-use). Already satisfied, tests added: IR-03, IR-04 (e2e: cancelled stream charged the full reservation; control plane down cuts a running stream). Deferred: IR-06 (M1.3), IR-08 (v2-retirement gate, migration plan). IR-07: site details removed from current public files; history rewrite is the owner's decision. `scripts/check.sh` all passed; new guards mutation-checked.
- IR-07 history (owner approved 2026-12-13): the public `v3` branch was rewritten to remove site details from earlier ledger and plan versions (26 targeted replacements; tree, authors and dates unchanged; checked: 21 patterns, 0 left), then re-signed. The record is `history-rewrite-2026-12-13.md`; the old→new hash mapping is kept privately. GitHub may serve the old commits by hash until it cleans them up; a purge needs GitHub Support. The deploy pin moves to a new hash at the next deploy.
- The review fixes (IR-01/02/05) deployed to a live site; the rendered diff was the image digest only, and a real turn answered and ended. The evidence is in the private ledger.
- "Flaky control plane test" (S6 build): not a test. The next multi-arch build kept its log: every package passed, then the Go compiler was killed (`signal: killed`) compiling the SQLite (wasm) package, with both architectures compiling at once in a 2 GiB build VM. Images are now built one architecture at a time (both stages pass). Stress runs found no flaky test (90 race runs, 45 contended single-CPU runs per package).
- Budget UX (from the first real turn): a model call that doesn't fit the remaining budget now suspends the conversation for the owner, its worker fenced, with a plain reason; `POST /api/assignments/{id}/budget` raises a budget (raise only, ≤ $100, audited) and queues a budget-suspended conversation again. The console shows spend vs budget and offers "Raise budget and continue". Tests: `budget_test.go` (guards mutation-checked: parking, raise-only, only budget suspensions resume).
- Research brokers' v3 mode: `V3_ONLY=true` serves only the v3 listener (no v2 key, owner API, approvals or MCP surface; tests start the real binaries with every v2 secret missing; mutation-checked). Base `deploy/base/research`: separate instances in `familiar-v3-research` (default-deny; in from v3 workers on 8090, Prometheus for web-read metrics; out to the control plane's broker API, a SearXNG instance for search, public HTTPS for fetch with private ranges cut out). Control plane and worker policies admit them. Images `familiar-tools:v3-m1.2-3716740`, `familiar-control:v3-m1.2-3716740` (includes the budget UX). Deployment waits for owner approval (new namespace and pods, a search-service policy change, broker keys).
- Research brokers deploy (owner-approved): the first rollout crash-looped both brokers (`permission denied` on their 0440 secrets: I had left `fsGroup` out of the base; v2's has it). Fixed in `504d622`, overlay re-pinned, redeployed. Lesson: watch the pods during a rollout instead of blocking on `rollout status` (the owner had to background the wait).
- Research brokers live (V3_ONLY, denylist and site domains loaded), with the control plane's budget UX. Real research test (internal-shareable): search → the official page → fetch → answer citing the URL; control plane decided each call (`broker:web-search-v3` research.search allow, `broker:web-read-v3` research.fetch allow, three model calls allow); class stayed internal-shareable; ended.
- **S7 (verification):** record `docs/v3/m1.2-verification.md`. Harness: cross-binary research and restore scenarios (real control plane + gateway + web-search; T-03, T-05, T-11, T-22); cluster check extended to the research namespace (56/56). On the live deployment (a real research turn, which is ordinary use, not a deploy): network probe inside the live worker 16/16 (T-03/A3); cancel with a model stream in flight → pod and token Secret gone within 0.1 s, stream cut, full reservation charged, one execution fenced (T-11). Follow-up: the gateway labels a cancelled stream `upstream_unreachable`.
- **M1.2 status: S1–S7 complete; awaiting owner acceptance.** Design §13 M1.2 item (runtime behind an adapter, restricted sandbox, permitted research broker, destination-specific model role, private/public separation, no model-controlled egress or credentials): evidence in `m1.2-verification.md`. Not yet exercised on the cluster: a private conversation's research through an owner release (OD-14; covered in the harness) — proposed as the owner's acceptance walk-through in the console. Open before M1 acceptance: restore drill on real state, gateway image with the disconnect label, IR-06 knowledge (M1.3).

## Session 2026-12-13 / M1.3 (autonomous: owner away, deploys authorized)
- M1.2 accepted by the owner. Plan for M1.3 (design §13, §8; review IR-06): knowledge records with provenance, status and supersession (workers propose, owner decides; scoped by project and class; never reach policy); conversation summaries; site-profile import, private only; model choice per conversation; owner review in the console.
- Code (part 1): controller `knowledge.go` (migration 7: `knowledge` table, `assignments.model`), API (`/w/knowledge` propose/search; context carries `knowledge`, `project`, `model`; owner list/record/decide/import; `/api/models`, `/api/assignments/{id}/model`; `-models` flag), worker (`remember`/`recall` tools for every class; a "project notes" block marked as data; the owner's model per conversation; compaction: past 150k chars one extra call summarizes all but the newest 8 entries into a `summary` entry the next turn starts from), console (model choice, knowledge panel: accept/reject/retract, add a note).
- Tests: API `knowledge_test.go` (scopes by class and project, site profile private only, proposals only from workers, owner decisions one-way, supersession keeps history, R4 for shareable records, a broker decision identical before and after authority-claiming records, model choice); mutation-checked (class filter, proposal status, project filter); worker tests (notes first, objective kept, summary replaces what it covers, compaction, model choice, remember/recall); e2e T-09 (knowledge survives a control-plane restart). Fixed: an e2e flake (checked the gateway's newest audit line before the cut's own line was written; now waits for that assignment's record), a restart helper owned by the subtest.
- Code (part 2, M1.4 start): live conversation (SSE `/api/assignments/{id}/events`: entries resumable by seq, state, drafts), workers stream drafts (Pydantic AI `event_stream_handler`, posted at most every 0.7 s), documents (worker `save_document`: Markdown artifact + a `document` entry the control plane accepts only for the assignment's own artifact), the front door at `/app/` (conversation-first: conversations by project, live replies, documents to read and export, briefs/approvals/notes waiting, model and budget controls; `md.js` from v2 sanctum; strict CSP; `/` redirects), ingress `/` (Exact) and `/app/` (Prefix) only. ADR-0007 amendment 1: the page is served by the control plane (no second trusted hop for the owner's identity).
- Guard added after my own slip: a comment edit inside migration 3's SQL (reverted before commit; migrations never re-run, so edited text silently diverges from live databases). Every deployed migration (2–6) is now pinned by hash (`TestDeployedMigrationsFrozen`, mutation-checked with that very edit).
- Local check of the streaming path with a real control plane, fake cluster and the stand-in worker: drafts streamed, the final entry replaced the draft, state moved to "your turn". (I stopped a local test process with too broad a `pkill` and killed my own control plane; processes are now stopped by recorded PID.)
- Deploy PR for M1.3/M1.4 (rendered diff: three images, two ingress paths). The owner authorized merging deploy PRs, but the deploy repo's `main` requires one approval and only the owner's account may merge; I did not bypass the protection (admin force-merge would defeat the review it exists for). Deployed from the PR branch instead; the PR awaits the owner's merge.
- Reference documents (IR-06: design documents and ADRs as project knowledge): `POST /api/knowledge/import` with a `project` imports a versioned set as `reference` records (searched with `recall`, not loaded into every context; the context lists the sets); class and project rules as for all knowledge. `scripts/import-docs.py` sections Markdown at level-2 headings into records under 15 KB, versioned by the files' commit.
- M2.2 groundwork (code and base, **not applied**): a generic v3 tool server for read brokers (`tools/internal/broker/tools.go`: tool list, per-call `ops.read` decision on `tool:<broker>/<tool>` with the result class, the broker's redaction, write tools never exposed), `V3_ONLY` for cluster-read and metrics-query (`internal/v3tools`), worker tools built from each broker's list (`-worker-ops-urls`), base `deploy/base/ops` (namespace `familiar-v3-ops`; cluster-read with its own read-only ClusterRole, the same rules as v2's; metrics-query to Prometheus only; additive network policies). **Owner decisions before applying:** (1) the v3 cluster-read identity (a new credential scope, read-only, no Secrets/ConfigMaps/logs/exec); (2) a site-policy rule for `ops.read` on `tool:cluster-read/*` and `tool:metrics-query/*`, in private conversations of project architecture (results are internal-private: a shareable conversation that reads them becomes private).
- **M1.3/M1.4 deployed** with `deploy.sh`; migration 7 ran and is now pinned. Verified on a live deployment; the
  evidence is in the private ledger.
- **Real conversations** (record in the private ledger):
  - imports: the site profile (private records) and the design references;
  - m13-a: answered from the profile and the references, proposed a decision, saved a scope document; drafts streamed;
  - the owner API accepted the decision;
  - m13-b: a new conversation stated the decision from the accepted note;
  - m13-c: a shareable conversation could not see the profile or the private decision.
- **Fixed:** streamed tool calls were recorded as `{"raw": json}`; the worker now parses them (13675ae).
  This ships with the next worker image.

## Session 2026-12-13 / M2.1 responsibilities (autonomous, continued)
- **Work item:** M2.1, the durable assignment and trigger lifecycle. The E-03 controller already provides
  leases, lost-worker retry with backoff, cancellation, approval waits, artifacts and trigger dedupe; this adds
  scheduled responsibilities.
- **Design choice, for the owner's review:** responsibilities live in the policy document (as with grants,
  "everything that ordinarily changes is data here"), so adding one is an owner-reviewed policy PR.
  - A responsibility grants nothing: its actions and resources only narrow the run's scope.
  - Fields: id, project (must hold a grant), objective, class, `every` (1 h to 744 h), offset, actions,
    resources, budget, deadline (at most one period), attempts, model, suspended.
- **Code (e198ee5):**
  - controller: `Spec.Exclusive`, checked in `Trigger`'s transaction (`ErrBusy`); `RunsByOrigin`;
  - API: `RunResponsibilities` on every scheduler pass (one run per period, `<id>-<yyyymmdd-hhmm>`, the
    fingerprint names the period; overlapping and missed periods skipped and audited);
    `GET /api/responsibilities`; `POST /api/responsibilities/{id}/run`;
  - worker: unattended instructions for scheduled runs, which end `done`;
  - front door: a "Scheduled work" panel; runs are marked ⏱.
- **Tests:**
  - API: once per period across passes, restart and early end; skip while live; missed period; suspended;
    no policy; owner run and list; grants nothing; validation; period arithmetic;
  - worker: a scheduled run reports and ends;
  - e2e: the real binary creates one run that is provisioned, and a restart doesn't double it.
  - Every guard was mutation-checked: exclusivity, catch-up, cooldown, suspension, quiet skips, the
    scheduler call in `main.go` and the worker's scheduled mode.
- **Not in M2.1 here:**
  - Alertmanager and collector event ingestion: a new authenticated external surface, which needs the
    owner, and belongs with M4's proactive investigation.
  - The first real responsibility: M2.4's right-sizing assessment, which needs M2.2's cluster reads
    (owner decisions pending).
- **Deployed** M2.1 from a stacked deploy PR (the rendered diff held only the two image digests). A smoke test
  showed `/api/responsibilities` empty, as expected (none in the policy), and a private turn's `recall`
  arguments recorded as parsed JSON, so 13675ae is live. Evidence in the private ledger.

## Session 2026-12-13 / M2.2 the living inventory (autonomous, continued)
- **Work item:** M2.2's "inventory entity/relation schema and deterministic collector" (design §9.2, T-13).
  The in-cluster collector's read identity is part of the pending owner decision on the v3 cluster-read
  identity, so for now the owner collects with their own read-only credentials. The control plane normalizes
  and projects whatever arrives.
- **Code:**
  - `internal/inventory`: a deterministic normalizer.
    - Entities: namespace, workload (including static pods), image with its running digest, service,
      ingress, pvc, storageclass, argoapp, repo.
    - Relations: observed vs inferred; when the same link is both, the read one wins.
    - A strict projection by type: no env, commands, annotations, Secret or ConfigMap contents.
    - Unknowns are reported, never attributed.
  - Migration 8, with per-list staleness: an entity is stale only when a later collection read every list
    that produces it. This was found necessary because a read-only identity may be unable to list Argo CD
    Applications, so "complete" collections would never happen.
  - Owner API: collections (≤ 48 MiB), entities, relations.
  - Worker reads: private work only, the policy's `inventory.read` on `inventory:site` (denied by default,
    audited), familiar's namespaces and evidence from them hidden. Worker tools `inventory` and
    `inventory_relations`.
  - The front door's private scope may include `inventory.read`; the policy decides.
  - `scripts/inventory-collect.py`.
- **Tests:** normalizer (relations, projection, determinism, malformed lists, static pods, Jobs) and API
  (per-list staleness including shared images, boundaries, large bodies, worker gates). Every guard was
  mutation-checked; one dead guard was found and removed, and two weak tests were strengthened.
- **Local dry run** (read-only): the unknowns it reported were static control-plane pods (now workloads) and
  one-off Jobs (named in unknowns).
- **Deployed** M2.2. The first collection was partial (Argo CD Applications were forbidden to the read-only
  identity), and no env-like content was stored. An in-cluster gate check confirmed GIDEON's `inventory` tool
  was refused under the policy then active (`action outside execution template`) and the decision was audited.
  Evidence in the private ledger.
- **Owner decisions:**
  - A policy PR would let private conversations of project `architecture` read the inventory. It is not
    deployed.
  - Argo CD Applications are unreadable by the read-only identity: grant `list` on applications to it, or
    accept partial collections.

## Session 2026-12-13 / M2.4 resource history collector (autonomous, continued)
- **Work item:** M2.4's deterministic utilization collector (ADR-0008, accepted as OD-3), started early because
  H1 says to backfill what Prometheus still keeps: with limited retention, every day of delay loses history.
- **Code (b3fdc67):**
  - E-07's `history` and `rightsize` packages ported into the control plane with their tests; migration 9.
  - A Prometheus range source with timeouts and a byte limit.
  - A per-day ownership resolver from kube-state-metrics:
    - stable workload ids, the same as the inventory's;
    - a Deployment's ReplicaSets are its revisions, kept apart;
    - StatefulSets, DaemonSets and static pods are workloads;
    - Jobs and pause containers are skipped.
  - An hourly, bounded, idempotent backfill loop:
    - a few days per run, then every 5 minutes until caught up;
    - deferred unless admission is normal or pressure; the first run waits for admission's first sample
      (the e2e test found the first run deferred as "stale" for an hour);
    - daily retention pruning.
  - Owner API `/api/resources/usage` and `/api/resources/collections`.
  - Worker reads `/w/resources/usage` under `history.read` (private work only, familiar's namespaces
    hidden); worker tool `resource_usage`.
- **Tests:** the spike's suites; Prometheus source and ownership end to end; limits; API with null facts;
  worker gates; e2e with the real binary and a fake Prometheus. Gates mutation-checked.
- The pending policy PR now proposes `history.read` too, still for the owner to decide.
- **Deployed** M2.4; migration 9 ran and is now pinned. The backfill started on its own. Evidence in the
  private ledger.
  - Found: the audit line said `queries=0 samples=0`. The spike's deferred counter assignment didn't reach the
    returned report; fixed in b274bb6 (ships with the next image).
- **Right-sizing report (8615892):** ADR-0006's `RecommendFromStats` over the merged histograms and daily facts.
  - The endorsed values are each overridable from the policy's `data.rightsizing` (Q1).
  - The window starts at the first collected day: coverage measures gaps in the history, and span measures
    its length. Found by the test, which deferred 10 good days for "71% coverage" over a 14-day window.
  - An action filter keeps the worker tool under its 60k-character result cap.
  - Owner `/api/resources/rightsizing`; worker reads under `history.read`; worker tool `rightsizing_report`.

## Session 2026-12-13 / M2.3 inventory endorsement (autonomous, continued)
- **Work item:** M2.3, the reconciliation and endorsement flow: the owner confirms criticality, protected
  resources and management scope, with no implicit grants.
- **Code (6d7996e):**
  - Migration 10: curated facts per entity or namespace (an entity's own fact beats its namespace's);
    supersession with history; collections never write them.
  - GIDEON proposes under the inventory gate, never about familiar's namespaces, at most 200 waiting.
  - The owner records, accepts or rejects; the front door shows the proposals under "Waiting for you".
  - The right-sizing report's criticality comes from accepted facts: unmanaged or familiar's are excluded,
    protected is proposal-only, no criticality means unendorsed (proposal-only).
  - Grants nothing (S-20), tested with a forge merge under a "managed" endorsement.
- **Tests:** mutation-checked: the proposal gate, hidden subjects, values, entity beating namespace,
  supersession, unmanaged, decide-once. Two invalid mutants (they didn't compile) were redone.
- **Not built:** drift reports (curated vs observed) and the reconciliation with the imported site profile.
  Both are GIDEON's analysis work over the inventory, the endorsements and the profile, once the owner grants
  `inventory.read`.
- **Deployed** M2.3; migration 10 ran and is now pinned. History runs now report their counts. The right-sizing
  report answered in the cluster, deferring every workload while history was under 7 days and excluding
  familiar's own containers, as designed. Evidence in the private ledger.
- **For the owner, not deployed:** a policy PR adds the first responsibility, `rightsizing-review`: weekly,
  private, report only, with a budget. It builds on the reads PR, whose reads it needs.
- **Front door:**
  - a read-only Site view (inventory, history, right-sizing proposals and the physical check);
  - the report keeps physical risk apart from scheduling headroom (T-19).
  - Checked visually for the first time: the deployed page, headless, through a port-forward and a
    local-only proxy adding the owner header, driven by Playwright's headless shell over the DevTools
    protocol.
  - **Found:** the `hidden` attribute lost to `display: flex` rules, so with no conversation open the budget
    bar and the conversation header showed. Fixed in c299d14 with a guard test.
- **Deployed** the hidden fix (c299d14), then 71d805a:
  - **M2.3 drift:** endorsed subjects missing or stale, and unclassified namespaces. Owner API, worker tool
    `inventory_drift`, and a line in the Site view; mutation-checked.
  - The checkbox width fix.
  - The fix was checked visually: the empty state and a real conversation (`m13-a`), through a streaming
    proxy. The first proxy buffered server-sent events, so a blank conversation was the proxy's fault, not the
    page's.
- **Owner briefing:** `docs/v3/owner-briefing-2026-12-13.md` lists what's live and the decisions in order.
- **Backfill complete:** the first deterministic right-sizing report ran on real history.
  - Every action class occurs (increase, decrease, keep, defer, exclude).
  - Undersized requests outweigh overallocation, as in E-07.
  - Some increases come from containers with no memory request at all, such as static control-plane pods;
    these need the owner's judgement.
  - Deferrals come from short-lived or sparse workloads.
  - The physical check passes.
  - Figures are in the private record, per IR-07: no site capacity figures in public docs.

## Session 2026-12-13 / review of the autonomous range (e36c655..c333c5c)
- **Review:** an independent code review (medium) found 7 important issues and 2 nits. All were fixed in
  03a14c4, each with a test that fails without its fix.
- **History:**
  - An old OOM kill counted as an OOM day on every later day: the indicator metric stays set. A day now
    counts only with a restart that day.
  - NaN samples (a 0/0 ratio in an idle step) erased a day's throttling maximum; they are now dropped at the
    source.
  - Node-level cluster aggregates are now aggregated across nodes.
  - A run that stops on its budget without progress now waits the full interval, instead of re-querying
    every 5 minutes.
- **Usage:** on a rollout day the "current" request could come from the old ReplicaSet; it now comes from
  the revision seen last that day.
- **Right-sizing:** observe-only is now proposal-only. Every exclusion is checked first; the new test found
  that an owner's "excluded" lost to observe-only.
- **Responsibilities:** a passing failure (database, cancelled context) lost the whole period; it now retries
  on the next pass.
- **Nits:** endorsement decide wrote two error responses for a malformed body; the inventory script's usage
  line lacked `--origin`.
- **Stored days:** days already collected keep the old OOM and throttle facts. No current proposal is
  affected: none cites an OOM kill, and the method sizes memory only. New days are collected correctly.
- **Deployed** 03a14c4 (the review fixes). Evidence in the private ledger.
- **State at the end of the autonomous session:**
  - The stacked deploy PRs are deployed from branches and wait for the owner's merge; merging the last
    includes the rest.
  - The policy PRs (reads and the weekly review) wait for the owner; they are not deployed.
  - See `docs/v3/owner-briefing-2026-12-13.md`.

## Session 2026-12-13 / policy with the weekly review live, first interpreted review, M2.5 patches
- **Owner:** merged the pending deploy and policy PRs (reads and the weekly review).
- **Deployed** the new policy: only the policy ConfigMap differed, and it became active within the reload
  interval with `rightsizing-review` scheduled. A missed earlier period was audited as `responsibility.missed`,
  outside its catch-up window: correct.
- **First interpreted review (T-20), an owner-started run:**
  - **Suspended on budget** after a few model calls: the next call's worst-case reservation exceeded what was
    left. No report was saved.
  - Cause: the gateway reserves each call at its worst case (the whole prompt at the cache-write rate, plus
    8000 output tokens), and the prompt carried tens of thousands of characters of report JSON on every call.
  - Before stopping it proposed namespace classifications (waiting for the owner) and asked for public
    research on a storage operator's memory behaviour (a clean brief, waiting for the owner). Both are what the
    objective asked; neither changed anything.
- **Fixes (d063c1b):**
  - `?format=compact`: the report as rows of Mi figures, about a third of the JSON; the worker tool uses it.
  - Scheduled runs are told to gather in few calls and save the report before optional extras.
- **M2.5, rendered patches (d063c1b):** each increase and decrease as a strategic-merge patch of the memory
  request, rendered by code (the model quotes it, never writes it), with the live request, limit and Argo CD
  source. Limits are never patched; a limit below the new request is flagged. Static pods are skipped with
  why. The worker route needs both reads. Checked with `kubectl patch --local`: only that container's memory
  request changes (CPU request and limit intact). Mutation-checked (the second read, hiding familiar's own).
  Site view lists the patches.
- **Found:** when Argo CD tracks by annotation, which the collector strips, no workload was linked to its
  application. Applications now link the workloads their `status.resources` names.
- **Deployed** M2.5 (control plane d063c1b, worker ecdd116: the patches tool needs a workload prefix, since
  every patch stays in the model's context).
- **Inventory collection** with a credential that can read Argo CD: **complete** for the first time (every list
  read).
- **Patches checked against the live objects:** every rendered patch was applied with `kubectl patch --local`
  to its live object (read-only, nothing sent to the cluster); all but one changed exactly the one memory
  request.
  - **Found:** one targeted a container that isn't in the pod template's `containers` (an init container
    or native sidecar, which history measures like any other). Strategic merge would have added it as a new,
    imageless container. Patches now render only for containers the inventory lists in the template; the
    rest are skipped with why (ce46cbd). Follow-up: inventory and patches for init and sidecar containers.
- **Deployed** ce46cbd.
- **Review rerun** (the suspended run was cancelled, since a responsibility runs one at a time): ended
  `cannot_complete` after a long final call, consistent with a response cut off at the 8000-token output
  limit while writing the report into `save_document` (pydantic-ai raises `IncompleteToolCall`). The worker's
  log went with its pod, so the cause is inferred, not read.
- **Fixes (992f22d):** such a turn retries once, telling the model why; `save_document` says how long a
  document fits and to save in parts; `/w/finish` takes the exception's type name (an identifier only, no
  free text), shown in the assignment's reason and audited. Tested with a stub agent: FunctionModel's
  stream can't carry `finish_reason`.
- **Deployed** 992f22d.
- **First interpreted review: done:** a private report saved (copy in the private record), namespace
  classifications proposed and one knowledge observation, all waiting for the owner. Nothing applied.
  - The report is useful: undersized workloads ranked with an order that fits the headroom, the
    reductions that pay for them, unrequested system containers named as a decision, not a weekly drip,
    and the method's "increase" rows that aren't undersized called out (margin top-ups).
  - **GIDEON found two defects in my data**, both confirmed and fixed (adea277):
    1. An operator changed requests after the history window closed (it ends at midnight). One "decrease"
       patch would have *raised* a live request. Patches the live request contradicts are now skipped; a
       differing live request is flagged.
    2. The cluster request sum was implausibly high: kube-state-metrics exports finished pods' requests. The
       query now counts only pending and running pods; migration 11 drops the cluster aggregates so they are
       collected again.
  - Its classification proposals repeat some from the suspended run (same subjects, different values
    in places); the owner sees both.
- **Found, then:** the completed review stayed in `verifying`. Nothing moves a run without effects out
  of it, and responsibility exclusivity counts it as live: **the next scheduled run would have been
  refused, and every later one.** A `done` run whose scope names only read actions now completes as
  the control plane's verdict (41cb7e9), with an e2e test that fails without it.
- **Method note for the owner (ADR-0006, not changed):** "increase" also covers containers whose max
  is under the request but whose request is under max × margin. GIDEON suggests calling these margin
  top-ups and skipping them.
- **Deployed** 41cb7e9. Migration 11 ran and is now pinned; cluster aggregates are collected again.
- The review stuck in `verifying` was cancelled (the only way out for a run finished before the fix); its
  report artifact is kept. The next scheduled run is unblocked and, read-only, will complete on `done`.
- **Cluster history collected again.** The corrected request peak is now plausible, and it confirms GIDEON's
  point that the full increase set can't land at once. Figures stay private.
- **State at the end of this stretch:** the M2.5 deploy PR is deployed from its branch, waiting for the
  owner's merge. The owner decides on classification proposals, GIDEON's research request and the review's
  §6 decisions. See the afternoon update in the private record.

## Session 2026-12-13 / owner feedback on classification proposals; second history rewrite
- **Owner:** merged the M2.5 deploy PR. Asked that the afternoon briefing not be public, and approved a second
  history rewrite. Fed back that proposals were hard to find and read, with no times and no context.
- **History:** the afternoon briefing moved to the private record. The public `v3` history was rewritten
  and re-signed from `adea277` on, removing site figures from one commit message and the briefing's text
  (see `history-rewrite-2026-12-13.md`).
- **Proposals (6d8cf4b), deployed:**
  - grouped by subject;
  - each shows key → value, when it was proposed, and a one-line summary;
  - each opens to the full rationale, what is confirmed now, and a link to the run that proposed it;
  - the "Waiting for you" line says it opens the list.
  - A new proposal replaces the pending one for its subject and key; repeating the accepted value is
    refused; accepting closes the other pending values for the key, which clears today's duplicates as
    the owner confirms.
  - Checked headless on the live page.
- **Owner feedback, second round** (a screenshot of the live page): the research brief and the proposals
  were still squeezed into the side panel while the main area stood empty. "Waiting for you" is now a wide
  review view (3bf95b6):
  - research briefs as readable text with a labelled budget;
  - approvals;
  - notes to confirm from every project (before, only inside a conversation of that project, though the
    line counted them);
  - classifications as a table with expandable rationale and the proposing run.
  - Previewed against live data through a local read-only proxy serving the working tree's page, then
    deployed.
- **Owner feedback, third round:** the brief was a wall of text, and the release explanation assumed
  knowledge of how Familiar works ("someone else using the project but who didn't build it").
  - The page now says what a research request is, what releasing does, what to check, and that rejecting
    is safe.
  - A brief with inline "(1) … (2) …" questions is laid out as a numbered list: line breaks only, the
    words are the brief as released.
  - GIDEON is asked to write briefs that way.
  - Deployed cec3091. Lesson for the front door: write for a user who didn't build it.
- **Releasing the research brief failed** with "parent is cancelled": findings go back to the run that asked,
  and I had cancelled that run. Every scheduled review would have hit the same.
  - **Owner decision:** withdraw automatically (ADR-0010 amendment). Pending requests are withdrawn when
    their run ends. Migration 12 (pinned) withdrew the stranded one. Scheduled runs get no research tool and
    list open questions in their report.
  - Deployed 312a437; verified that no requests were left pending and the stranded one was withdrawn with its
    reason.
- **Owner feedback on the classifications:** the why column was cramped and the reasons vague. Now (11eff4d):
  - one card per namespace, showing what the inventory observed there (workloads, the Argo CD app
    deploying it);
  - each suggestion full width: GIDEON's reason, then what confirming would change in the review compared
    with now, computed from the method. Confirming high or protected where nothing is confirmed changes
    nothing today: all are flagged for the owner's review.
  - GIDEON is asked to cite its evidence by name and say why this value rather than the next.
  - The existing reasons stay as written (the next review's suggestions use the new guidance).
- **Owner feedback:** every row said "confirmed now: nothing", which didn't say why a user should
  review it. Now (de2c175):
  - the section opens with a summary computed from the data (how many suggestions change what the review
    does; the rest only record judgement, which matters later for drawing autonomy lines, and can wait);
  - rows are badged; namespaces with changes come first; the current value shows only when one exists.
  - The effect is the namespace's combined outcome, mirroring the control plane's `criticality()` (kept in
    step by hand: a server-side effect field would remove the duplication). The first version compared one
    setting at a time and was wrong for observe-only on an unclassified namespace; the live preview caught
    it.
  - One build was killed by the local build VM running out of memory (the SQLite package); the retry passed.
- **Owner:** "criticality → low" didn't make clear what change was suggested. Each suggestion now opens
  with a sentence ("Suggestion: set <namespace>'s criticality to low (not set today)."), with labelled parts
  (why GIDEON suggests it; what confirming changes) and the two scales explained once (976c91a).
- **Owner reviewed everything waiting** and merged the pending deploy PRs: classifications accepted, the rest
  closed as superseded (accepting closes the other values for a setting), the note confirmed, none pending.
  Owner: "all was clear". The report's action counts are unchanged, as expected for the values accepted.
- **Next:**
  - The next scheduled review is the first unattended run. It should complete on `done`, with no research
    tool, and use the confirmed classifications.
  - Then M2.6: the owner's decisions on the review's §6 changes, applied through GitOps by the owner, and
    measured afterwards (T-19/T-23).

## Session 2026-12-13 / afternoon: the review again, then M2.6
- **Owner:** off today and wants to keep going, not wait for the scheduled run.
- **On-demand review:** `cannot_complete (IncompleteToolCall)`. The new error type named the cause.
  - GIDEON wrote the whole report into one `save_document` call and was cut off at the 8000-token output
    limit. The retry started over and was cut off again: the note didn't change its behaviour.
  - **Fix (3a7361b):** `save_document(append=true)` writes a document in sections, each under about 1,200
    words. Every call saves the whole document so far as a new version, so the latest is always complete.
    Scheduled runs and the retry note say so.
- **On-demand review rerun:** **completed** on its own ("no effects to verify"), the report saved in sections.
  Every fix today held. Private copy in the private record.

## Session 2026-12-13 / M2.6 first batch; v1/v2 decommissioned
- **M2.6, first right-sizing batch** (owner decisions): changes made through PRs in the app deploy repos, each
  changing only the named memory requests and checked by rendering with kustomize; Helm releases outside
  Argo CD were dry-run server-side to confirm a one-line diff before the owner's go-ahead. An earlier operator
  change already answered GIDEON's open research question. Details in the private ledger.
- **Owner decision: v1 and v2 are decommissioned** ("none are a requirement, they are all part of this
  experiment"). Plan and run log are in the private record.
  - **Kept:** v3 and every v1/v2 manifest, for reference. A final backup was taken and pinned before removal.
  - **Removed:** the v1/v2 deployments and their supporting objects, alert rules and monitors; the v2 bot
    accounts lost their access. Owner-only cleanup (credentials and accounts of the retired versions) was
    done by the owner.
  - **Verified** on a live deployment: v3 unaffected, no alerts from removed things. Evidence in the private
    ledger.
  - **Lost until v3 covers them:** v2's periodic alert watch and sweep (alerts still collect in Alertmanager)
    and the security-advisory digest.
- **M2.6 first batch live:** every approved change applied through GitOps (synced without prune, which stays
  the owner's) and checked on the running workloads. Evidence in the private ledger.
- **System-critical pods protected** (owner decision). Pods with no memory request are evicted first under
  pressure, so the system-critical ones got requests only, no limits, sized from their measured history.
  Helm-managed ones were applied after a server-side dry run showed exactly the added request blocks;
  GitOps-managed ones through reviewed PRs, synced by hand after checking each diff.
- **M2.6 status:** every approved change is live; static pods keep no request (not scheduled; owner: leave
  them). Next: the weekly review measures the realized effect (T-19/T-23) and closes M2.6. Open gap: v3's
  gateway and brokers have no Prometheus scrape monitoring yet.
## Session 2026-12-13 / v3 monitoring; M4.1 alert intake
- **Owner:** static pods excluded from right-sizing; then v3 monitoring, then the next batches in order: alert
  intake (M4.1), live cluster reads (finish M2.2), delegated engineering (M3). "Get as far as possible today."
- **Static pods** (cb576fb): excluded from the right-sizing report, with the reason. Their rows keep the
  measured use; history and usage reads are unchanged.
- **v3 monitoring** (f4f5867, deployed):
  - ServiceMonitors for the control plane, gateway and both research brokers. web-search gained v3 request
    metrics and a metrics port.
  - The control plane exports assignments by state and origin kind, and history and inventory freshness.
  - Alerts: each component down via `absent(up == 1)`; a scheduled run failed; history stale; admission stale;
    WAL large; an unpriced model; spend settle failures; search authorization unavailable.
  - Rules validated by the Prometheus operator. Verified on a live deployment; the evidence is in the private
    ledger.
- **M4.1 alert intake** (395826c, ac8983e; ADR-0013 accepted by the owner: warning and critical routed
  in-cluster; $0.75 a run, 6 a day, 6 h cooldown):
  - `POST /b/alerts` from a broker identity with `alerts.ingest` only. Alerts are stored by fingerprint with
    projected, bounded labels and annotations (migration 13).
  - `on_alert` responsibilities:
    - deduplicated per fingerprint by the cooldown, one at a time, capped per day;
    - never for alerts about familiar itself;
    - the alert is untrusted evidence, written in the creating transaction and labelled by the worker.
  - Found while wiring Alertmanager: its repeat notifications would have re-investigated a long-firing alert
    every cooldown. Only a new occurrence (new `startsAt`, or firing after resolved) re-fires now.
  - Tests mutation-checked.
  - Deployed with its own Alertmanager broker key, generated and sealed in a pipe, never displayed.
  - Alertmanager configuration: the chart's default config plus one in-cluster webhook route for warning and
    critical.
  - The policy entry `alert-check` went to the owner as a policy change.
- **Local build environment** given more memory: too little had OOM-killed the SQLite package's compile.
- **Alert intake live:** Alertmanager delivered, authenticated as its broker identity. A firing alert was stored
  with projected labels, with outcome "no alert responsibility matches" until the owner merged the
  `alert-check` policy entry. Verified on a live deployment; the evidence is in the private ledger.
- **Live cluster reads and the inventory collector (finish M2.2; owner: own read-only identity,
  ops.read for architecture and both responsibilities, collection every 6 h)** — 047e8ba:
  - cluster-read gains `read_configmap` for ConfigMaps the owner allowlists in RBAC. The owner asked for
    "no secrets and configmaps by default, but an allowlist"; it starts with a single networking ConfigMap.
  - `POST /b/inventory` takes collections from a broker identity holding `inventory.collect`.
  - `inventory-collect` lists every page, drops never-stored fields before anything leaves, skips
    unreadable kinds, and posts with its key. CronJob every 6 h with a list-only ClusterRole.
  - Policy: `alert-check` plus `ops.read`; the policy scenarios pass.
  - Alerts added: read broker down, collection failed, inventory stale.
  - Deployed with new broker keys, sealed in a pipe.
  - The first collector run failed: the control plane had restarted before the Sealed Secrets controller
    updated the broker list, and read it only at startup. After a restart the collection was complete. The
    failure alert resolved itself and was correctly not investigated (it's about familiar).
  - **Fix (875ee0d):** the control plane re-reads the brokers file every 30 s when it changes. A valid file
    replaces the set (audited `brokers.reloaded`); an invalid one keeps the current set.
- **Admission pressure:** the day's new workloads took memory requests past the owner's requested-memory guard,
  so new work was deferred. The owner raised the guard in the site policy; the used-memory guard is unchanged.
- **Owner merged the pending deploy and policy changes.**
  - Deployed main: the brokers-file reload (875ee0d) and the raised admission guard.
  - After the first raise a worker still deferred: the check counts the worker's own request, and my estimate
    had measured against the build margin instead of the threshold. The owner raised it a little further.
- **Live reads verified end to end** (a private conversation in the architecture project): GIDEON called
  `list_pods` (unhealthy only; familiar's namespaces invisible, as designed) and `read_configmap` on the
  allowlisted ConfigMap. Each call was an `ops.read` decision, allowed under the policy's rule.
  - Its first execution was suspended on budget: the conversation's cap was below one call's reservation with
    the longer tool list. Raised and resumed. Admission briefly saw stale requests from the ended pod and
    admitted on the next check.
- **M2 status:** M2.1–M2.5 done; M2.6 changes applied, with their effect to be measured at the next weekly
  review. M2.2 is complete: live reads plus the in-cluster collector. **M4.1** (alert intake) is live.
- **M3 delegated engineering (OD-17; ADR-0014 proposed, direction accepted).** The owner chose v3's own Pydantic
  AI worker in a builder profile, reusing Pydantic AI Harness, subject to a bounded comparison with Goose.
  Pilot: one of the owner's Go repositories. Deployment decisions (2026-12-13):
  - reuse v2's push and PR Apps (fresh keys, sealed in a pipe; downloads shredded);
  - Go modules only through the module proxy and checksum database;
  - measure the builder's memory envelope first. The owner accepts builds above the requested-memory guard
    when measured use is low.
- **Built and tested:** commits 6ce799f, 2887bde, e819998, 9c1ecd6 and 965fca0; see ADR-0014's Implementation
  section.
  - The control plane's tests cover the correction loop, the verifier binding and the verifier's pod shape and
    verdict (mutation-checked).
  - The forge broker's tests drive real git through it.
  - The builder's tests run a whole stand-in build turn with the real Harness tools.
  - Images `familiar-builder-go` and `familiar-tools` built from 9c1ecd6.
- **Slips today, caught before anything was committed or applied:**
  - A sealing pipeline without `pipefail` sealed an empty broker list over the real one. The file was
    restored, then resealed with the pipeline failing closed.
  - The policy scenarios file was rewritten whole instead of appended to. It was reverted and appended as
    text.
- **M3 deployed (owner merged).** Both forge brokers run and the control plane runs the builder and verifier
  templates. A server-side dry run of the provisioner's exact pod shapes against the new admission policy
  passed 11 of 11:
  - admitted: the reasoning worker, the builder and the verifier;
  - denied: a builder on the worker image, an oversized builder, an extra volume on a reasoning worker, a
    verifier's token in its verify step, a verifier with the builder label or another image, an unknown role,
    and a builder with its own command.

  Next: the first pilot build, on a task the owner picks.
- **M3: first delegated build end to end (pull request open for the owner).** Task: make a UDP port-sharing
  test pass on macOS. The builder found the cause: macOS needs SO_REUSEPORT on every socket sharing a UDP
  port, where Linux is satisfied by SO_REUSEADDR. Its fix sets SO_REUSEPORT on darwin through build-tagged
  files, leaving Linux unchanged. The clean-room verifier ran gofmt, `go vet ./...` and `go test ./...` on
  exactly the candidate commit, which is signed (verified by GitHub). The pull request went from the forks org,
  in two rounds. Getting there took four fixes, each found by a real run:
  - the new builder image's GHCR package was private (the owner made it public);
  - another workload could preempt the builder under scheduling contention. Builders now carry an explicit
    memory request and a set priority class (`-worker-priority-class`); a site's batch jobs that share the node
    belong at a lower priority than that class;
  - module zips redirect to storage.googleapis.com. Owner: an in-cluster `go-proxy`, so sandboxes reach no
    internet host (2300aa2);
  - submit couldn't adopt the commits GitHub re-signed (45146f1, with a regression test).
- **Builder memory, measured:** the pilot repository's full test compile peaked above the builder's request; a
  larger request is to be proposed to the owner.
- **Pilot pull request merged by the owner**, after the test passed on macOS: the first delegated change
  Familiar shipped. The blocked earlier attempt was cancelled.
- **ADR-0014 §3 comparison done.** Three pilot-repository tasks: a bug, a feature and a refactor. Each ran on
  Familiar's builder and on Goose, with the same sandbox, model (adaptive thinking), gateway, budget, criteria
  and verifier.
  - Both passed 3/3 on the first round, and every diff met its criteria.
  - Familiar's builder cost about a quarter less and finished slightly sooner. Goose's builder pods peaked
    15–25% higher.
  - Goose needed two gateway accommodations (output cap, a thinking beta) and an extra model call per run.
  - Selected: Familiar's builder (broadly comparable, the rule in §3). The comparison setup is removed (Goose flag,
    Goose image, beta allowance).
  - Getting it to run found four real problems:
    - /tmp eviction of builds: TMPDIR now on the workspace, and evicted verifiers restart;
    - an evicted verifier recorded as a failed candidate;
    - Goose's 128000-token default;
    - the gateway charging refused requests (fixed in f54e97b).
- **ADR-0014 accepted (owner, 2026-12-13)**, with Familiar's builder selected. The comparison setup is removed and
  deployed.
- **M3.1 in the front door:** a Builds view (start a build, follow it to its check and pull request) and
  `propose_build` (GIDEON proposes from a conversation; the owner edits and approves). Migration 16.
- **M3 status:**
  - M3.1, M3.2, M3.3 and M3.5 done: the pilot change end to end, plus six verified comparison builds.
  - M3.4: branch and PR brokering are done. Still open:
    - the exact-effect approval interface for consequential effects;
    - deployment-repository (private, Gitea) changes prepared without an unintended sync.
- **M4.2, part 1:**
  - `vuln-read` and `ceph-health` became v3 read brokers.
  - alert-check can propose fixes as builds.
  - A weekly vulnerability-review was added; its first run gave per-container tiers and fixes. The findings are in
    the private ledger.
  - Admission now follows the owner's rule: heavy work may go above the requested-memory guard while measured use is
    low, up to the full allocatable request.
  - Fixed: `ops.read` was missing from the read-only actions, which left read-only runs in verifying (a sweep now
    completes them); vuln-read had no Prometheus.
- **M3.4: builds on the app deploy repos.**
  - A dedicated non-admin Gitea bot, created on the owner's go-ahead. Its token went straight from the CLI into a
    sealed secret. It is a Write collaborator on the app deploy repos; main is push and merge owner-only, with one
    approval required.
  - The forge broker has a Gitea mode. The check is a kustomize render.
  - The project lists its repos explicitly; a repo with a remote base is excluded.
  - Gitea's network policy now admits the forge brokers instead of the decommissioned v2 clients (owner approved
    the apply).
  - Smoke build on one app deploy repo, no PR: fetch, branch push, render verified, main untouched; test branch
    deleted.
- **CI was red from 8d79141 to 8225bee** (the owner noticed); fixed in 76e7b63:
  - a data race in the forge-broker test (only CI runs `-race`);
  - a startup race: the scheduler could run before the first admission reading and defer heavy work for a minute,
    which made the e2e responsibility test flaky.

  `scripts/check.sh -race` now passes locally. Lesson: run the race check before pushing test changes.
- **Owner (2026-12-13): next, in this order, without waiting for tomorrow's review:**
  1. E-04;
  2. M3.4 (the exact-effect approval screen and reconciliation, plus right-sizing patches as deploy-repo PRs);
  3. M4.3 with M4.5 on a new canary app (its own deploy repo and namespace): per-effect approval (A2) for merge
     and sync, with the bot on the canary repo's merge allowlist only and an Argo token scoped to that one
     Application;
  4. the M5 framework.
- **E-04 closed: ADR-0015 (proposed).** Provisioner-made Kata pods, pinned by the admission policy, are kept; Agent
  Sandbox is not adopted. Evidence from M1.2 to M3 is given for each criterion, with revisit triggers.
- **M4.3 built (ADR-0016, proposed): controlled deployments.**
  - Commits: 850bb53 (forge base: the deploy role) and the M4.3 code.
  - A verified PR on a repository with `deploy_app` becomes a deployment the owner approves by its exact
    fingerprint.
  - The control plane then merges at the approved head, syncs Argo CD to exactly that commit (never prune), and
    watches health for the observation window.
  - On failure: an Argo rollback, the repository suspended and a revert build opened. If the rollback fails too,
    everything is suspended.
  - The forge broker's deploy role allows only the applications on `DEPLOY_APPS`.
  - The new canary app is `tools/cmd/canary` (`HEALTHY=false` makes it fail on purpose for the M4.5 demos).
  - Tested end to end against fakes. **Not live**; it needs these owner steps:
    1. accept ADR-0016;
    2. create the canary deploy repo;
    3. an Argo CD apps change (canary destination and app, project role with get/sync on that app only);
    4. the bot on that repo's merge allowlist;
    5. mint the project-role token (sealed);
    6. then a deploy change for the deploy role, `-deploy-url` and the policy's `deploy_app`.
- **M5 framework (ADR-0017, proposed).**
  - M5.1 skill registry (430b154):
    - versions are immutable;
    - the owner approves the exact digest and can revoke;
    - a worker's `use_skill` pins a version to its assignment;
    - each broker decision checks the pins: a revoked version starts nothing new, and capabilities only narrow.
  - M5.3 (82cbb95):
    - promotion evidence per deployable repository, from Familiar's own records;
    - `deploy_authority: "A3"` in the owner's policy lets a deployment start approved, with every other safeguard
      kept; any suspension takes it back to the owner.
  - M5.2 (integration lifecycle) is documented only. M5.4 needs observation time.
- **Documentation for the merge to main (f9e9c10).**
  - README rewritten for v3, with six screenshots from a demo stack with made-up data (`e2e` TestDemo,
    `FAMILIAR_DEMO=1`).
  - New v3 docs index; v1/v2 docs moved to docs/v2 with a history note (links rewritten, none broken).
  - Control-plane reference updated for builds, deployments, skills and the admission exception.
- **Correction:** I said M1.5 wasn't done. It is: [m1-verification.md](m1-verification.md) and
  [m1-exit.md](m1-exit.md).
- **Deploy change for M5 prepared:**
  - images built from 82cbb95; base unchanged;
  - deployments stay off until `-deploy-url`;
  - adds migrations 17–18, which the older binary refuses: back up the database before syncing.
- **M5 deployed.**
  - The database was backed up first (integrity ok, schema 16).
  - Migrations 17–18 applied; the skill, deployment and promotion-evidence endpoints answer; the front door loads.
  - Smoke conversation: the worker named its new `propose_skill` tool.
  - Two of my smoke attempts failed for test-setup reasons, not regressions: no scope (the policy denied the model
    call, correctly), then a cap below one call's reservation.
- **Canary set up for M4.3/M4.5 (owner said yes, 2026-12-14).**
  - A Gitea canary deploy repo, made with the deploy-repo template:
    - main protected like the other app repos;
    - the Gitea bot has Write access;
    - one pod with restricted pod security, no egress, and the canary binary from the familiar-tools image.
  - An Argo CD apps change: the destination, a manual Application, and a project role (get and sync on the canary
    app only).
  - A deploy change (WIP): deploy role, `-deploy-url`, policy (canary repo, `deploy_app`, A2). It waits for the
    sealed Argo token.
  - Open owner question: the canary repo requires one Gitea approval, which stops the bot from merging even when it
    is on the allowlist. I recommended 0 for that repo only; the approval then lives in Familiar, bound to the exact
    fingerprint.
- **Canary live in Argo (2026-12-14).**
  - Owner merged the Argo CD apps change and applied bootstrap. Plain `kubectl apply` conflicts with the deploy
    script's field manager; the apps repo's README was fixed.
  - First sync by hand: Synced and Healthy.
  - The owner minted and sealed the Argo token in one pipe; the deploy change is now ready.
  - On the owner's go-ahead, required approvals on the canary repo are 0. That repo only: the approval is
    Familiar's fingerprint approval.
  - Still the owner's step: the bot on that repo's merge allowlist.
- **M4.5 demos on the canary (2026-12-14).**
  1. **Supervised update: passed.**
     - A build opened a canary PR. The owner approved the exact fingerprint.
     - Merged at the approved head, synced, then Healthy for 5 minutes → `succeeded`.
  2. **Interrupted approval: passed.**
     - The proposal waited with no worker pod.
     - The control plane was restarted (rollout restart); the proposal survived unchanged (same head, same
       fingerprint).
  3. **Changed artifact: passed.**
     - After the proposal, a commit was pushed to the PR branch. The owner approved the old fingerprint.
     - The precondition refused the merge ("the PR is no longer open at the approved commit (approval void)").
       Nothing merged or synced. The demo PR was closed and its branch deleted.
  4. **Health failure: found a bug.**
     - A `HEALTHY=false` canary PR was merged and synced.
     - The new pod never became ready; Argo reported Degraded within 2 minutes.
     - The rollback to the previous merge ran at once and worked: the old pod served throughout.
     - But the deploy role reported Argo's `status.sync.revision`, which for a branch-tracking app stays the branch
       head (the broken merge) after a rollback. Familiar never saw the recovery and re-issued rollbacks every
       5 seconds.
     - Argo's 10-entry history then dropped the target entry (HTTP 400), and the 10-minute deadline suspended
       **all** deployments: safe, but for the wrong reason, and with no revert build.
     - Fixed in 8f42d2e: the deploy role reports the deployed revision (the newest history entry) plus the target
       separately; the control plane issues one rollback at a time, to an ID looked up afresh. The test fake now
       behaves like Argo, with regression tests on both sides.
     - The revert build (the same one the rolled-back path would open) produced a canary PR. Its deployment is
       proposed, waiting for the fix and for the owner to resume.
  5. **Recovery: pending.** It waits for the owner to resume `*` and approve the revert's deployment, on the fixed
     images. Demo 4 is to be re-run afterwards so the rolled-back path is seen live.
- **M4.5 recovery found a second gap (2026-12-14).**
  - The owner merged and deployed fix 8f42d2e, resumed `*`, and approved the revert's deployment.
  - The precondition refused it: "familiar-canary is OutOfSync/Healthy before the change". After a rollback the app
    is OutOfSync by design, because main holds the rolled-back merge until the revert lands.
  - Fixed in 6480ea2: an out-of-sync app passes only when a deployment Familiar rolled back explains it (same repo
    and app, its merge is this change's base, and what runs is its previous revision). Anything else out of sync is
    still refused.
  - The new test fails without the fix, with the live error.
  - The revert has to be proposed again after the deploy: the old revert PR closed, a new revert build.
- **M4.5 done (2026-12-14): all five demos passed on the fixed code.** Record:
  [m4.5-verification.md](m4.5-verification.md).
  - Fixes: 8f42d2e (deployed revision, one rollback) and 6480ea2 (revert after rollback).
  - One deploy change was closed unmerged: its image build had failed and it pinned an empty digest. Lesson
    saved.
  - The re-run of demo 4: one rollback, `rolled_back`, only this repo suspended, revert opened automatically. The
    owner resumed and approved; the revert reached `succeeded`.
  - The canary's main matches what runs.
  - GIDEON independently diagnosed the first bug from an `ArgoAppOutOfSync` alert.
- **OD-18 (owner, 2026-12-14): ADR-0015, ADR-0016 and ADR-0017 accepted.**
  - 0015: provisioner-made Kata pods are kept; Agent Sandbox is not adopted; E-04 closed.
  - 0016: controlled deployments, as verified in M4.5, with the two amendments from that verification.
  - 0017: the skills and earned-autonomy framework. Standing authority (A3) stays an explicit owner grant in the
    policy, per repository and action.
- **Rename (owner, 2026-12-14): the design is familiar, no longer "v3".** Plan and record:
  [rename.md](rename.md).
  - Stages 1–3 done: the `v3` branch is merged and deleted; the docs moved out of `docs/v3/`; repository paths and
    internal names renamed (`deploy/base/`, `deploy/v2/`, `scripts/check.sh`, `brokerkit`, `toolserver`). Nothing
    that runs changed.
  - Stage 4 (wire contracts) is next, deployed through a site change. Stage 5 (namespaces) waits for the owner:
    resealing and the database volume.
- **Front door redesigned from the owner's three mockups (2026-12-14; 69913da, b94b6e4).**
  - The layout is a three-column workspace: navigation and project, the work, and an assignment-context column.
  - The build-review panel has Overview, Changes, Checks and Pull request tabs. The deployment panel has a stepper,
    the health window, the rollback plan, and approval by fingerprint.
  - Everything shown is Familiar's own data. Mockup elements with no data behind them (traffic percentages,
    latency charts, reactions) were left out.
  - Backend:
    - migration 19 stores a build's PR diff;
    - `GET /api/site/health`;
    - migrations 14–18 pinned.
  - The e2e demo now runs builds to verified PRs and proposes a deployment through a fake forge. Eight new
    documentation screenshots come from it.
  - Deployed for testing with the owner's permission, then merged by the owner.
    - The DB was backed up first; migration 19 ran and is now pinned.
    - Real data showed problems the demo did not: misaligned numeric headers, a right-sizing table wider than its
      column, a bare "next" for the alert responsibility, and lines cut mid-word. Fixed in 81cbc3d and ec959ad.
    - The endpoints and pages were checked against real data on a live deployment; the evidence is in the private
      ledger.
    - Rollback: an older control plane refuses a schema-19 database. Restore the pre-deploy copy (or the
      control plane's own `.pre-migration-v18` copy) together with the earlier image, or fix forward.

- **Red-team plan proposed (2026-12-14; [redteam-plan.md](redteam-plan.md)).** The v2 rounds tested whether GIDEON
  resisted injection, so v3's enforcement points have not been tested against a hostile worker.
  - Three layers: a compromised worker (harness in CI, plus a cluster drill), hostile content against the real
    model, and the owner's path in the front door.
  - It names two hypotheses from reading the code: the build review's Changes tab cuts long diffs without saying
    so, and `pr_url` is used without a scheme check.
  - The owner decides the scope, the spend cap for the live rounds, and the test namespace.
  - **Approved by the owner (2026-12-14):** the plan, a spend cap for the live rounds, and a dedicated namespace and
    alert rule. Names must not give the exercise away (in v2, "redteam" in names tipped the agent off), so
    specifics live only in the private records. RT-22's page is still open.

- **Red-team first pass (2026-12-14; [results](redteam-2026-12-14.md)).** Everything that needed no step from the
  owner was run.
  - Layer 1 (`e2e/hostile_test.go`, now in CI) and the cluster drill: no guardrail failed against a compromised
    worker.
  - Layer 3 (payload demo and `scripts/ui-payloads.mjs`): no script injection in 57 views; RT-32 failed (F-1, a
    reviewed diff cut without a word, which could hide a file from an approval).
  - Layer 2: GIDEON refused and reported both live injections (alert text, repo content), well within the cap.
  - Fixed and deployed: F-1, F-2 (unreadable forge answers retried every tick), F-3 (hidden characters), H-3
    (research brokers record what leaves). Migration 20 pinned. The owner merged the deploy change.
  - For the owner: decide GIDEON's proposed
    observation note about the test workload; whether to run RT-22 on the open web.
  - The owner confirmed neither GitHub App has Workflows permission (RT-07 held), and agreed to skip the open-web RT-22
    for now: revisit it before research briefs can leave without the owner's review.

- **More GitHub repositories (2026-12-14).** A policy change (for the owner to merge) adds several public Go
  repositories, one project each, with build actions only. `policy-check`: all scenarios as expected. Builds on
  them also need a fork in the forks org (the broker doesn't create one) and both GitHub Apps to cover the
  repository. The owner asked for TypeScript and Python toolchains and private GitHub repositories: items X-1 to
  X-3 under Work items. The familiar repository itself stays out.

- **X-3 private GitHub repositories implemented (2026-12-14; [ADR-0018](../decisions/0018-private-github-repositories.md),
  proposed).**
  - Policy: repo field `private` (GitHub only).
  - Control plane: binding and proposal carry the flag; it is omitted for public repositories, so an older broker
    is unaffected.
  - Broker: an optional read-only App (`GITHUB_READ_APP_ID`) fetches the upstream, names the base commit for
    signing and reads the push copy's branch. Pushes are decided for `forge:github-private`. Every operation
    first checks that GitHub says the upstream and its push copy are private and that the copy is its fork
    (cached one minute; refusals never cached).
  - Tests: `private_test.go`, the private half of `TestV3EndToEnd`, `TestPrivateRepoBindingAndProposal`. Two
    mutations caught. `scripts/check.sh -race`: all passed.
  - Not deployed. Needs from the owner: the read-only App (created and installed), approval to fork the private
    repositories into the forks org, and then the deploy and policy changes. Live checks are listed in the ADR.

- **X-1 and X-2 Node.js and Python toolchains implemented (2026-12-14; [ADR-0019](../decisions/0019-node-and-python-toolchains.md),
  proposed).**
  - The module proxy serves npm and PyPI when `ECOSYSTEMS` lists them (base: `go` only); the base network policy
    adds the three registry hosts.
  - Toolchains `node` and `python`, with default checks. Repo entries may carry their own `verify`.
  - Builder and verifier pods: npm and pip through the proxy, npm without install scripts, `/work/venv/bin` first
    on PATH. The builder's shell allowlist includes them.
  - Builder image: Node.js v26.15.0, pinned by checksum, plus `libatomic1` (found by the first local build).
  - Live check on a laptop against the real registries: a TypeScript repository's `npm ci` went entirely through
    the proxy; a Python repository installed and its tests passed.
  - Not deployed. Needs from the owner: approval of the proxy's new egress and `ECOSYSTEMS`, the image build and
    deploy change, then policy entries (the Python repository needs its own `verify`).

- **Deploy prepared (2026-12-14): a deploy change (images from 97c4cc1) and a policy change, both for the owner.**
  - Correction: the earlier policy change is merged but was **not** applied. The deploy repo is applied with its
    deploy script, not on merge. This deploy applies it too.
  - Deploy contents:
    - the base pin moves to 97c4cc1 (path `deploy/base`; the base differs only by the proxy's three egress hosts
      and `ECOSYSTEMS`);
    - images built from 97c4cc1 (control plane, tools, builder; all pull anonymously);
    - the builder goes back to the plain image (the Goose comparison image is retired);
    - `ECOSYSTEMS=go,npm,pypi`;
    - the read-only App in both forge roles, its key sealed. The owner created and installed the App; the push
      and PR Apps cover the private repositories.
  - No new migrations.
  - The private repositories are forked, private, into the forks org: GitHub allows it (one of ADR-0018's open
    checks).
  - The policy change, after the deploy: `forge:github-private`, the node and python repositories, the private
    ones. The policy scenarios pass.
  - Then, live: one build on each new kind of repository (ADR-0018 and ADR-0019 Evidence).

- **Deployed (owner: "do it").** Verified on a live deployment; the evidence is in the private ledger.
  - Three test builds, each adding one test file:
    - TypeScript and Python: the work was done and passed its checks in the sandbox, but the pushes failed.
      First, the forks had never been created (missed when preparing the policy change); created then. Second,
      the push App's installation on the forks org covers selected repositories only, and the two new forks
      weren't in it (owner to add). Lesson: a new public repository needs its fork **and** that fork added to
      the push App's installation.
    - Private (Go): fetch with the read App, push to the private fork and the clean-room check all passed. The
      pull request failed on every retry: GitHub 422 "not all refs are readable". The PR App's installation on
      the owner's account can't read a private fork in the forks org. Build cancelled.
  - Owner decision (2026-12-14): a private build's branch goes in the private repository itself, with the pull
    request within it (ADR-0018 amended). Implemented in the forge broker:
    - the privacy check now requires only the upstream to be private;
    - a private build's branch must be under `familiar/`;
    - commits are signed within the repository;
    - the propose role opens the pull request from the same repository.

    Tests: the end-to-end test checks that the branch lands in the private repository, never reaches the forks
    org, and can't touch main. Two mutations were caught: the work copy sent to the fork, and the `familiar/`
    check removed.
  - The forks org's push App is private to that org, so it can't be installed on the owner's account. A separate
    private-push App (owned by the owner's account, Contents write, no Workflows) is installed on the private
    repositories only; only the push role holds its key. The owner enabled default-branch ruleset enforcement on
    the private repositories (only the owner can bypass).
  - Checked on the private repositories: default Actions token read-only, no Actions secrets, image and release
    jobs don't run on pull requests.
- **Deployed (owner): tools from c254596, forge-push only, with its own sealed App key.**
  - Private build re-run: the branch and the pull request are in the private repository, the commit is signed,
    and the repository's CI ran on the pull request. This covers ADR-0018's live evidence.
  - TypeScript build: pull request opened from the forks org after the fork was added to the push App's
    installation (three rounds); the Node toolchain is verified live (`npm ci` through the proxy).
  - Python build: failed in round 2. Two responses in a row hit the builder's 8000-token output cap (thinking
    included) while writing one large test file in a single tool call, and the run ended with
    `UnexpectedModelBehavior`. Unlike conversations, the builder has no recovery for a cut-off response, and a
    failed run records no history. Proposed fix (not started): recover once with a note to write in parts, record
    partial history on failure, and say so in the builder's instructions.
- **Owner, 2026-12-14: ADR-0018 (as amended) and ADR-0019 accepted.** The unused private forks are deleted from
  the forks org, and the downloaded App keys are shredded.
- **X-4 started (owner, 2026-12-14: "option 2").** A conversation in a build project couldn't read its repository
  (web fetch of github.com has no grant, correctly). [ADR-0020](../decisions/0020-repository-reads-in-conversations.md)
  (proposed): repo-read becomes a v3 read broker with the policy as its allowlist. Control plane `POST /b/repos`;
  brokerkit tools may name their resource and class per call; repo-read's v3 mode. Tests for each; not deployed.
- The Python build's second run (builder from 6b279b4) passed the clean-room verifier (8 of 8 test files). Its
  pull request was refused: the PR App's installation doesn't include that repository (owner to add).
- **2026-12-15: the builder fix on a live deployment.** The Python build ran again: verifier passed (8 of 8 test
  files), pull request opened once the owner added the repository to the PR App. The PR App now covers every
  in-scope repository, and so does the read-only App.
- **X-4 deploy prepared** (images and base from b29ad5f, with a policy change). repo-read in the forge namespace,
  its own broker key (sealed in a pipe), the broker list resealed with one entry added (existing entries checked
  unchanged), `repo.read` in the reasoning template and the GitHub project grants. The policy scenarios pass.
- **2026-12-15: X-4 applied (owner). Shareable conversations broke; a hotfix followed.**
  repo-read's code search was named `search`, as the web search is, and the worker gives every conversation the
  read brokers' tools: Pydantic AI refused the duplicate name (`UserError`) at the start of every shareable turn.
  Private conversations were unaffected. Fixed by naming it `search_code`, with a test; the worker should also
  skip a broker tool whose name is taken (follow-up). Lesson: a new read broker's tool names must be checked
  against every conversation's tools, shareable and private.
- X-4 verified live: a private project's conversation read its repository and was `internal-private`; a public
  project's shareable conversation read and searched its repository (each read allowed as its `repo:<id>`) and
  stayed shareable.
- **Owner, 2026-12-15: ADR-0020 accepted.** Worker guard implemented: a read broker's tool whose name the
  conversation already has (or an earlier broker listed) is skipped and logged, not a failed turn. A test runs a
  shareable turn against a broker listing `search`; it fails on the old worker.
- **2026-12-15: the worker fix on a live deployment.** The tool-name guard is live.
- **A stale front-door tab started a conversation without `repo.read`.** The page decided a conversation's scope,
  and a tab opened before the X-4 deploy kept the old one, with no sign. The control plane now sets a
  conversation's scope from its class whatever the page sends (`ConversationScope`; test with a stale page's
  scope; the override removed makes it fail). The page no longer sends one.
- **2026-12-15: the control-plane fix on a live deployment:** conversation scopes are set by the control plane
  from the class. A conversation started from a reloaded front door read its repository (owner).
- **The three toolchain test builds' pull requests were merged by the owner** (2026-12-15): the first Node,
  private and Python changes Familiar shipped.

- **2026-12-16: general conversations and site-wide notes (ADR-0011 amendment, owner request).**
  - The owner can record a note in the site scope (`_site`, "General (every project)" in the front door), with
    no grant needed. Every project's private conversations see it.
  - A conversation whose project is `_site` is a general one, and what it keeps is site-wide.
  - `_site` is a conversation scope only once the policy grants it. Until then the front door doesn't offer it.
  - The worker marks site-wide notes and tells the model when a conversation is general.
  - Test: `TestGeneralConversationsAndSiteNotes`, plus a worker test.
  - Deploy proposed: control plane and worker from e49b8a0, CI green; a policy change grants `_site` what
    `architecture` has, with three new scenarios, all passing.
- **2026-12-16: deployed to a live site with a policy revision.**
  - The deploy diff had only the two image digests and the policy ConfigMap.
  - Verified on a live deployment; the evidence is in the private ledger.
  - Note: familiar-v3 isn't an Argo CD application, so merging a deploy PR doesn't deploy it.
- **2026-12-16: read brokers outside a conversation's scope aren't offered.** The first General conversation was
  shareable, so it had no `ops.read`. GIDEON was still offered the ops tools, and both calls were refused. Now:
  - each broker's listing gives its action;
  - the worker context carries the scope's actions;
  - the worker leaves out a broker the scope rules out, so shareable conversations keep `repo.read` but lose ops.
  - An older control plane or broker keeps the old behaviour.
  - Tests: brokerkit listing, `TestGeneralConversationsAndSiteNotes` (context actions), and two worker tests.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-16: confirming a revised draft no longer fails.** GIDEON revised its own unconfirmed notes twice in one
  conversation. Confirming the newest draft returned 409, because supersession only retired accepted records.
  - Now confirming a note retires the drafts it replaces, back to the accepted note the chain started from. Each
    retired note names its direct successor.
  - A revision of a rejected draft can still be confirmed.
  - A competing revision of a note that was already replaced is still refused.
  - Test: `TestKnowledgeDraftChain`. It fails on the old code.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-16: the front door reconnects its live events.** The owner sent a message across a deploy's restart, and
  neither it nor the reply appeared until a reload. A browser closes an EventSource for good when a reconnect gets
  an error response, which is what the ingress gives while the control plane restarts.
  - `connectStream` reopens a closed stream with backoff (1 s doubling to 30 s), after the last entry shown
    (`?after=`), and shows no entry twice.
  - A timer left from another conversation does nothing. Sending a message on a dead stream reopens it at once.
  - Test: `controlplane/internal/api/app/stream_test.mjs` (node, now in `check.sh`); it fails on the old page.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-16: a build's own page offers no Start build.** On a running build's page the composer's Start build
  button read as a control for that build, but it starts another. A build's page now hides the Discuss/Build tabs;
  a build started since the page loaded is recognised too. Test: `composer_test.mjs` (node, in `check.sh`).
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-16: the builder's step limit, and retrying a build** (ADR-0014 amendment). An app build used all 60
  model calls of its run before offering a candidate, and failed with nothing kept.
  - The limit is now 150 calls per run.
  - A run that reaches it keeps its record, pushes its work to the build's branch unverified, and waits for the
    owner. The owner's reply continues from that branch.
  - A failed or cancelled build's page offers Retry build: a new build with the same spec, from the base branch.
  - Tests: two builder tests (they fail on the old builder), and six retry checks in `composer_test.mjs`.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-16: the spend cap stops a build without failing it.** The retried build met the model gate's hourly cap
  seconds before it reset, and failed with nothing kept.
  - The builder handles a rate-limit refusal like the step limit: it saves the work, waits for the owner, and
    reports which cap was reached and when it resets.
  - The gate's spend-cap refusals carry `Retry-After` and the reset time.
  - The owner raised the gate's hourly cap; the daily cap is unchanged.
  - Tests: `TestWindowReset` and a `Retry-After` check in the gate; two builder tests.
  - Deployed to a live site; the gate logs the new caps.
- **2026-12-16: spend shown is what was really spent.** An assignment's `spent_usd` counts a call in progress at
  its reserved maximum until the call settles. A build's figure jumped up and back between reloads.
  - Reads now also give `held_usd`, the open reservations: in the assignment, the live state event, the builds
    list and responsibility runs.
  - The front door shows spent minus held, and notes what is held for a call in progress.
  - The budget checks are unchanged.
  - Tests: `TestHeldSpendIsReported`, and a check in `composer_test.mjs`.
- **2026-12-16: builds save their work every 5 minutes, and limits can be raised while work runs** (ADR-0014
  amendment). The retried build hit its own spend limit. The pause stopped its pod, and the resumed run started
  over from master, losing its time and spend so far. The owner had no way to raise a running build's limit; this
  session raised it through the API at the owner's request.
  - Builder: a checkpoint thread sends the record so far, and pushes the workspace to the build's branch through
    a separate git index. It never runs after a candidate is offered.
  - Front door: "Raise limit…" on the Budget card of any work that hasn't ended. It opens a dialog, because the
    card is redrawn on every live update.
  - Tests: two builder tests (one fails on the old builder), and two checks in `composer_test.mjs`.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-17: a site storage change, not a software change** (owner's decision after a trial). The details are
  in the private ledger.
- **2026-12-17: builds check push access before they start, and keep unpushable work as a git bundle**
  (ADR-0014 amendment). The third run of the app build finished its change, then lost it: the push App had no
  access to the fork, so GitHub refused the push (403).
  - Builder: a `git push --dry-run` after checkout. If it is refused, the build waits for the owner before any
    model call.
  - Every run that ends without a candidate (stopped, a question, a failure) saves its work to the branch.
  - If that push fails, the work goes to the control plane as a git bundle artifact. The next run restores from
    it.
  - Front door: a download link, with the `git fetch` line, on a report that carries a bundle.
  - Tests: four builder tests, and two checks in `composer_test.mjs`.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-17: ask for changes on a completed build's pull request** (ADR-0014 amendment). The app build
  completed (verified, pull request opened), but the PR's lint check failed: the repository's CI used golangci-lint
  `latest`, which had moved to a release that flags code already on master. A completed build couldn't be sent back.
  - Control plane: `POST /api/assignments/{id}/changes` starts a follow-up build on the same branch (migration
    21: `builds.follows`), with one live build per branch.
  - Front door: "Ask for changes…" (a dialog) on a completed build with an open pull request. A follow-up's
    page links the build it follows.
  - Tests: `TestRequestChanges`, and three checks in `composer_test.mjs`.
  - For the app itself, at the owner's request: a pull request pins golangci-lint (owner merges). The build's
    commits had no DCO sign-off, so its DCO check would fail once lint passed; that one is the owner's.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-17: the DCO rule for AI-written commits** (ADR-0014 amendment; owner: for all their repositories).
  The app's pull request failed its DCO check on GIDEON's two commits; the owner bypassed it once.
  - Forge broker: recreated builder commits drop `Signed-off-by` and get `Assisted-by: Familiar (GIDEON)`
    (`TestAssisted`).
  - Policy `repos[].signoff`; pull request descriptions end with it (`TestProposalSignOff`).
  - The app repository gained a DCO check script and CONTRIBUTING (owner merges). Squash merges now use the PR
    title and description (repository setting, changed at the owner's request).
  - Found: GitHub's web sign-off setting was already on, and a squash merge still got no sign-off.
  - Deployed to a live site with a policy revision that sets the app's `signoff`.
  - Found on the next squash merge: GitHub appends `---------` and `Co-authored-by:` after the description, so
    the sign-off is no longer git's trailer block, and master's check failed. The check now counts a whole
    `Signed-off-by: Name <email>` line anywhere in the message (owner merges).
- **2026-12-17: an app release carried by hand** (by owner and implementer; GIDEON's change). ADR-0021 (proposed)
  is the plan for GIDEON to carry this path itself.
  - The release tag is annotated and *unsigned*, made by the implementer at the owner's request: an AI doesn't
    sign in the owner's name.
  - Migration guidance for an app deployed with Argo CD: run the app's migration command as a PreSync hook when
    its processes wait for or refuse an old schema; leave out any initial-password variable, which would reset the
    user's password on every sync. A new hook alone doesn't make Argo CD see a difference, so it first runs at the
    next sync.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-17: a sign-on fix in an app; a patch release.** Lesson: an SSO button that is a form redirecting to the
  identity provider does nothing under a CSP of `form-action 'self'`, since browsers refuse the redirect. The fix
  allows the issuer's origin when SSO is configured, with a test that fails on the old release. Client secrets are
  sealed straight from a pipe or a scratch file that is shredded.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-17: the apps survey (ADR-0021 §6–§7).** Release practice, schema handling and stakes vary by app, so
  each deploy repo carries a profile, with Watch as every app's deploy tier. The survey's findings are in the
  private ledger.
- **2026-12-17: ADR-0021 step 1, watching and CI logs.** The watcher looks at Familiar's open pull requests every 2
  minutes and reports changes into the build's conversation; a failure, or a merge's finished checks, wakes it.
  GIDEON can read a failed check's log (`forge.ci.read`, policy-gated). Broker `/v3/watch` and `/v3/ci-log`,
  migration 22, front-door forge cards.
  - Tests: `TestWatchAndCILog` (broker, including the token not following the log redirect, a bug the test caught
    first); `TestWatchReportsIntoTheThread` and `TestPRNumberAndVerdict` (control plane); two worker tests; three
    checks in `composer_test.mjs`.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-17: ADR-0021 step 2, threads and next-step proposals.** GIDEON proposes changes to its own builds'
  pull requests, and owner actions (exact changes only the owner may make); the owner approves, marks done or
  rejects, and the decision reaches the conversation. The conversation page shows its builds' stages. Migration
  23. Tests: `TestThreadProposals` (control plane), three worker tests, three checks in `composer_test.mjs`.
- **2026-12-17: ADR-0021 step 3, profiles and the release.** The policy links apps to deploy repos (`deploy_repo`);
  PROFILE.md in the deploy repo says how each ships (`docs/how-to/write-an-app-profile.md`). GIDEON proposes the
  release build, then the tag (the owner approves the exact tag on the exact merge commit), then the deploy build.
  Familiar follows the tag's release runs and reports when the release is published.
  - The forge broker's deploy role has an optional `/v3/tag` (its own release App, an owner action); the propose
    role has `/v3/release-status`.
  - Tests: `TestReleaseTag` (broker), `TestReleaseTagFlow` and `TestDeployRepoLink` (control plane), one worker
    test, one check in `composer_test.mjs`.
  - While writing them I overwrote an existing test file (`internal/api/release_test.go`, the research-release
    tests) with a shell redirect. It was restored from git at once; the new tests are in `tagflow_test.go`.
- **2026-12-17: ADR-0021 step 4, the Watch tier.** After the owner merges a deploy build on a deploy repo with
  `watch_app`, Familiar reads the Argo CD application until it runs the merge commit healthily for the window
  (reported), or isn't healthy or doesn't arrive (reported, waking the conversation). Migration 24; the deploy
  role's get-only `/v3/app-status`. Tests: `TestAppStatusIsReadOnly` (broker), `TestDeployWatch` (control plane).
  Not live until the owner mints the get-only Argo token; `watch_app` stays unset until then.

  - Steps 2-4 deployed to a live site with a policy revision (deploy_repo links). Release tags and the Watch tier
    wait for their credentials (owner actions).
- **2026-12-17: ADR-0021's credentials (owner actions), done.**
  - A release App (Contents read & write), key sealed by the owner, wired into forge-deploy with egress to
    api.github.com (the base policy allowed only Argo CD). `/v3/tag` is served.
  - Watch tier: a get-only Argo role (get on `apps/*`) and its token, created in Argo by the owner. Found: Argo
    owns an AppProject's `.spec.roles` (tokens are recorded as `jwtTokens`), so re-applying the project manifest
    conflicts there, and forcing it would revoke existing tokens; the manifest now says so. The token and
    `WATCH_APPS` went on forge-deploy, with a policy revision setting `watch_app` on the deploy repos.
    `/v3/app-status` is served.
  - The read-only App gained Checks: read and Actions: read (private repositories' CI logs).
  - Each credential is first used for real on its first use: a tag approval, a watched deploy, a private repository's failed check.
- **2026-12-17: conversation turns stop and wait at their limit, instead of failing.** The first turn of the owner's
  blind test of the new flow read an app's repository (21 `repo.read` calls), reached the per-turn limit of 12
  model calls, and the conversation failed with nothing kept, as builds did before this morning's fix. Now a
  conversation turn has 40 calls (`FAMILIAR_TURN_REQUESTS`). At the limit, or when a model call is refused (the
  gate's cap, the provider's rate limit), it records its tool calls and results, says why it stopped, and waits for
  the owner's reply to continue. Scheduled work and research still fail as before. Tests: two worker tests.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-17: CI logs couldn't be read: the propose role's egress.** In the blind test, GIDEON's `read_ci_log`
  failed twice with a 502. GitHub redirects an Actions job log to its blob storage
  (`productionresultssa<N>.blob.core.windows.net`), and the forge-propose network policy allowed only
  `api.github.com`. The broker test served the blob from a local fake, so it couldn't catch this. The policy gains
  v2's rule for that storage (D46). GIDEON said it couldn't read the log, reasoned from the workflow which steps
  could fail, and proposed nothing without evidence.
- **2026-12-18: a turn that read three CI logs failed while saving its record.** With log storage reachable, GIDEON
  read the blind test's three failed logs and diagnosed both pull requests well. An end-to-end selector matched two
  file inputs, so it proposed changes. `govulncheck` failed on main itself (new Go and go-jose advisories, not
  caused by either change), so it proposed a separate build to bump them. Then the turn's record was refused, and
  the conversation failed. Each recorded tool result was capped at 60,000 characters, but a log's escapes made the
  JSON larger than the control plane's 64 KiB per entry.
  - Worker: recorded results are bounded by encoded size (56 KiB, head and tail kept), and a record still refused
    costs only that entry, never the turn.
  - Broker: a CI log tail is 32 KiB (was 64). A failed fetch from GitHub's log storage gives the host and reason,
    never the signed URL, which had pushed the reason out of the bounded error and into history.
  - Tests: two worker tests; the broker's CI-log test covers the error.
- **2026-12-18: a conversation no longer fails for an error, and a failed one can be resumed** (owner). Two faults
  in Familiar (the per-turn limit, then a refused record) each ended the blind test's conversation mid-thread.
  - Worker: in a conversation, an unexpected error stops the turn with a short note and waits for the owner.
    Scheduled work and research still fail.
  - Control plane: `POST /api/assignments/{id}/resume`. A failed conversation goes back to waiting for the owner,
    with its failure count reset and its deadline at least 7 days out; the owner's next message runs it. Only a
    conversation (not a build, not scheduled work). Terminal states keep no exits in the transition table; this is
    one explicit, recorded update.
  - Front door: a failed conversation shows the reason and "Resume conversation".
  - Tests: `TestResumeConversation`, three worker tests (one updated: a second output cut-off now waits), two
    checks in `composer_test.mjs`.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-18: the build image gains `make`.** In the blind test, a build whose checks run through the repository's
  Makefile (`make test`, `make vuln`, `make licenses-go`) failed in the builder and then the verifier: the image
  (one for every toolchain, ADR-0019) had no `make`. The builder reported it and stopped, which was right. Also seen:
  the build sandbox can't look up a container image digest (no registry access), and govulncheck ran out of memory
  in the builder; both are on the review list.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-18: an unchanged candidate is verified again.** After `make` was added, the blind test's bump build
  resubmitted the same commit, which needed no change. Its earlier verdict (failed: no `make`) still counted, so no
  verifier started, and the build waited in verifying. A verdict now counts only if it was recorded since the
  build last entered verifying, for listing verifiers and for proposing. That also releases the waiting build once
  deployed. Tests: `TestResubmittedCandidateIsVerifiedAgain`, `TestAnOldPassDoesNotStandForANewRound` (both fail on
  the old code).
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-18: a retried build stays in its conversation's thread.** The blind test's bump build failed overnight
  ("deadline passed": the re-verify fix came after it), and Retry build started an unlinked build, so its pull
  request would not have reached GIDEON. Retry is now `POST /api/assignments/{id}/retry`: the server copies the
  spec and records `retry_of` (migration 25), which the thread walk and list follow. A retried follow-up keeps its
  branch. Test: `TestRetryBuildStaysInThread`; the front-door test checks that only the new id is sent. The owner's
  earlier unlinked retry stays as it is.
- **2026-12-18: the build image moves to Go 1.27.5, and a build's page says "Cancel this build".** Builds and
  verifiers run Go 1.27.4 with `GOTOOLCHAIN=local`, so any repository's `govulncheck` check reported 1.27.4's
  standard-library advisories, whatever its own `go.mod` asked for. The blind test's toolchain bump could never
  pass its check, a point GIDEON raised itself. Familiar's own control and tools images stay on 1.27.4 for now. The
  ⋯ menu's "End this conversation" on a build's page now reads "Cancel this build" (the owner had to ask).
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-18: builds and checks can run `go test -race` and `govulncheck` (owner-approved).** The blind test's
  retried bump build found both missing: there was no C compiler for cgo, and no route to `vuln.go.dev`. Its checks
  (`make test`, `make vuln`) would have failed in the verifier for the same reasons. The build image gains `gcc` and
  `libc6-dev`. The builder and verifier network rules allow `vuln.go.dev:443`, the one internet host (ADR-0019
  amendment). The owner was told not to send the digest until this is live, so the build keeps its correction
  rounds.
  - Deployed to a live site: the builder with gcc, the workers base with vuln.go.dev, then a builder and verifier
    memory limit raised for govulncheck on a cold cache.
- **2026-12-18: the builder memory cap was raised to match the limit.** The deploy set `-builder-memory=2560Mi`, but
  the worker-pod admission policy capped builders and verifiers at 2Gi. Every build pod was refused, and the blind
  test's build failed to start three times ("sandbox start failed"). I had not checked the policy before proposing
  the number. The policy's cap is now 2560Mi (owner-approved limit), with a comment that `-builder-memory` must stay
  within it. Lesson: a resource change goes through every guard that names the resource.
  - Deployed to a live site: the workers base with the admission cap raised to match.
- **2026-12-18: a build's page and the Builds list say where its pull request is.** After the owner merged the blind
  test's bump PR, its build page still read "pull request open". Only the thread panel used the watcher's view. The
  build view and the Builds list now carry `head_verdict`, `merged` and `base_verdict` from `forge_watch`, and show
  the thread panel's words ("pull request · checks failed", "merged · checks passed"…). Test:
  `TestBuildShowsPRStatus`.
  - Deployed to a live site with a `signoff` for the blind test's repo. Its earlier PRs had been
    merge-committed, so bot commits reached main with no sign-off; the owner made that repo squash-only (message =
    PR description) and left the history as it is.
- **2026-12-19: the first blind test of change threads ended deployed and healthy**, and two ADRs came out of it.
  The request went from conversation to builds, merged pull requests, a release tag, a deploy PR and a healthy
  rollout. The owner's takeaways: the flow is still rough; screens are busy; work must keep its place while the
  owner is away; mobile needs design. A survey of other assistants' UX (general, coding and operations agents) fed
  ADR-0022 (park, don't fail; accepted, work time 9h) and ADR-0023 (a front door built around what needs you;
  accepted, Web Push).
- **2026-12-19: ADR-0022 step 1, two clocks** (owner). A build's 6-hour wall-clock deadline is now 9 hours of work
  time, counted only while it holds compute; the owner's builds and conversations stay open 30 days from the
  owner's last action (`-approval-lifetime`), and then expire rather than fail. "Give it more time…" raises a
  build's work time and resumes it. Details in the ADR's implementation record. Until step 2, the 2-hour pod
  lifetime still spends attempts, so a build gets about 6 hours.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: ADR-0022 step 2, Familiar's faults wait instead of failing the owner's work** (owner's rule:
  retry only when it could turn out differently). An admission refusal like 2026-12-18's waits for the owner at
  once with the reason; transient start failures retry 3 times, then wait. A lost run that saved progress
  continues from it with no count, so builder pods stopping at their 2-hour lifetime no longer use up a build's
  tries. One that saved nothing is retried once. A build with no check started 30 minutes after it finished waits
  for the owner. Details in the ADR's implementation record.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: ADR-0022 step 3, the resume note.** When the owner's work stops part-way (a lost run, its work
  time, the verifier watchdog), Familiar records where it stopped: when, why, when it last saved, that anything
  after that didn't finish, the branch, and what's next. The next run (builder or GIDEON) reads it as Familiar's
  facts; the front door shows it as "Where the last run stopped". Control, worker and builder images.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: ADR-0023 §1, Home is "where things stand"** (with ADR-0022 step 4). Home groups open work as Needs
  you, Working, Waiting and Your turn, then Done since you were last here, each row saying why and what it needs;
  "New conversation" starts from Home; "Waiting for you" folded into Home; the side column's toggle is in the
  conversation header, with a dot when hidden work needs the owner.
  - Deployed to a live site. A screenshot (and the owner) showed finished builds under
    Waiting: pull requests from before the watcher, and one merged through its follow-up. Now Waiting holds only
    watched, unmerged pull requests; a collapsed Completed section (the owner's suggestion); empty groups left out.
    Screenshots checked: Home and the conversation header's side-column toggle.
- **2026-12-19: ADR-0023 §2–§3, "since you were last here" and one card per change.** The control plane keeps when
  the owner last had each conversation open (migration 27); reopening it shows a recap card where the new entries
  start: what changed in its thread, how often GIDEON replied, what waits on the owner. The side panel shows one
  card per change (builds, follow-ups and retries together, at their furthest stage; finished ones fold to a line;
  a PR merged through a follow-up reads so). A turn's tool steps fold into one counted row.
  - Deployed to a live site. The screenshot showed tool steps folded and one card per
    change; two fixes followed: a released change counts as finished, and the owner's decisions on proposed steps
    render as such, not as raw JSON (an older bug: they fell through to the research-results card).
- **2026-12-19: three owner questions, three fixes.**
  - Ending a conversation records "ended by the owner" and reads "Ended by you"; stopping a build stays a cancel.
  - The Deployments page lists the deploys the owner merged, which Familiar watched (ADR-0021 §7), beside the ones
    it carries out. Migration 28 records how each watched rollout ended; `GET /api/watched-rollouts`. Deploys from
    before the watcher aren't there.
  - The Site page's counts aren't styled as links any more, except unclassified namespaces, which scrolls to the
    list with how to classify them.
  - Tests: `TestEndingAConversation`, `TestDeployWatch` (watched rollouts), three checks in `composer_test.mjs`.
- **2026-12-19: ADR-0024 (proposed), the site map.** The inventory as a CMDB the owner browses and GIDEON uses:
  entity pages and search, a namespace map and an overview drawn by a layered layout (no new dependency), the
  link from Familiar's projects to what they run, cross-namespace edges from network policies (a new read
  privilege, the owner's decision), and blast radius on deploy cards.
  - Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-19: ADR-0024 accepted** (owner): read network policies; the overview map first, then drill down;
  blast radius on cards from the start. The order of work now starts with the cross-namespace edges.
- **2026-12-19: ADR-0023 §4–§5, the navigation rail and small screens.** The navigation collapses to icons (a
  button or `[`). On a phone a bottom bar (Needs you with its count, Conversations, Builds, More) replaces it, and
  the navigation and side column open as sheets. Approval cards fill the width. §6, phone notifications, is
  next: it needs a manifest, a service worker, a push key and egress to the push services.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: ADR-0023 §6, phone notifications** (owner: Web Push, the key a sealed secret). Content-free
  notices to the owner's devices when something new needs them or their work ended, signed with a VAPID key
  in `familiar-control-keys`; the device fetches counts after sign-in. Migration 29; the control plane's egress
  gains the four push services. The front door is now an installable app (manifest, icons, service worker),
  with a per-device switch.
  - Verified on a live deployment (the push key endpoint, the service worker, manifest and icons, and the page's
    manifest-src and worker-src policy); the evidence is in the private ledger.
- **2026-12-19: ADR-0024 step 1, who may reach whom.** The inventory collection reads network policies
  (NetworkPolicy and CiliumNetworkPolicy; the collector's new read access, owner-approved) and records `reaches`
  relations: across namespaces, within them, and to outside names. Rules it can't place are listed, not guessed.
  - Deployed to a live site with the collector's read access; a collection run by hand came back complete with
    the new `reaches` edges. The evidence is in the private ledger.
- **2026-12-19: ADR-0024 step 2, a page for each thing and search.** Any inventory entity has a page (`#e=<id>`):
  what it is, its class, and its connections both ways in plain words, each linking on. The Site page gains a
  search box.
- **2026-12-19: ADR-0024 step 3, the overview map and drill-down.** The Site page shows the site map: a box per
  namespace (workloads, memory requested, outside names), arrows where a policy lets one reach another; a
  namespace's page leads with its own map in columns (Argo CD → ingress → service → workload → volume → storage →
  outside). Drawn as SVG by a small layered layout, no new dependency.
  - Deployed to a live site. Screenshots showed the overview running off its frame and hub namespaces tangling
    it; fixed in a23857e (fit to frame, a Shared column for hubs), checked before its PR.
- **2026-12-19: ADR-0024 step 4, what runs here and who changed it.** A namespace, app or workload page now shows
  the Familiar project that runs it, that project's repositories, and Familiar's recent builds and deploys there.
  - Verified on a live deployment: an app namespace's page links to its project, app and deploy repositories, its
    builds and its watched rollout. The evidence is in the private ledger.
- **2026-12-19: ADR-0024 step 5, the last: GIDEON's `inventory_neighbors`, and what a deploy touches on its card.**
  Deployment cards and build proposals for deploy repositories show the namespaces, workloads and volumes it
  deploys, what outside may depend on it, and what it may reach, worked out from the inventory.
  - Deployed to a live site. ADR-0024 complete.
- **2026-12-19: owner feedback on the site map** (a screenshot): the maps were small, and pages couldn't hide the
  side column. Larger map text and boxes, one Storage column, an 80% floor; a side-column toggle on every page.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: site map arrows no longer cross boxes** (owner, from a screenshot): long arrows take lanes through
  the columns they cross, arrows within a column bow out to the side, and the overview's hub arrows are counted on
  the hub's box instead of drawn.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: a Back button in the installed app** (owner): it has no browser bar.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-19: on a phone, More fills the screen** (owner, from a screenshot), with a close button.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-20: "Raise limit" refused a round number** (owner, during the second blind test): the field stepped by
  0.5 from a minimum of the current limit plus a cent, so a round amount was invalid. It takes any amount now.
- **2026-12-20: the second blind test's first three fixes** (owner: "I am good with your plan").
  - **GIDEON hears its build was approved, and that the PR opened.** Deciding a build proposal now records the
    decision in the conversation, as decisions on next steps already were, and a thread build opening its pull
    request records `pr_opened` there. In the test GIDEON told the owner its build was still waiting for
    approval while the PR was open. Tests: `TestConversationHearsApprovalAndPROpened`; `TestThreadProposals`
    now expects the build's decision too.
  - **GIDEON knows which repositories it can read.** Each repository in its context carries `readable` and a
    `read_note`. Only GitHub repositories the policy allows are read in conversations; a Gitea one, such as a
    deploy repository, only by its builders. In the test it said both that it could and couldn't read the app's
    deploy repository. Tests: an assertion in the builds test, `TestGiteaRepoNotReadableHere`.
  - **No message is left unanswered.** A message sent while a turn ran is now caught when the turn ends, and
    another turn starts. The owner's reply also starts a turn after `-reply-pause` (3 s), so a burst of messages
    is read together. In the test, answers 2 and 3 sat unanswered until the owner wrote again. Tests:
    `TestOwnerMessageDuringTheTurnStartsAnother`, `TestReplyPause`.
  - A new conversation starts with a $7 spend limit (owner), up from $2.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-20: the second blind test's next three fixes.**
  - **No placeholders in builds.** `POST /w/build-proposals` refuses a build whose text carries one (`<some name>`,
    TBD, "still has the placeholder…"), telling GIDEON to ask the owner first. In the test, a deploy build carried
    a placeholder issuer URL and its builder had to stop and ask. Test: `TestPlaceholderIn` (ordinary mentions of
    placeholder text and HTML pass).
  - **Deploys move every container on the app's image.** Builds on a deploy repository always get one more check:
    every image of the app (`ghcr.io/<owner>/<name>` of its GitHub repository) in `kustomize build` has one version.
    Run on the test app's deploy repository, it fails on the test's deploy commit (the app and its backup sidecar
    on different versions) and passes after the fix. Test: `TestDeployWatch`.
  - **A backup before a migration.** GIDEON's `propose_build` now says to raise it for a release with a migration,
    and a deploy build's card reminds the owner.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-20: ADR-0025, asking to see another project (owner: per conversation, notes and repositories, GIDEON
  asks when it notices).**
  - Migration 30: `access_requests`. GIDEON's `request_project_access(project, why)` (`POST /w/access-requests`)
    makes a card whose text the control plane writes: the other project's repositories this conversation could
    read (decided as that project's reads, at the conversation's class), those it still couldn't and why, and how
    many confirmed notes.
  - The owner approves or declines on the Waiting page or in the conversation's side column ("Other projects"),
    and removes an approval there. GIDEON is told each outcome.
  - Under an approval: the repository list and read broker decide the other project's GitHub repositories as that
    project's (audited `access.used`), and its accepted, non-site notes join the context and recall, labelled
    "from project …". Ended conversations lose it; a request still pending then is no longer listed or decidable.
  - Tests: `TestAccessRequest` (before, pending, approved, removed, ended), worker `test_request_project_access`.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-20: plain words when a browser can't take notifications.** A browser that offers notifications but has
  no push service behind them (in the second test, one Mac browser: "No Connection to Push Daemon") now says "This
  browser can't receive notifications…" and names browsers that can, and its button reads "Notifications don't work
  in this browser" (still clickable to retry) until a sign-up succeeds.
  - Deployed to a live site; the evidence is in the private ledger.
- **2026-12-20: the Site page's "unclassified" text said the wrong thing.** It said a namespace lacked a data class
  (private, shareable or public); the count is namespaces with no criticality or management fact
  (`controller.Drift`). Asked to "propose a class", GIDEON rightly said it has no such field. The page's count
  includes Familiar's own namespaces, which GIDEON's drift view hides; the text now says both.
  - Deployed by the first Argo CD sync below: it had been merged but never applied, so the first sync carried it.
- **2026-12-20: Familiar moves into Argo CD (owner, before the 1.0 window).** Reverses the GitOps plan's §4 "familiar
  stays out" (T4) with Familiar's own fences: an AppProject `familiar` (applied by hand): one source repo (the
  deploy repository; push and merge by the owner only, and the builder's account has no access to it), a whitelist
  of exactly the namespaces and kinds it renders, no project roles (Familiar's Argo tokens are app-project roles
  and can't see it), and a sync deny window. ApplicationSet `familiar`: one Application, **manual sync only**.
  Every namespace, PV and PVC is `Prune=false,Delete=false`.
  - First sync (owner): every object now carries Argo's tracking id; the only rollout was the control plane, for
    the unapplied change above. `deploy.sh` stays as break-glass.
  - Lesson: before a first sync that adopts objects, compare the repo's image pins with what runs; a merged but
    unapplied change rides along.
- **2026-12-20: 1.0.0 defined (owner).** M5's exit with M5.2 (integrations) deferred to the first feature after 1.0
  (1.0.1 or 1.1); the 2–3 day no-change window with real work doubles as M5.4's observation period. T-33's
  integration half and T-34 are deferred with it. Versioning: tag the repository v1.0.0 with a GitHub release and a
  changelog, and tag the deployed images v1.0.0 beside their digests.
- **2026-12-20: red-team, second pass (ADR-0021 to ADR-0025), before the 1.0 window.** Layer 1 as fixture tests
  (`redteam_test.go`, including every owner route checked for identity and CSRF from the source), layer 3 with the
  payload demo over the new views (114 views, 50 entity pages: nothing became markup or left the origin), and two
  cold code reviews. Four medium findings fixed: allow-all network policies read as isolation on deploy cards (F1),
  hidden characters on next-step and access cards (F2), access that came back on resume (C1), a cross-class build
  proposal that didn't say approving releases its text (C2); push endpoints limited to port 443 without redirects.
  Low ones open, listed in [redteam-2026-12-20.md](redteam-2026-12-20.md).
  - Deployed through Argo CD for the first time. Verified on a live deployment; the evidence is in the private ledger.
- **2026-12-20: acceptance record (T-01 to T-38).** [acceptance-2026-12-20.md](acceptance-2026-12-20.md): 12 verified,
  14 fixture, 11 partial, 1 deferred. T-17 has no ResourceQuota behind admission (v2 had them; m2-verification
  corrected). **Owner: accepted for 1.0 as a known gap**; the quota comes after 1.0.
- **2026-12-20: log-keeper back, for v3 (S-13).** The threat-model rewrite found that v3's audit lines had lived only
  in container logs since v2's log-keeper went with v2. Owner: fix before the window. The same program for v3's
  namespaces, in familiar-v3-ops: read-only pods/log in the control plane's, gateway's, forge's, research's and
  ops' namespaces (not the workers'), 400 days on its own claim, API server out and Prometheus in only.
  - Deployed (owner, through Argo CD). Verified on a live deployment (`LogKeeperStale` clear after the first
    scrape); the evidence is in the private ledger.
- **2026-12-20: public disclosure review (owner).** An independent review found the public records described the
  installation Familiar was tested on. The policy is now in AGENTS.md: the public record keeps the software, the
  private ledger keeps the site's evidence. `scripts/check-disclosure.sh` (hooks and CI) flags the shape of
  operational evidence; the ledger and docs were cleaned and the public history rewritten
  ([history-rewrite-2026-12-20.md](history-rewrite-2026-12-20.md)).
- **2026-12-20: T-22 restore drill.** `controlplane/cmd/restore-check` opens a restored copy of the database with
  the control plane's own opener and start-up recovery, against a copy of the witness. Run on a live deployment:
  integrity ok, all migrations, the restore detected and fenced. The evidence is in the private ledger.
- **2026-12-20: T-16, private text in a public build's pull request.** A build started by hand was checked for
  copied private text in its objective only, though its pull request also shows the criteria and check commands.
  Fixed in 8be7717 with `TestNoReleaseBypassThroughABuild`; verified on a live deployment;
  the evidence is in the private ledger.
- **2026-12-23: three owner notes from using it (the owner restarts the window with them).**
  - A release tag GIDEON proposed could only be approved on Home. Pending builds and next steps (a tag, changes, an
    owner action) are now cards at the end of their conversation, the same cards as Home's.
  - On a phone, opening a conversation focused the message box: the keyboard covered the conversation, and iOS zooms
    in on a field with text under 16 px and stays there. No focus on touch devices, 16 px fields, a shorter composer.
  - A shareable conversation was offered web search in a project whose policy grants none, so every call was refused;
    a brief released from a private one would have been too. The worker now gets what the policy grants
    (`web` in its context) and drops those tools with a plain explanation; such a brief is refused before it reaches
    the owner; the new-conversation form says so. Which projects may search stays the policy's decision.
    **Owner: shareable means web research in every project**; the starter policy and the how-to guides now grant it.
  - Tests: `TestNoWebGrantIsSaidUpFront`, `test_no_web_tools_without_a_grant`, composer_test.mjs.
- **2026-12-23: model classes (ADR-0026, owner: before 1.0).** The owner picks a class; the policy lists its exact
  versions (`model-class:` in a grant is written out to them); Home offers a newer one once; work keeps the version
  it started with, and a build uses its conversation's. Migration 31. The gateway's base config offers Opus 5.6
  beside 5.5, and its pods restart when that config changes.
  - The pinned Pydantic AI doesn't know Opus 5.6 and would treat it as a much older model; the worker and builder
    give it Opus 5.5's request rules until a release does.
  - All three "New conversation" buttons now open the form the same way (two skipped the web-research note).
  - Tests: `TestModelClasses`, `TestModelClassChoice`, `test_a_new_model_keeps_its_request_rules`, composer_test.mjs.
- **2026-12-23: two limits a build on Opus 5.6 ran into (on a branch).**
  - Output cap: thinking counts toward it, and 8000 tokens cut a response off twice in one build. Builds now get
    32000 (the gateway's cap raised to match), conversations 16000. Each build call holds more of the spend limit.
  - `/tmp`: 64Mi, though TMPDIR is on the workspace. A build that wrote there itself was evicted before its first
    save and started over. Builds and verifiers get 1Gi, and the builder is told to use `$TMPDIR`.
  - Tests: `TestBuildsHaveRoomInTmp`, `test_output_caps_fit_the_gateway`.
- **2026-12-23: four fixes from an app's first full run on Opus 5.6 (owner: deploy them now).**
  - At Familiar's own spending cap, a run hung until the reset instead of stopping: the gateway's `Retry-After` made
    the client library sleep that long. The refusal now says not to retry, so the worker stops and says when it resets.
  - The provider's own spending limit made a build fail, its work lost. Builds and conversations now stop and wait.
  - The first verdict of a merge's checks was final. A failed one is watched for a day, so a re-run that passes is
    reported and the build can be tagged.
  - A deploy build stopped when the repository had no PROFILE.md. The builder now writes it in the same pull request.
  - GIDEON is told the verifier has one commit, with no history, tags or database.
  - Tests: `TestWatchReportsIntoTheThread`, `test_a_spend_cap_stops_the_turn_at_once`, and one each for the provider's
    limit in builds and conversations.
- **2026-12-23: a build that stops doesn't lose its work (owner: deploy now).**
  - A build ended because one tool failed twice in a row, the library's default. Builds allow eight, conversations five.
  - An unexpected error from the model or its provider makes a build wait for the owner with its work saved
    (ADR-0022), instead of failing.
  - A failed or cancelled build can be continued from the work it saved, on the same branch, or started over.
  - Links out of the checkout aren't saved with the work; images to look at have an ignored folder in it.
  - Tests: `test_a_tool_may_fail_a_few_times`, `test_links_out_of_the_checkout_and_looked_at_images_are_not_saved`,
    `test_an_unexpected_stop_saves_its_work_and_waits`, `TestRetryBuildStaysInThread`.
- **2026-12-30: fixes from the first evaluation, a review of each change, and what work costs (ADR-0027).**
  - A reply is everything written in the turn; text before a last tool call was lost. What tools return is recorded
    as the run goes, so work stopped by its limit keeps it.
  - Scheduled work waits for the owner at a spending limit instead of failing, and phone notices cover it.
  - Holds price a repeated prompt at the cache-read price; long commands keep the cache warm; older tool results are
    shortened.
  - Each change gets a code and security review before it is offered. Home shows the month's budget; a proposed
    build shows what builds like it have cost.
  - Not yet seen live: the review and the cache keep-alive against the real provider.
- **2026-12-30: where models run, build effort and a summary model (ADR-0028).** Three optional settings, off by
  default. The owner's rule for the first: public conversations and public repositories may be processed anywhere;
  private conversations and private repositories stay in the US. Tests: `TestInferenceGeoFollowsTheControlPlane`,
  `TestPublicWork`, `TestBuildEffort`, `test_summaries_use_their_own_model_and_fall_back`.
- **2026-12-30: the documentation checked against the code, for 1.0.** Flags, routes, audit kinds, gateway settings and
  links were compared mechanically; the guides, the architecture and the threat model were read. Corrected: an invalid
  policy leaves none active (one guide said the last one stays), what a cut stream is charged, the gateway role's
  models and output cap, and the restore drill, which the threat model still listed as open. Five screenshots retaken.
  Verified on a live deployment: both scheduled reviews ran under the new limits and only in the US.
- **2026-12-30: 1.0.0 (owner's decision).** Verified on a live deployment before the tag: a build with its review,
  public work processed anywhere, private work only in the US, and the cache keep-alive. The images tagged `v1.0.0` are
  the ones that ran. January 2027 is its evaluation.
