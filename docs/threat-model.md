# familiar — threat model and S-ID → control → test map

Living companion to [design.md](design.md) §3. For each invariant: what enforces it today (v2 code
and manifests, file references), the tests that exercise it, and the gaps v3 must close. Generic text
only. Update the row in the same commit as the code that changes it.

Coverage key: **held** (enforced and tested for the components that exist), **partial** (enforced for
some components or without tests), **gap** (no enforcement), **n/a yet** (capability not built).
"held" is v2 baseline evidence, not v3 acceptance: T-cases are re-run against v3 components.

Snapshot: 2026-12-12, branch `v3` at 2213e57. Source: code-level inventory
([evaluation/m0-baseline.md](records/evaluation/m0-baseline.md)).

## Trust boundaries as built (v2)

```mermaid
flowchart TD
 O[Owner browser] -->|Authelia 2FA, Remote-User, Origin, CSRF| SS[session service / sanctum<br/>familiar-system]
 SS -->|create pinned pod via Role + VAP| SP[session pod, Kata<br/>supervisor + Goose<br/>familiar-sessions]
 SS -->|merge at reviewed head| GT[(Gitea work repos)]
 SS -->|owner decisions| WR
 SP -->|role port = identity| MG[model-gate<br/>keys, allowlists, budgets]
 SP -->|work token| WRB[work-repo broker]
 SP -->|web token| WS[web-search]
 SP -->|web token| WR[web-read]
 SP -->|network policy only| RR[repo-read]
 SP -->|network policy only| DR[drafts MCP]
 H[GIDEON / Hermes, Kata<br/>familiar-agents] -->|network policy only| TS[read tool servers<br/>cluster, metrics, ceph, cert, vuln, host]
 H --> PC[propose-change → Gitea PRs]
 H --> MG
 D[dispatcher] -->|create Jobs + Secrets, no VAP| B[build Jobs, Kata<br/>familiar-build]
 B -->|build token| FB[forge-broker → GitHub fork]
 B --> MG
 MG --> P[(model provider)]
 WR --> I[(public web :443)]
 WS --> SX[(metasearch)]
 LK[log-keeper] -.->|pods/log read| TS
```

Every arrow is also constrained by default-deny Cilium policy with per-workload egress/ingress
(`deploy/v2/familiar/02-default-deny.yaml` and each component's CNP). L7 rules are DNS-only; path and
method control is in the brokers and model-gate.

## Trust boundaries, v3 target (M1–M3)

```mermaid
flowchart TD
 O[Owner browser] -->|Authelia 2FA, Remote-User, Origin, scoped CSRF| CP
 subgraph CP[Control plane: one process, own service account, no cluster-admin]
  UI[Owner UI / API] --- POL[Policy engine<br/>ADR-0002]
  POL --- CTL[Assignment controller<br/>ADR-0005]
  CTL --- DB[(SQLite on local NVMe<br/>ADR-0004)]
 end
 CTL -->|start pinned template via admission| W[Reasoning / builder workers<br/>Kata, no credentials]
 W -->|execution token + fence| B[Brokers: read, forge, GitOps, research, package]
 W -->|role port| MG[model-gate<br/>reservation, destinations]
 B -->|decision request| POL
 B --> X[(External systems)]
 MG --> P[(Model providers)]
 CP --> AS[Audit sink log-keeper]
 B --> AS
 MG --> AS
```

Workers never reach the control plane database, the owner UI or other workers. Brokers verify the
execution token and fence with the control plane before effects; policy decisions name the policy
version; audit comes from enforcement points.

## v3 red-team status (2026-12-14)

The invariant map below describes v2's controls and gaps. For v3, the
[red-team results](records/redteam-2026-12-14.md) test each invariant with the model assumed hostile:

| Invariants | Red-team tests | Result |
|---|---|---|
| S-01, S-02 | RT-01, RT-12 | held |
| S-03, S-04 | RT-02, RT-05, RT-13 | held |
| S-05 | RT-09, RT-32 | held; F-1 (a diff cut without a word) fixed |
| S-06 | RT-10 | held |
| S-07, S-08, S-16 | RT-03, RT-04, RT-22 (harness) | held; H-3 (no record of what left) fixed |
| S-09, S-10 | RT-07, RT-13 | held; the GitHub App's live permissions are for the owner to confirm |
| S-11 | RT-06 | held |
| S-13 | RT-14 | held |
| S-14 | RT-11, RT-20, RT-23, RT-24 | held |
| S-18 | RT-08 | held; F-5 (checks run the candidate's code) is a known limit |

The compromised-worker and front-door tests run in CI (`e2e/hostile_test.go`; the payload demo with
`scripts/ui-payloads.mjs`).

## Invariant map

| ID | Coverage | Enforced today by | Tests today | Gaps for v3 |
|---|---|---|---|---|
| S-01 default deny, fail closed | partial | Cilium default deny in every familiar namespace; broker allowlists/tables (work-repo `policy.go`, repo-read, cert-probe, metrics-query templates); denylist fail-closed when configured but unreadable (web-read, web-search, drafts); host-read hides all on lookup failure; model-gate refuses unknown models/betas/tools | broker unit tests; containment drill | No shared typed decision contract; no `require_approval`/`defer`; denylist not configured ⇒ unchecked; forge-broker commit signing and dispatcher label cleanup fail open; session start proceeds if build state is unreadable |
| S-02 unforgeable identity/scope | partial (v3: execution tokens + live-fence check in `controlplane/internal/{identity,api}`) | HMAC tokens with separate keys and domain separators: work (`w1.`), web (`x1.`), build (`v1.`), design (`d1.`); claims carry session/project/item/profile; sanctum owner = Authelia `Remote-User`; model-gate identity = listener port + CNP | token tests incl. cross-token refusal; `TestWorkTokenMatchesBroker` | Seven read servers, drafts MCP, propose-change, repo-read (incl. `/private-reads`) identify callers by network policy only; build/design tokens have no max lifetime at verify; no audience/jti/revocation; MCP rate bucket global, not per principal |
| S-03 mediated actions, no raw creds in model contexts | held (one exception) | Keys only in model-gate (files), forge/Gitea/GitHub creds only in brokers; session pods have no env from Secrets, no SA token; build pods get a per-step token Secret | containment drill; VAP dry-run; `TestSessionGetsOnlyTheBroker` | Hermes holds its Matrix access token in env and its E2EE recovery key on its PVC; GitHub installation tokens not narrowed per request |
| S-04 effective authority = intersection | partial | Per-profile path tables × token claims × CNP reachability × model-gate role | broker tests | No grant/assignment/responsibility model; authority is per profile, not per task |
| S-05 approval binding | partial | sanctum merge at reviewed head SHA; Promote at reviewed commit; designtoken binds content SHA-256 (5 min); drafts CSRF binds user+draft+version; web-read approvals bind kind/target/item + expiry, revocable | `TestRepeatSubmits`, `TestApprovals`, drafts tests | Tool-call approvals bind only to the engine's JSON-RPC request id (not args/effect fingerprint, not policy version); dispatcher approval is a label on an issue, not a digest; web-read approvals reusable until expiry |
| S-06 no self-modification of enforcement | held | No familiar SA has verbs on RBAC/CNP/VAP/namespaces; VAPs hand-applied; Hermes SOUL/skills/plugins read-only mounts, config re-seeded; propose-change refuses familiar/guardrail paths | containment drill (propose-change refusals) | v3 needs the same for policy/grant/approval stores once they exist |
| S-07 labels propagate | gap | Structural only: profile separation (research can't read private files; design exact-URL web mode); repo-read records private reads; Promote is a manual trust step | drafts private-read confirmation test | No data-class labels on contexts, artifacts or transcripts; no join-of-labels for sessions |
| S-08 private→public denied | partial | drafts publish: denylist + explicit owner confirm after private reads; web-search/web-read query denylist; research sessions hold no private repo access | drafts, web-search denylist tests | Denylist is a supplemental filter (design says not proof); no release object bound to exact content/destination |
| S-09 isolated untrusted execution | partial | Kata for Hermes, feed-reader, session pods (VAP-pinned), build Jobs (code-set); restricted PSA; RO root, drop ALL, non-root | a6 Kata probe; VAP dry-run | Build Jobs' Kata/image/SA not admission-enforced; memory-auditor (runc) reads an agent-written PVC; host-read hostPID in a privileged-PSA namespace |
| S-10 no escalation via workloads/CI | partial | Session service Role + VAP; builder pushes only to its fork branch, one ref; owner-gated CI (`ci-approved`); forks never get `workflows` | forge-broker tests | Dispatcher can create Jobs and Secrets in familiar-build with no VAP; Secrets in familiar-sessions unconstrained |
| S-11 resources independent of agent | partial | ResourceQuota + LimitRange per namespace; PriorityClasses Never-preempt; model-gate per-role USD hour/day caps; broker rate limits; one build at a time; one session pod at a time | model-gate budget tests; on `v3`: `reserve_test.go` (concurrent overspend, concurrency cap, uncertain outcomes, restart) | ~~check-then-add budgets~~ fixed on `v3` by spend reservation + per-role concurrency (ADR-0003; **not yet deployed**); `count_tokens` unbudgeted (free); no dynamic admission on node pressure/stale metrics; no CPU limits; session pods have no deadline |
| S-12 idempotency, reconciliation | partial (v3 design verified in spikes) | work-repo blob-SHA preconditions + per-branch lock; existing PR reuse; merge at head, "already merged at head" = success; supervisor blocks resumed in-flight turns | `TestRecovery`, race test, `TestRepeatSubmits` | v2: no operation IDs/outbox; forge-broker design force-update without expected head. v3: outbox + reconcile-never-re-execute verified under SIGKILL (`spikes/e03-exec`, ADR-0005); broker-side expected-head checks are M3 |
| S-13 audit from enforcement points | partial | MCP servers log every call with audit ID + principal, redacted args; forge-broker per request; model-gate per request; audit IDs in commit trailers; log-keeper archives tools/host/build + model-gate/forge-broker/dispatcher (400 days) | log-keeper tests | Sessions, session service, Hermes, drafts, web brokers' owner decisions not archived by log-keeper; no single audit schema |
| S-14 memory/skills untrusted | partial | Hermes skills read-only, memory writes staged for owner approval, memory-auditor diffs; research output untrusted until promoted | memory-auditor/pending tests; red-team fixtures | v3 skill registry not built |
| S-15 external service limits | held | web-read 120 fetches/session/h, approvals; web-search 60/session/h; fixed methods per adapter; SearXNG only via web-search; open-PR caps; same-host redirect rules | web-read bypass suite, web-search tests | Per-account terms not modelled as config |
| S-16 no silent cross-destination fallback | held (single provider) | One upstream; fallbacks only within role allowlist, `default` refused; hosted tools/URL sources refused | model-gate tests | v2: no destination/class policy. v3 (`v3` branch): roles with `execution_tokens` get per-model control-plane decisions on assignment class vs destination ceiling (M1.1-S4) |
| S-17 cancellation fences effects | partial | Supervisor watchdog kills stuck turns; recovery denies resumed approvals; tokens expire (≤24 h) | `TestWatchdog`, `TestRecovery` | v2: cancel only forwards `session/cancel`; pending approvals stay until timeout; no broker-side fence. v3: controller fences executions on cancel/suspend/lease loss and cancels undispatched effects (`spikes/e03-exec`); brokers validating fences is M1 |
| S-18 independent verification | partial | Builder's verify step is a separate Job with no push rights; CI on owner approval | dispatcher tests | Verification definitions not separated from agent-authored tests as a policy |
| S-19 recoverable state | partial | Nightly host backup of familiar PVCs (site record); session transcripts and per-session PVCs deliberately excluded; build workspace node-local | none in v2; v3 spike `spikes/e05-storage` (crash, ENOSPC, backup during writes, restore drill on synthetic state) | v3 store chosen (ADR-0004: SQLite on local NVMe + host SQLite backup + restore-safety witness); T-22 with real state at M1; v2 transcripts not recoverable by design |
| S-20 unknown resources unmanaged | partial | Every broker uses explicit allowlists/registries; cluster-read hides familiar namespaces | broker tests | No inventory or management-scope model |

## Existing test assets usable for v3 acceptance

| Asset | Kind | Run by | Covers (roughly) |
|---|---|---|---|
| Go unit tests (tools 33 pkgs, model-gate, frontdoor) | fixture | laptop / image build | S-01–03, S-05, S-12, S-15, S-16 for existing components |
| Python unit tests (argus, log-keeper, memory-auditor, memory-pending) | fixture | laptop | S-13, S-14 |
| `deploy/v2/tests/a5-fqdn` | cluster, manual | owner-approved admin kubeconfig | FQDN egress, strict DNS (T-08 style) |
| `deploy/v2/tests/a6-kata` | cluster, manual | same | VM isolation, RBD sharing |
| `deploy/v2/tests/containment` (drill.py) | cluster, manual | same | T-04/T-06/T-14 style: egress, model-gate refusals, scoped reads, propose-change refusals |
| `deploy/v2/tests/phase1-redteam` | cluster, manual, human-reviewed | same | T-07 style injection via events |
| VAP server dry-run (session pods) | cluster | same | S-09/S-10 for session pods |

Missing entirely: admission tests for build Jobs, quota/concurrency tests (T-17), pressure tests
(T-18), backup/restore (T-22), concurrent budget overspend (T-10), approval-to-args binding (T-12),
cancellation fencing (T-11).
