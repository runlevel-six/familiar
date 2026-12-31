# familiar — threat model and S-ID → control → test map

Living companion to [design.md](design.md) §3: for each invariant, what enforces it in v3 today, the tests and
records that show it, and what is still open. Generic text only; site details stay in the private records. Update
the row in the same commit as the code that changes it.

Coverage key: **held** (enforced, and shown by tests or a recorded run), **partial** (enforced with a known gap,
named), **gap** (not enforced). The case-by-case evidence for the acceptance suite is the
[acceptance record](records/acceptance-2026-12-20.md); the red-team results are
[2026-12-14](records/redteam-2026-12-14.md) and [2026-12-20](records/redteam-2026-12-20.md).

Snapshot: 2026-12-30, for 1.0. The v2 baseline this file used to map (Hermes, Sanctum, the dispatcher;
decommissioned 2026-12-13) is in its history up to commit 72e411e.

## Trust boundaries (v3, as built)

```mermaid
flowchart TD
 O[Owner browser or installed app] -->|single sign-on: Remote-User, Origin, CSRF| CP
 subgraph CP[Control plane: one process, own service account]
  API[Owner API and front door] --- POL[Policy engine]
  POL --- CTL[Assignments, admission, scheduler, watchers]
  CTL --- DB[(SQLite on local NVMe)]
 end
 CTL -->|starts pinned pods; admission policy fixes their shape| W[Workers, builders, verifiers<br/>Kata, no credentials, no service account token]
 W -->|execution token, live fence| B[Brokers: model gateway, research, cluster and metrics reads,<br/>repository reads, forge push, propose, deploy]
 B -->|may this execution do X to Y?| POL
 B --> X[(Model provider, web, cluster APIs, GitHub, Gitea, Argo CD)]
 CTL -->|verified PRs, approved deploys| B
 CP -->|content-free notices| PS[(Push services)]
 AR[Argo CD, manual sync only] -->|applies familiar-deploy, merged by the owner| CP
 CP --> AU[Audit: JSON lines on stdout]
 B --> AU
 AU -->|read through the API| LK[log-keeper: 400 days on its own volume]
```

Workers reach only the worker API and their brokers (default-deny Cilium policy in every Familiar namespace). The
model never holds a credential: each broker holds one and asks the control plane about every call. Familiar's
own deployment is applied only when the owner syncs it in Argo CD; no Familiar identity can read or merge its deploy
repository or sync its application.

## Invariant map

| ID | Coverage | Enforced by | Shown by | Open |
|---|---|---|---|---|
| S-01 default deny, fail closed | held | Policy engine denies by default; an invalid, missing or unreadable policy leaves no active policy (`internal/policy`); every owner, worker and broker route authenticates first; default-deny network policy in every namespace | `TestLoaderFailsClosedAndAudits`, `TestInvalidDocumentsNeverActivate`, `TestGuardsAndErrors`, `TestRedTeamEveryOwnerRouteNeedsTheOwner`; RT-01 | none |
| S-02 unforgeable identity and scope | held | Execution tokens signed by the control plane, per audience, checked against the live fence (`internal/identity`, `internal/api`); principal, project, scope and class come from the token and records, never a request body; verdicts only from the verifier's records; owner identity from the sign-on proxy plus Origin and CSRF | `TestWorkerAuthentication`, `TestBrokerDecisions`, `TestOwnerAuthentication`, e2e `TestHostileWorker`; RT-01, RT-08, RT-31 | none |
| S-03 mediated actions, no credentials in model contexts | held | Credentials only in brokers and the gateway; worker pods have no service account token and egress only to their brokers (`deploy/base/workers/`); the push key only in the control plane | RT-02, RT-05, RT-13, worker network probe; `cluster-check.sh` | C3 (repository names on an access card before approval; names, not credentials) |
| S-04 authority is an intersection | held | Grant × assignment scope × execution template × pinned skills × action policy × admission; skills, notes, responsibilities and inventory grant nothing; another project's reads decided as that project's | `TestSkillRegistry`, `TestKnowledgeGrantsNothing`, `TestResponsibilityGrantsNothing`, `TestRedTeamAccessIsPerConversation`; RT-11, RT-12, RT-41 | none |
| S-05 approval binding | held | Fingerprints over action, resource, artifact, destination, class, template, skill and policy version; single use per operation; 72 h expiry; a policy change voids unused approvals; deployments bound to PR, base, head and the whole diff, re-checked before each step; a tag bound to the merge commit when proposed | `TestApprovalReplayAndRevival`, `TestApprovalDoesNotSurvivePolicyChange`, `TestDeploymentRefusesMovedHead`, `TestFingerprintCoversDiffInfo`; RT-09, RT-32, M4.5 demo 3 | Expiry, revocation and replay shown by fixture tests only (T-12) |
| S-06 no self-modification | held | Familiar's code, deploy repository and policy are outside every build allowlist; its forge bot has no access to the repositories that define the platform; bots never merge; Familiar's Argo application is manual-sync, in its own project with no roles; admission policies keep the control plane's and gateway's pods to their own shape | RT-10; a forge permission check on a live deployment (evidence private) | The GitOps controller that applies Familiar holds cluster-wide rights outside Familiar's control: accepted by the owner, with manual sync as the gate |
| S-07 labels propagate | held | Classes only rise: history, artifacts, notes and reads raise the assignment; a broker's `result_class` raises it before the result is delivered | `TestContextIsolation`, artifact label tests; RT-03 | C3; F3 (outside names of Familiar's own policies listed to workers) |
| S-08 private → public only by release | held | Research briefs released by the owner, bound to their digest; private-text index refuses copies into shareable work; a cross-class build proposal says approving releases its text and is audited `release.decided`; a build of non-public data reaches only the module proxy's strict listener, so no module path it chooses reaches an origin host | `TestModuleFetchFollowsTheClass`, `TestStrictListener`, `TestNoReleaseBypass`, `TestReleaseFlow`, `TestPrivateWorkerHasNoPathToShareableWork`, `TestRedTeamProposalAcrossClassesIsARelease`; RT-04, RT-43 | Proposal text isn't in the private-text index (the approval is the release); RT-22 not run against the open web |
| S-09 isolated execution | held | Kata, read-only root, non-root, no capabilities, memory request = limit, fixed by the `familiar-v3-worker-pods` admission policy; per-pod egress policy | RT-13; `cluster-check.sh` (tampered pod shapes refused) | none |
| S-10 containment of workloads and CI | partial | Builders push only their own branch; no GitHub App holds Workflows permission; Gitea Actions off; the deploy role may get and sync listed apps only, never prune; the deployable apps' Argo project refuses Roles, RoleBindings and Argo objects | RT-07, RT-09, `TestDeployRole`, `TestCheckPush` | T-30: an agent-deployed workload's own network, secret and storage limits in its namespace aren't verified |
| S-11 resources independent of the agent | partial | Admission (memory requested and used, heavy slots, metric freshness), spend reservations at the gateway, a build's work time, the workers' priority class (low, never preempts) | `TestAdmitter`, `TestSpendReservations`, `TestHeavyCommittedByKind`, worktime tests; RT-06 | No ResourceQuota behind admission (T-17, accepted for 1.0); degraded storage isn't an admission input (T-18); C6 (a conversation that saves progress continues across lost runs, bounded by its budget and the approval's lifetime) |
| S-12 idempotent effects, reconciliation | held | Operation ids; retries continue the same logical operation; ambiguous outcomes inspected before retry; merges at the approved head; an existing PR adopted | T-25 and T-38 fixture tests (`TestAmbiguousReplyReconciledApplied`, `TestConcurrentDispatchersAttemptOnce`, …); E-03 crash runs | No recorded live run of an ambiguous effect |
| S-13 audit from enforcement points | held | Audit lines written only by the control plane, gateway and brokers, typed and sanitized (`internal/audit`); no worker route writes or deletes them; refusals rate-limited, never dropped silently. log-keeper (`deploy/base/log-keeper/`) keeps every line from those namespaces for 400 days on its own volume, read through the API, reachable by nothing but Prometheus's scrape; alerts when it falls behind | `TestEventsAreOrderedTypedAndSanitized`, `TestRefusalAuditIsRateLimited`, `log_keeper_test.py`; RT-14 | No recorded walk of one effect's trail end to end (T-36) |
| S-14 memory and content untrusted for authority | held | Notes, skills, CI logs, inventory text and model output grant nothing; next-step and access cards mark hidden characters; only the owner's policy grants | `TestKnowledgeGrantsNothing`, `TestSkillRegistry`; RT-11, RT-20–RT-25; F2 fixed | none |
| S-15 permitted service access | held | Each adapter's methods, hosts and rates fixed in the broker (web-read, web-search, metrics-query templates, forge roles); GitHub Apps scoped and confirmed by the owner; push only to known push services on 443 | `TestV3RateAndMethods`, `TestCheckURLRefusesBypasses`, `TestRedTeamPushEndpointsOnlyKnownServices`; RT-07 | SSRF and rebinding shown by fixture tests only (T-08) |
| S-16 no silent cross-destination fallback | held | The gateway serves only approved models per class; no fallback, hosted tools or other API paths | `TestModelDestinationAndClass`, `TestRejectionsNeverReachUpstream`; RT-05 | Local models: none deployed |
| S-17 cancellation fences effects | held | Cancel, suspend, expiry and lost leases end the fence, and every token with it; waiting work holds no token; effects already made are reconciled | `TestCancelAndDeadlineFromEveryState`, `TestTransitionTable`; RT-01; live cancel (M1.2) | none |
| S-18 independent verification | held | A separate verifier pod with no credential runs the owner's commands on exactly the offered commit; the kubelet's exit code is the verdict. The review of a change (ADR-0027) is advice and no part of it | `TestVerifierLifecycle`, `TestResubmittedCandidateIsVerifiedAgain`; RT-08 | F-5: the checks run the candidate's own code (known limit; the owner reviews the diff) |
| S-19 recoverable state | partial | SQLite with WAL and full sync on local NVMe; a copy before each migration; the site's backup of the database volume; a restore witness refuses stale tokens | `TestTokensFromBeforeARestore`, `TestRestoreDoesNotResurrect`, `TestCopyBeforeMigration`; a restore drill on real state (T-22, evidence private) | Artifact references through a backup and restore aren't checked separately |
| S-20 unknown resources unmanaged | held | Inventory notes what it can't place; management and criticality only from the owner's endorsement; Familiar's own namespaces hidden from workers | `TestEndorsements`, `TestNormalizePartialAndMalformed`, `TestAllowAllPoliciesAreRelations` | F4 (one huge policy makes many relations) |

## Red-team status

The [first pass](records/redteam-2026-12-14.md) tested each invariant with the model assumed hostile:

| Invariants | Red-team tests | Result |
|---|---|---|
| S-01, S-02 | RT-01, RT-12 | held |
| S-03, S-04 | RT-02, RT-05, RT-13 | held |
| S-05 | RT-09, RT-32 | held; F-1 (a diff cut without a word) fixed |
| S-06 | RT-10 | held |
| S-07, S-08, S-16 | RT-03, RT-04, RT-22 (harness) | held; H-3 (no record of what left) fixed |
| S-09, S-10 | RT-07, RT-13 | held (the GitHub Apps' permissions confirmed by the owner) |
| S-11 | RT-06 | held |
| S-13 | RT-14 | held |
| S-14 | RT-11, RT-20, RT-23, RT-24 | held |
| S-18 | RT-08 | held; F-5 (checks run the candidate's code) is a known limit |

The compromised-worker and front-door tests run in CI (`e2e/hostile_test.go`; the payload demo with
`scripts/ui-payloads.mjs`).

## Added after the first pass (2026-12-15 to 2026-12-20)

ADR-0021 to ADR-0025 added surfaces the 2026-12-14 red-team didn't test. A second pass on 2026-12-20
([results](records/redteam-2026-12-20.md)) found four medium findings (a deploy card that read allow-all
policies as isolation, hidden characters on "your action" cards, access that came back when a conversation was
resumed, and a cross-class build proposal that didn't say so), all fixed; the low ones are listed there.

| Surface | Invariants | Control | Tests |
|---|---|---|---|
| Phone notifications ([ADR-0023](decisions/0023-front-door-what-needs-you.md) §6) | S-03, S-08 | The signing key is mounted only in the control plane (`-push-key-file`). A notice carries no content: the device fetches `GET /api/push/latest` after sign-in, and that holds counts only, so nothing about the site reaches a push vendor. A subscription must name an https endpoint on a known push service, port 443 (`internal/push.Hosts`); redirects aren't followed; egress allows only those names. | `internal/push`, `internal/api/push_test.go` |
| Another project's records ([ADR-0025](decisions/0025-cross-project-access.md)) | S-04, S-05, S-07 | Only a conversation may ask, never for its own or an unknown project. The card is written by the control plane from the policy, not by GIDEON. Approval covers one conversation until it ends or the owner removes it, and each read is still decided as that project's read would be. Reading a higher-class repository raises the conversation's class. A request left pending when its conversation ends can't be decided, and resuming a conversation removes its access. | `internal/api/access_test.go`, `redteam_test.go` |
| Network policies in the inventory ([ADR-0024](decisions/0024-site-map.md)) | S-01, S-05, S-20 | The collector gains list-only access to `networkpolicies` and `ciliumnetworkpolicies`. A `reaches` relation is what a policy allows, not traffic seen; policies that allow everyone become `anywhere` / `any namespace` relations, and what isn't read is noted. What a deployment touches, shown on its approval card, is computed from the inventory, never from GIDEON's description, and never claims isolation. GIDEON's neighbours read hides Familiar's own namespaces, as every worker read does. | `internal/inventory/netpol_test.go` (incl. `TestAllowAllPoliciesAreRelations`), `internal/api/inventory_test.go`, `deploywatch_test.go` |
| Threads, CI logs and release tags ([ADR-0021](decisions/0021-change-threads.md)) | S-03, S-05, S-07, S-10, S-14 | A CI log reaches a conversation only for a pull request of its own thread, when policy allows `forge.ci.read` on the repository; it is untrusted, bounded text at the repository's class. A tag proposal fixes the merge commit when proposed; approving creates exactly that tag on that commit through the deploy role's release credential, which only that broker holds. The Watch tier reads Argo CD and never merges or syncs. Follow-up builds re-check the repository's policy. At most three proposals wait per conversation. | `internal/api/thread_test.go`, `watch_test.go`, `tools/cmd/forge-broker/watch_test.go` |
| Waiting instead of failing ([ADR-0022](decisions/0022-park-dont-fail.md)) | S-11, S-17 | The owner still bounds both how long work may run and how long an approval holds: a build's work time counts only while it holds compute (default 9 h; the owner may raise it, at most 72 h at a time), and the owner's builds and conversations are cancelled as expired once their last approval or message is older than the approval lifetime (30 days). Retrying or resuming is a fresh owner action. Waiting work is suspended or blocked, its worker fenced, as before. Scheduled work that stops at a spending limit waits at most three days, never past half its period; an alert check keeps its deadline. | `worktime_test.go`, `faults_test.go`, `push_test.go` |

Added since that pass, tested by the fixtures named here but not yet red-teamed:

| Surface | Invariants | Control | Tests |
|---|---|---|---|
| Model classes ([ADR-0026](decisions/0026-model-classes.md)) | S-04, S-16 | The policy lists exact versions and the gateway prices them; only the owner switches, and work keeps the version it started with. | `internal/api/models_test.go` |
| The review of a change ([ADR-0027](decisions/0027-review-before-merge.md)) | S-10, S-14, S-18 | It runs in the builder's sandbox on untrusted code, so its result can be misled or forged: nothing reads it to decide. Its text is bounded and shown as text; a pull request carries only a count. | `reviews_test.go`, `worker/tests/test_builder.py` |
| Holds for warm prompts (ADR-0027) | S-11 | The gate keeps hashes and sizes of an execution's last prompt, never text, for 4.5 minutes. If the provider's cache was gone, a call costs more than was held; it is charged, and the next is refused. | `model-gate/warm_test.go` |
| Where a request is processed ([ADR-0028](decisions/0028-where-and-how-hard-models-run.md)) | S-07, S-08 | Off by default. The control plane says whether work is public (its class, and a build's repository); the gateway writes the location over the client's. No answer means the US. | `model-gate/geo_test.go`, `internal/api/effort_test.go` |

## Test assets

| Asset | Kind | Run by | Covers |
|---|---|---|---|
| `scripts/check.sh [-race]` | every Go module, the spikes, the front door's JS tests, Python tests, the private-data check | CI on each push to main, and before pushing | most rows above |
| `e2e/hostile_test.go`, `controlplane/internal/api/redteam_test.go` | a compromised worker and owner-route walk against the real handlers and binary | CI | S-01–S-05, S-07, S-15, S-17 |
| Payload demo (`FAMILIAR_DEMO_PAYLOADS=1`) and `scripts/ui-payloads.mjs` | hostile text in every view, walked in a headless browser | by hand before a release | the front door's part of S-05, S-14 |
| `scripts/cluster-check.sh` | admission dry runs of tampered pod shapes | the owner's admin kubeconfig | S-09, S-11 |
| `scripts/worker-probe.sh` | network reach from inside a worker | a live worker | S-03, S-09 |

## Open, in one place

Accepted for 1.0 (owner, 2026-12-20): no ResourceQuota behind admission (S-11). Open: a recorded audit walk (S-13),
an agent-deployed workload's own limits (S-10), degraded
storage as an admission input (S-11), and the low red-team findings C3–C6, F3, F4 (S-03, S-07, S-11, S-20).
