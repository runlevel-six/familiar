# M0.1 baseline: v2 as built, and what v3 can reuse

Snapshot 2026-12-12, branch `v3` at 2213e57 (= main). Generic; site numbers are in the private
record `baseline-2026-12-12.md`. Invariant coverage is in [../threat-model.md](../../threat-model.md).

## Baseline build and tests (T-01)

| Check | Result |
|---|---|
| Go toolchain | go 1.27.3; workspace `go.work` with `tools`, `model-gate`, `frontdoor` |
| `go vet ./...` (3 modules) | clean |
| `go test -count=1 ./...` tools | 33 packages ok |
| model-gate | ok (20 tests) |
| frontdoor | **failed** `TestShippedProfiles` on a macOS `.DS_Store` in `frontdoor/profiles/`; fixed (skip non-directories); now ok |
| Python unit tests (argus 13, log-keeper 9, memory-auditor 7, memory-pending 8) | ok |
| `scripts/check-private.sh --all` | clean |
| CI | none in the repository; image builds run tests in their test stage |
| Cluster tests (`deploy/v2/tests/*`) | manual; not re-run in M0 (need admin kubeconfig approval) |

## Deployed components (v2)

Namespaces: `familiar-system` (control services), `familiar-agents` (Hermes, Kata), `familiar-tools`
(MCP brokers), `familiar-host` (host-read, hostPID), `familiar-sessions` (per-session Kata pods),
`familiar-build` (builder Jobs, Kata). All restricted PSA except familiar-host. Default-deny Cilium
everywhere; DNS by exact name.

| Component | What it is | v3 role | Reuse verdict |
|---|---|---|---|
| model-gate | Go stdlib reverse proxy: keys, per-role ports, model/beta allowlists, max_tokens clamp, server-tool refusal, strict JSON, USD budgets | `ModelGateway` | **Reuse**; add spend reservation + per-role concurrency (S-11/T-10) and a destination/data-class input (S-16) — E-06 |
| `tools/internal/mcp` | stdlib MCP server (both protocol eras), Authenticate hook, per-call audit ID, redaction, size/time/rate limits | broker transport | **Reuse**; make rate limiting per principal |
| `tools/internal/{worktoken,webtoken,buildtoken,designtoken}` | HMAC capability tokens with domain separators | execution identity | **Reuse pattern**; unify into one execution-token format carrying assignment/execution IDs, audience, max lifetime, revocation list |
| work-repo | Gitea broker for work items: path tables per profile, session branches, gates as PRs | artifact store + forge write (private) | Reuse code; profile tables become policy inputs |
| web-read / web-search | Public fetch with SSRF suite and owner site approvals; SearXNG search with denylist and per-session limits | Research adapters | **Reuse**; the strongest existing T-05/T-08 assets |
| repo-read | Allowlisted GitHub mirror, records private reads | Source read broker | Reuse; add caller authentication |
| drafts | Design drafts + owner publish with denylist and private-read confirm | Release path (S-08) | Reuse as the seed of a release object |
| forge-broker + dispatcher + builder image | Fork-based builder: per-step token, single-ref pushes, owner label approval, Kata Jobs | Builder template / Forge broker | Reuse; add admission policy for build Jobs; bind approval to digest (M3) |
| cluster-read, metrics-query, ceph-health, cert-probe, host-read, vuln-read | Read brokers with allowlists, familiar namespaces hidden | `InventoryCollector` / investigation reads | **Reuse** for M2; add caller auth and query-cost limits on range queries |
| propose-change | GIDEON's Gitea PR path with path/kind policy | GitOps broker (proposal) | Reuse/merge into the GitOps broker |
| session service (sanctum) | Owner web UI: Authelia, CSRF/Origin, CSP, inert Markdown, SSE replay, approvals, merge at head, Promote, images | Owner UI/API | **Evolve** (E-08): replace per-session phase picker with conversation + assignments; approvals become control-plane objects |
| supervisor | ACP supervisor around Goose: recovery, deny-on-timeout, strip allow_always, profile tamper check, no fs/terminal | `RuntimeAdapter` for an ACP engine | Reuse if E-01 keeps an ACP engine |
| Goose (engine) | session agent | reasoning runtime | E-01 decides |
| Hermes (GIDEON watch officer) + memory-auditor + ARGUS + feed-reader | Matrix-facing watch agent, memory audit, advisory digest | Responsibilities (M4) | Keep running until v3 replaces each duty (migration rule); retire after its replacement passes |
| log-keeper | Archives broker logs (400 days) | Protected audit sink | Reuse; extend coverage (S-13) |
| VAPs `familiar-session-pods/-volumes` | Pinned pod shape for session pods | Template enforcement | **Reuse pattern**; extend to build Jobs and v3 workers |

## Data paths and persistence

All state is files: sanctum sessions (`meta.json`, `events.jsonl`, images) on a PVC, 90-day retention,
deliberately not backed up; supervisor event log on each session PVC; model-gate budget state file;
web-read approvals file; drafts; Hermes memory on its PVC (audited to git). Work items and decisions
are in private Gitea repositories (merge = owner endorsement). No database.

## Identity and network

No agent holds a model key, forge credential or Kubernetes token, except Hermes's Matrix login.
Model-gate identifies the caller by listener port, guaranteed by Cilium ingress rules. Brokers either
verify an HMAC token or rely on network policy alone (see threat model S-02).

## Migration constraints

- Node memory is request-bound (private record): any new resident service must be paid for, and v3 must
  not run alongside v2 beyond measured capacity. Kata adds a fixed per-pod overhead.
- Owner gates on every cluster change (admin kubeconfig per approval); no deploy during a build or the
  nightly backup window (site runbook).
- Every deploy repository is merged by the owner (v2 D62); Argo CD prune only by the owner (v2 D53).
- `tools` module has zero third-party dependencies (v2 threat T8); see progress OD-2.
- Public/private split: site details only in `local/`; denylist hook on commits.
