# control plane reference

`familiar-control`, the control plane ([design](../design.md) §7.1). Source:
[`controlplane/`](../../controlplane). This page describes it as of 1.0.0 ([ledger](../records/progress.md)).

## Flags

| Flag | Default | |
|---|---|---|
| `-db` | `/var/lib/familiar/control.db` | SQLite database on the local-NVMe volume ([ADR-0004](../decisions/0004-durable-storage.md)) |
| `-policy` | `/etc/familiar/policy.json` | The owner's policy document, mounted read-only ([ADR-0002](../decisions/0002-application-policy-backend.md)) |
| `-policy-reload` | `10s` | How often the policy file is checked for changes |
| `-health` | `:8081` | Health listener |
| `-owner-listen` | `:8080` | Owner API; reached only through the authenticating ingress |
| `-worker-listen` | `:8082` | Worker API; reached only by worker pods |
| `-owner` | (required) | The owner identity the ingress asserts in `Remote-User` |
| `-origin` | (required) | The owner UI's origin; state-changing owner requests must carry it |
| `-exec-key-file` | `/etc/familiar/keys/execution` | Execution token key, ≥ 32 bytes |
| `-broker-listen` | `:8083` | Broker decision API; reached only by brokers |
| `-brokers-file` | `/etc/familiar/brokers.json` | `{"brokers":[{name, token_sha256, actions}]}`: hashed keys only, each broker limited to a bounded action list |
| `-node` | (empty) | Node whose capacity [admission](#resource-admission) checks. Empty: no facts, heavy work stays deferred |
| `-kube-api`, `-kube-token-file`, `-kube-ca-file` | in-cluster defaults | Kubernetes API, read-only use (`get nodes`, `list pods`) |
| `-prom-url`, `-prom-used-query`, `-prom-age-query` | (empty), node-exporter queries | Prometheus and the instant queries for memory used fraction and sample age |
| `-heavy-request-mib` | 2048 | Memory one heavy execution adds to node requests, incl. pod overhead |
| `-admission-interval` | 30s | Resource facts refresh |
| `-tick` | 5s | Scheduler pass interval |
| `-history-every` | 1h | Resource history collection interval ([ADR-0008](../decisions/0008-resource-history.md)); 0, or no `-prom-url`: off |
| `-history-source-retention` | 360h | How far back Prometheus keeps data: the history's backfill horizon |
| `-worker-image` | (empty) | Worker image pinned by digest; empty: the provisioner is off and no worker pods start |
| `-worker-namespace`, `-worker-runtime-class`, `-worker-service-account`, `-worker-priority-class` | `familiar-v3-workers`, `kata`, `familiar-worker`, `familiar-low` | Where and how workers run |
| `-worker-memory`, `-worker-cpu` | `512Mi`, `100m` | Worker request (memory is also the limit; OD-10) |
| `-worker-control-url`, `-model-gate-url` | the control plane's worker Service, (empty) | The worker API and the model gateway as workers reach them (fully qualified names) |
| `-worker-policy-template`, `-worker-token-ttl` | `tmpl-reasoning`, `2h` | Execution template in the owner's policy; token lifetime and pod deadline |
| `-artifact-retention` | 720h | Artifacts of completed, failed or cancelled assignments are deleted this long after they finished (checked hourly, audited `artifact.expired`) |
| `-csrf-key-file` | `/etc/familiar/keys/csrf` | CSRF key, ≥ 32 bytes |
| `-builder-image` | (empty) | Builder and verifier image (toolchain, git, worker) by digest; empty: builds can't start (M3) |
| `-builder-memory`, `-builder-memory-request`, `-builder-cpu`, `-builder-workspace` | `1536Mi`, (the limit), `500m`, `4Gi` | Builder and verifier limits; the request may be lower than the limit |
| `-builder-policy-template` | `tmpl-builder` | The builder's execution template in the owner's policy |
| `-build-request-mib` | 1344 | What a starting build adds to node requests before metrics show it (admission) |
| `-forge-url`, `-go-proxy-url` | | The forge broker's push role and the in-cluster Go module proxy's strict listener (the module mirror never fetches from an origin for it), as builders and verifiers reach them |
| `-go-proxy-open-url` | (none) | The module proxy's open listener, which lets the mirror fetch new modules: given only to builds whose class is exactly `public`, and their verifiers, with the pod label `familiar/module-fetch: open` that the network policy admits. Empty: every build is strict |
| `-verifier-deadline` | 30m | A verifier pod's whole life |
| `-propose-url`, `-propose-key-file` | (empty), `/secrets/forge-propose/key` | The forge broker's propose role (pull requests, merges) and the control plane's key for it; no URL: verified builds wait |
| `-deploy-url` | (empty) | The forge broker's deploy role (Argo CD); empty: no deployment runs (M4.3) |
| `-build-runtimes` | (empty) | Comparison runtimes a build may name (ADR-0014 §3); empty in normal operation |
| `-worker-search-url`, `-worker-fetch-url`, `-worker-ops-urls` | (empty) | web-search, web-read and the read brokers (comma-separated) as workers reach them; each call still needs policy |
| `-models` | `claude-opus-5-5` | Used only when the policy has no `models` (ADR-0026): the models the owner may choose per conversation, comma-separated; the gateway role must offer them and policy decides each call |
| `-worker-mode` | `normal` | `synthetic` or `synthetic-measure`: a stand-in model, for tests |
| `-build-work-time` | 9h | A build's work time, counted only while it holds compute ([ADR-0022](../decisions/0022-park-dont-fail.md) §2); 0: no limit |
| `-approval-lifetime` | 720h | How long the owner's last approval or message keeps their builds and conversations alive (ADR-0022 §2); 0: off |
| `-build-effort` | (empty) | How hard a build's model works at first: `low`, `medium`, `high`, `xhigh`, `max` ([ADR-0028](../decisions/0028-where-and-how-hard-models-run.md)). Empty: the model's default, also after a failure |
| `-build-retry-effort` | `high` | With an effort set, the level once the verifier has failed the build, if higher |
| `-summary-model` | (empty) | The model that compacts long conversations; the policy and the gateway must allow it. Empty: the conversation's own |
| `-monthly-usd` | 0 | The owner's budget for a month of model calls, shown on Home ([ADR-0027](../decisions/0027-review-before-merge.md)). It stops nothing. 0: Home shows only what was spent |
| `-month-start-day` | 1 | The day of the month (1-28, UTC) that budget starts over |
| `-reply-pause` | 3s | How long after the owner's message a conversation's turn starts, so quick messages are read together |
| `-push-key-file`, `-push-subject` | `/etc/familiar/keys/push-vapid`, (`-origin`) | Phone notifications' signing key (P-256 PEM; missing: notifications off) and how a push service reaches the sender ([ADR-0023](../decisions/0023-front-door-what-needs-you.md) §6) |
| `-witness-file` | `/var/lib/familiar-witness/witness` | Restore witness, outside the database's directory and backup set |

The process sets umask 077: the database, its WAL and SHM files and backups are owner-only.

## Health

| Path | Meaning |
|---|---|
| `GET /livez` | The process is up |
| `GET /readyz` | 200 with the active policy version while a valid policy is active and the database answers; 503 otherwise |
| `GET /healthz` (owner listener) | Unauthenticated liveness for the site status board; reveals nothing; the ingress routes only `/api/`, so in-cluster only |
| `GET /metrics` | Own footprint (RSS on Linux, Go memory, goroutines, database and WAL bytes) and admission state, node memory requested/used ratios |

## Resource admission

Every `-admission-interval` the control plane reads from Prometheus only (kube-state-metrics, node-exporter; no
Kubernetes API permission): the node's allocatable memory and conditions, and the effective memory requests of its
running and pending pods (and of pods pending without a node), computed as the scheduler does and erring high:
max(containers + native sidecars, largest regular init + sidecars) + pod overhead (Kata: 320 Mi). The exporter must
be up; freshness is the older of the kube-state-metrics and memory-use samples. Heavy work admitted or started since
the sample is added on top (it isn't in the metrics yet). `admission-check` (cmd/) compares this with the
scheduler's rule over the API (the two agreed when checked on a live deployment).
Thresholds come from the active policy's `data.admission` (`max_memory_requested_frac`, `max_memory_used_frac`,
`max_metrics_age_seconds`).

| State | When |
|---|---|
| `stale` | No thresholds in the policy, no facts yet, or facts (incl. the Prometheus sample) older than the maximum age; failed reads keep the last facts until they age out |
| `degraded` | Node `Ready` not True, or memory/PID/disk pressure |
| `pressure` | Requested or used memory over its threshold |
| `normal` | Otherwise |

The scheduler (every `-tick`) admits light work always and heavy work only in `normal` and only if one more heavy
execution (`-heavy-request-mib`, or `-build-request-mib` for a build) keeps requests under the threshold. With the
policy's `over_request_max_used_frac` and `hard_max_requested_frac` (owner, 2026-12-13), heavy work is also admitted
above the requested threshold while measured use is at most the first and requests stay at most the second; refusals
say which limit applied. One reading is taken before the scheduler's first pass, so a restart doesn't defer work; otherwise the assignment is deferred and
retried a minute later. Policy decisions see the same state as `environment.admission` (heavy actions need
`normal`). State changes are audited (`admission.state`), as are scheduler passes that changed something
(`scheduler.pass`). Nothing here changes quotas, priorities or other workloads.

## Owner API (`-owner-listen`)

Every request needs `Remote-User` equal to `-owner` (else 401/403). `POST` also needs `Origin` equal to
`-origin`, `X-CSRF-Token` from `GET /api/csrf`, and a JSON body (≤ 64 KiB, no unknown fields, nothing after it).

| Endpoint | |
|---|---|
| `GET /api/csrf` | The owner's CSRF token |
| `GET /api/ui/` | A debug console from M1.2, still served behind the same sign-on (the front door is `GET /app/`): start conversations, chat, end them, release research, decide approvals. Static, same-origin script, CSP `default-src 'none'`, everything from models/tools/web rendered as text |
| `GET /api/projects` | The projects the active policy grants anything to |
| `POST /api/assignments` | `{id, project, responsibility?, objective, deadline_hours, budget_usd, max_attempts?, light?, scope: {actions, resources, namespaces}}`; the project must hold a grant in the active policy; the scope can only narrow what grants allow (empty scope: every action denied); a `conversation` (no build) gets its scope from its class instead (shareable or public: models, web research, `repo.read`; private: models, inventory, history, `ops.read`, `repo.read`), whatever was sent; 201, 409 if the id exists |
| `GET /api/assignments[?state=]`, `GET /api/assignments/{id}` | Assignments; one with its state history |
| `POST /api/assignments/{id}/cancel` | Fences any running execution; returns the sandboxes to terminate |
| `GET /api/knowledge[?project=&status=]` | Knowledge records (M1.3): project, kind (decision, rejected, fact, preference, question, observation, profile), title, body, rationale, status (proposed, accepted, superseded, retracted), class, source (owner, execution, import) |
| `POST /api/knowledge` | `{project, class, kind, title, body, rationale?, supersedes?, observed?}`: the owner's record, accepted at once (superseding an accepted record of the project marks it superseded); a shareable record may not carry a private worker's text (R4) |
| `POST /api/knowledge/{id}/decide` | `{action}`: `accept` or `reject` a proposal (accepting one that supersedes another supersedes it), `retract` an accepted record; audited |
| `POST /api/knowledge/import` | `{name, version, class, sections:[{title, body}]}`: the site profile as `profile` records of the reserved project `_site` (private classes only; the previous version superseded; the same version again is a no-op) |
| `GET /api/models`, `POST /api/assignments/{id}/model` | The models the owner may choose per conversation (`-models`), and setting one (`model` also on creation); the gateway and policy still decide every call |
| `POST /api/assignments/{id}/budget` | `{budget_usd}`: raises the budget (never lowers it; at most $100). A model call whose reservation doesn't fit the remaining budget is refused and **suspends** the assignment (reason `budget: the next call needs up to $X; $Y of $Z left`, its worker fenced) instead of failing it; raising the budget so the call fits queues it again, and a new execution answers the waiting message. Other suspensions stay. Audited `assignment.budget_raised` |
| `GET /api/assignments/{id}/history[?after=seq]` | The assignment's history (500 per call) |
| `POST /api/assignments/{id}/messages` | `{text}`: the owner's message, stored as a `user` entry at the assignment's class; an assignment waiting for the owner (`blocked`, e.g. a worker finished with `needs_owner`) is queued again so a new execution takes the turn; 409 once finished |
| `GET /api/spend` | This budget month (`from`, `resets`, `-month-start-day`): `spent_usd` from the control plane's own ledger (settled calls at their cost, calls in progress at their hold), `budget_usd` (`-monthly-usd`), and per repository what its last 10 finished builds cost (`low_usd`, `typical_usd`, `high_usd`), releases and deploys apart from changes |
| `GET /api/releases[?status=]` | Research releases (ADR-0010): the brief verbatim, its SHA-256, destinations, origin conversation, who asked, status, the research assignment it created |
| `POST /api/releases/{id}/decide` | `{approve, brief_sha256, budget_usd?, deadline_hours?}`: bound to the exact brief; approving (budget ≤ 20, deadline ≤ 24 h, taken from the conversation's budget) creates one research assignment (`research-…`, internal-shareable, child of the conversation, scope research + models, objective = the brief, no access to the conversation's history); single use; 409 if used, rejected, revoked, expired (7 days) or the digest differs. When the conversation that asked ends, its pending requests are withdrawn (`expired`, reason "withdrawn: the run that asked ended"; ADR-0010 amendment); scheduled runs have no research tool |
| `POST /api/releases/{id}/revoke` | Withdraws a pending release, or a used one (its research is cancelled and its worker stopped) |
| `GET /api/approvals[?status=]` | Approval records, each with the exact effect (`Summary`: action, resource, artifact, destination, rule, grant, operation) and the policy version |
| `GET /api/assignments/{id}/artifacts` | The assignment's artifacts: digest, class, producer, media type, size, time |
| `GET /api/assignments/{id}/artifacts/{digest}` | Content, always `application/octet-stream` as an attachment with `nosniff` and a sandboxing CSP, so the browser never renders it; class in `X-Artifact-Class`; audited `artifact.read` |
| `GET /api/alerts` | The 50 newest alerts received from Alertmanager (M4.1, ADR-0013): projected labels and annotations, status, receipts, and what was decided (investigation started, cooldown, cap, about familiar itself, no match) |
| `GET /api/responsibilities` | The active policy's responsibilities, each with its cadence, the next run and its five newest runs (id, state, reason, created, spend) |
| `POST /api/responsibilities/{id}/run` | Starts a run now (`<id>-now-<yyyymmdd-hhmmss>`): 201; 409 while a run is live or if suspended; 404 if not in the active policy; 429 past the per-origin rate limit |
| `POST /api/inventory/collections` | `{source, lists: {<kind>: <list JSON>}}` (≤ 48 MiB), kinds: namespaces, deployments, statefulsets, daemonsets, cronjobs, services, ingresses, persistentvolumeclaims, storageclasses, pods, applications, networkpolicies, ciliumnetworkpolicies; normalized and projected here (no env, commands, annotations, Secret or ConfigMap contents); 201 with the collection summary; audited `inventory.collected` |
| `GET /api/inventory[?kind=&namespace=&q=&limit=]` | Entities with attributes, evidence, lists, first/last seen and `stale` |
| `GET /api/inventory/relations?id=` | Relations from or to an entity, with freshness |
| `GET /api/inventory/entity?id=` | One entity for its page ([ADR-0024](../decisions/0024-site-map.md) §3): the entity, its relations both ways with each neighbour's kind and name, what the owner has endorsed about it and its namespace, and Familiar's side of it (the project whose deploy repository's `watch_app` deploys it, that project's repositories, recent builds and watched rollouts); 404 if not in the inventory |
| `GET /api/inventory/graph[?namespace=]` | The site map (ADR-0024 §3). Without `namespace`: one node per namespace (workloads, memory requested, outside names it may reach) and an edge where a network policy lets one reach another, with ports. With it: that namespace's map in layers (Argo CD, ingress, service, workload, storage) and the peers outside it. From the current inventory; images left out |
| `GET /api/inventory/impact?app=` or `?repo=` | What deploying an Argo CD application touches (ADR-0024 §4), from the inventory: the namespaces it deploys and what runs there, who outside may reach in, and what it may reach. `repo` resolves to its own `watch_app` or its deploy repository's. `{impact: null, why}` when nothing links them |
| `GET /api/inventory/collections` | The 20 newest collections (source, kinds read, counts, unknowns) |
| `GET /api/inventory/endorsements[?status=]` | Classifications: proposed (by GIDEON), accepted, rejected, superseded |
| `POST /api/inventory/endorsements` | `{subject, key, value, rationale}`: the owner records a fact (accepted at once; supersedes the previous one) |
| `GET /api/inventory/drift` | Curated vs observed: endorsed subjects missing or stale; namespaces with no criticality or management fact |
| `POST /api/inventory/endorsements/{id}/decide` | `{accept}`: accept or reject a proposal, once |
| `GET /api/resources/usage[?days=&workload=]` | Per workload container over the last `days` (default 14): memory working set and CPU quantiles from merged histograms, coverage, the latest request and limit, restarts, OOM days, throttling (null = unavailable) |
| `GET /api/resources/rightsizing[?days=&action=]` | The deterministic right-sizing assessment (ADR-0006) over the last `days` (default 14, from the first collected day at the earliest): per workload container an action, current, target and next-step memory request, evidence and reasons, plus a summary (actions, requests freed and added, cluster peaks). `action=` filters the listed proposals; `format=compact` gives rows |
| `GET /api/resources/patches[?days=&workload=&action=]` | The increases and decreases as exact patches of the memory request (M2.5), with live request, limit and GitOps source; unrenderable ones under `skipped` |
| `GET /api/resources/collections` | The resource history's day records (complete or gap, queries and samples spent) |
| `POST /api/approvals/{id}/decide` | `{approve, fingerprint}`; refused (409) unless the fingerprint is the one on the record and the approval is pending and unexpired |
| `POST /api/assignments/{id}/worktime` | `{hours}` (at most 72): raises a build's work time ([ADR-0022](../decisions/0022-park-dont-fail.md) §2); one suspended at its work time resumes. Audited `assignment.work_time_raised` |
| `POST /api/assignments/{id}/resume` | A failed conversation waits for the owner again (`blocked`); 409 if it can't |
| `POST /api/assignments/{id}/seen` | The owner has this conversation open now: Home's "since you were last here" starts from here, on every device ([ADR-0023](../decisions/0023-front-door-what-needs-you.md) §2) |

## Worker API (`-worker-listen`)

Each execution gets two tokens: one for the worker API (audience `control`) and one it hands to brokers
(audience `broker`); each is refused where the other belongs, so no broker can act as the worker.

`Authorization: Bearer <worker token>`. The token must be signed by the control plane, for audience
`control`, unexpired (≤ 12 h lifetime), and its execution (fence) must be live for the assignment it names:
cancellation, suspension, finishing, an approval wait or a lost lease revoke it immediately. The worker's
assignment comes from the token; request bodies can't name one.

| Endpoint | |
|---|---|
| `POST /w/heartbeat` | `{}`; renews the lease |
| `GET /w/context[?after=seq]` | The assignment's objective, class, template, checkpoint and attempt; its history after `seq` (200 per page, `more`, `next_after`), each entry with kind, content, class and source; its artifacts' metadata; for a build, its `effort` if one is set; `summary_model` if one is set. Only the token's assignment, ever |
| `POST /w/history` | `{entries: [{kind, content, op_id?, class?}]}` (≤ 64 entries, ≤ 64 KiB JSON content each, ≤ 8 MiB per assignment, else 400/507). Kinds a worker may write: `assistant`, `tool_call`, `tool_result`, `summary` (never `user`: the owner's words come only from the owner API). Each entry is labelled the higher of the assignment's class and the declared one; a higher one raises the assignment |
| `POST /w/releases` | `{brief, destinations: ["public-search"|"public-web"]}` from a private conversation: proposes research for the owner to release (≤ 8000 bytes; ≤ 10 pending; refused in a shareable conversation, which researches directly). Nothing leaves until the owner releases it |
| `POST /w/artifacts` | Raw body (≤ 8 MiB; ≤ 64 MiB and 1000 artifacts per assignment, else 413/507), `Content-Type` = media type, optional `X-Artifact-Class`. Returns `{digest, class, size}`. The class is the higher of the assignment's and the requested one; a higher one raises the assignment's class too. Labels never go down |
| `GET /w/artifacts/{digest}` | Only the worker's own assignment's artifacts (another assignment's is a 404, like a missing one) |
| `POST /w/candidate` | `{commit, review?}` (a build): the commit to verify, and what the review of the change found: `{status (done, skipped, failed), reason?, summary?, sent_back?, findings: [{severity, kind, file, line?, title, detail}]}`, at most 20 findings |
| `POST /w/checkpoint` | `{artifact}`: the digest of a stored artifact of this assignment |
| `POST /w/finish` | `{code, error?}`: `done` (→ verifying; → completed when the scope names only read actions, since there is nothing to verify), `needs_owner` (→ blocked) or `cannot_complete` (→ failed). `error` is an exception's type name (an identifier); no free text |

## Broker decision API (`-broker-listen`)

`POST /b/decide` with `Authorization: Bearer <broker key>` and
`{execution_token (the execution's broker token), operation_id, action, resource: {id, ...declared attributes}, artifact_digest?, destination_id?, context_class?, skill?: {id, digest}}`.

- The broker must be listed and the action inside its domain (else 401/403, audited `broker.refused`).
- `POST /b/inventory` (same listener): the in-cluster collector's collections (`{source, lists}`, as the
  owner's `POST /api/inventory/collections`), from a broker identity holding `inventory.collect` only. The
  collector (`deploy/base/ops/30-collector.yaml`) runs every 6 hours with a list-only identity.
- `POST /b/alerts` (same listener): Alertmanager's webhook (version 4), from a broker identity holding
  `alerts.ingest` only. Alerts are stored by fingerprint, with projected, bounded labels and annotations
  (ADR-0013; see "Alert intake" below).
- The principal (execution, assignment, project, responsibility, scope, template) comes from the verified
  execution token and the control plane's records; a body naming a principal, approval or verification is
  refused. Verification facts come only from the trusted verifier's records.
- 200 with `{outcome, reason, rule, grant, policy_version, fingerprint, approval, assignment, project, execution}`;
  `outcome` is `allow`, `require_approval`, `deny` or `defer`. A dead or invalid token is `deny`. `public: true` is added when the
  work's class is public now and, for a build, its repository is too ([ADR-0028](../decisions/0028-where-and-how-hard-models-run.md)).
- `require_approval`: if the owner approved this exact effect (fingerprint over action, resource, artifact,
  destination, project, the context's data class, template, skill and policy version) the approval is consumed
  by `operation_id` in this execution and the outcome is `allow`; the same operation retried by the same
  execution is allowed again, anything else (another operation, or a later execution) needs a new approval.
  Brokers must derive `operation_id` themselves, never from worker input. Activating a different policy
  version invalidates approved, unused approvals (audited `approval.invalidated`), so a revert can't revive them. Otherwise
  the execution is parked (its token dies), a pending approval is created (expires after 72 h) and its id
  returned. A policy change invalidates every approval given under the old version.
- `result_class`: the class of what the call will return into the worker's context; on `allow` the assignment
  rises to it before the answer is sent, so the broker never delivers a result into a context labelled lower
  (unknown: restricted; a denied call raises nothing).
- A `context_class` from the broker raises the assignment's class for good (audited `assignment.class_raised`);
  decisions use the assignment's class, so a lower reported class changes nothing.
- Heavy actions need admission state `normal` (see [Resource admission](#resource-admission)).
- Actions the policy lists in `transfer_actions` are denied without a `destination_id`.
- Listener limits: worker API 16 and broker API 32 concurrent requests (more get 503), read/write timeouts;
  refusal audit lines (`worker.refused`, `broker.refused`) are capped at 60 a minute, the next line reporting
  how many were not written.
- `reserve_usd`: on `allow`, reserved against the assignment's budget in the same step (the same `operation_id`
  again reuses it); a call that doesn't fit is denied (`assignment budget exhausted`). `POST /b/settle`
  `{operation_id, charged_usd, detail?}` replaces it with the real cost, only by the reserving broker, once (an
  overrun is charged: the money is spent; the next reservation then fails); unsettled reservations stay charged.
  `POST /b/live` `{execution_token}` → `{live}` lets a broker stop work whose execution ended.
- A decision authorizes nothing by itself: the broker still enforces its own credential's scope. Every
  decision is audited (`policy.decision`, with the operation id as correlation).

## Releases and the private-text index (ADR-0010)

Paragraphs (≥ 40 normalized characters, and the whole text) of everything a worker writes in a private
conversation (history entries, text artifacts) are indexed by SHA-256 of their normalized form (case and whitespace
folded). Creating a public or internal-shareable assignment whose objective, or sending a message to one whose text,
contains such a paragraph is refused (`release.bypass_refused`): private text becomes shareable only through a
release. When released research finishes `done`, its last answer is appended to the conversation as an `evidence`
entry (source `research:<id>`, labelled with the research's class; only the control plane writes these) and the
research completes. Audit: `release.requested`, `release.decided`, `release.revoked`, `release.delivered`.

## Policy activation

The document is validated before activation; an invalid, missing or unreadable document leaves **no**
active policy (every decision is deny) until a valid one loads. Unchanged content is not re-activated. The
version is the document's declared version plus a prefix of its SHA-256, so any content change is a new
version.

## Audit

One JSON line per event on stdout (`"audit": true`, `seq`, `time`, `kind`, typed fields). log-keeper
(`deploy/base/log-keeper/`) keeps them, with the gateway's and the brokers', for 400 days.
Values from outside trusted code are reduced to printable text without control or bidi characters and
bounded in length, so they cannot forge lines. Kinds (2026-12-30): `access.approved`, `access.rejected`, `access.removed`, `access.requested`, `access.used`, `admission.state`, `alert.received`, `alert.refused`, `alert.skipped`, `alert.triggered`, `approval.consumed`, `approval.decided`, `approval.invalidated`, `approval.requested`, `artifact.expired`, `artifact.read`, `artifact.stored`, `assignment.budget_raised`, `assignment.cancelled`, `assignment.class_raised`, `assignment.completed`, `assignment.created`, `assignment.model_set`, `assignment.resumed`, `assignment.suspended`, `assignment.work_time_raised`, `broker.refused`, `brokers.reloaded`, `build.binding_refused`, `build.candidate`, `build.changes_requested`, `build.proposal_approved`, `build.proposal_rejected`, `build.propose_failed`, `build.propose_refused`, `build.proposed`, `build.proposed_by_worker`, `build.retried`, `build.verified`, `build.verified_no_pr`, `deploy.propose_failed`, `deploy.proposed`, `deploy.resumed`, `deploy.revert_failed`, `effect.attempt`, `effect.owner_resolved`, `execution.started`, `forge.observed`, `forge.watch_failed`, `gitops.sync`, `history.collected`, `history.pruned`, `inventory.collected`, `inventory.endorsed`, `inventory.endorsement_decided`, `inventory.endorsement_proposed`, `inventory.refused`, `knowledge.decided`, `knowledge.imported`, `knowledge.proposed`, `knowledge.recorded`, `model.chosen`, `owner.message`, `policy.activated`, `policy.decision`, `policy.rejected`, `push.gone`, `push.sent`, `push.subscribed`, `push.unsubscribed`, `release.bypass_refused`, `release.decided`, `release.delivered`, `release.requested`, `release.revoked`, `responsibility.missed`, `responsibility.refused`, `responsibility.skipped`, `scheduler.pass`, `skill.pinned`, `skill.proposed`, `skill.revoked`, `spend.settled`, `store.restore_recovered`, `thread.decided`, `thread.proposed`, `verifier.evicted`, `verifier.lost`, `verifier.start_failed`, `verifier.started`, `worker.delete_failed`, `worker.finished`, `worker.reaped`, `worker.refused`, `worker.start_failed`, `worker.started`.

## Database

WAL, `synchronous=FULL`, foreign keys on every connection, temp files in memory, incremental auto-vacuum,
WAL capped at 4 MiB after checkpoints; one writer connection (`BEGIN IMMEDIATE`) and two query-only readers;
numbered migrations, each in one transaction; a schema newer than the binary is refused.

## Worker provisioner (M1.2)

With `-worker-image`, each pass after the scheduler: an admitted heavy assignment gets an execution (fence), its
two tokens go into a Secret `<pod>-tokens` (keys `worker`, `broker`) and a pod `w-<12 hex>` is created from the
one approved template (Kata, the token-less worker ServiceAccount, read-only root, non-root, no capabilities, the
token Secret at `/run/familiar` and a 64 Mi `/tmp`, memory request = limit, active deadline = token lifetime;
labels `familiar/fence`, `familiar/epoch`, `familiar/assignment`). If the pod can't be created the Secret is
deleted and the start aborted (`worker.start_failed`; back to the queue with backoff, failed after three). Every
pass deletes any worker-labelled pod (and its Secret) whose fence isn't live in the current epoch for the
assignment it names (`worker.reaped`); cancel, lease loss and restore also kill at once. Tokens die with the fence
whether or not the pod is gone.

## Knowledge (M1.3)

Workers propose (`POST /w/knowledge`, at their assignment's class; 422 on quota or conflict, never 409, which means "fenced") and search (`GET /w/knowledge?q=`, every word must match, any status). Their context carries the records they may see: same project (and, for private classes, the site profile), class at most the assignment's, accepted and proposed, owner decisions first, at most 60 records / 48 KiB. Knowledge never reaches policy; workers show it to the model as data. Text proposed from a private context is indexed for the release check (ADR-0010 R4).

## Live conversation and documents (M1.4)

- `GET /api/assignments/{id}/events` (owner, SSE): `entry` events (history; `id` = seq, so the browser resumes with `Last-Event-ID`, or `?after=`), `state` (state, reason, class, model, spend, budget, project) when it changes, `draft` (the reply being written, with the tool in use; empty text when the final entry replaced it). Keepalive every 15 s; the stream ends after 30 minutes and the browser reconnects.
- `POST /w/draft` (worker): `{text, tool?}`, the reply so far (at most 64 KiB), for the live execution's own assignment; in memory only.
- Document entries: a worker stores Markdown as an artifact, then appends `{"kind":"document","content":{title, kind (design, scope, notes, report), digest}}`; the control plane accepts it only if the digest is one of the assignment's own artifacts. The owner reads it through `GET /api/assignments/{id}/artifacts/{digest}`.
- The front door: `GET /app/` (owner; `/` redirects to it). Static files embedded in the binary (ADR-0007 amendment 1).

## Responsibilities (M2.1)

Recurring work the owner defines in the policy document (`responsibilities`), reviewed like any policy change:

```json
{"id": "deps-report", "project": "app-a", "objective": "…", "context_class": "internal-private",
 "every": "24h", "offset": "3h", "actions": ["model.invoke"], "resources": ["model:*"],
 "budget_usd": 0.5, "deadline_hours": 1, "max_attempts": 3, "model": "", "suspended": false}
```

- **Validation:**
  - id: 2-40 characters; `conversation`, `research` and `release` are reserved;
  - project: must hold a grant;
  - `every`: 1 h to 744 h; `offset` below `every` (periods count from the Unix epoch, UTC);
  - deadline: at most one period; budget: at most $100.
- **Runs:**
  - Each period gets at most one assignment, `<id>-<yyyymmdd-hhmm>` (origin `responsibility:<id>`).
  - Its trigger fingerprint names the period, so restarts and repeated passes can't double it.
  - No run starts while the previous one is live; the skip is audited (`responsibility.skipped`).
  - A period missed by more than min(every/2, 6 h), usually downtime, is skipped and audited (`responsibility.missed`), not replayed.
  - A run that stops at its budget, the gateway's cap, the provider's limit or its step limit waits for the owner, who raises the limit or replies: until min(every/2, 72 h) from when it stopped. An alert-triggered run keeps its own deadline. When the wait lapses the run fails, and its reason says why it had stopped.
  - The per-origin rate limit still applies.
- **Authority:** a responsibility grants nothing. Its actions and resources only narrow the run's scope; every action is decided by grants and rules as for any assignment. Grants may name the responsibility's id.
- **Worker:** a scheduled run gets instructions for unattended work (no questions; end with a report, longer ones as a `report` document) and ends `done` instead of waiting for the owner. What its tools return is recorded before each model call, so a stopped run keeps what it read.
- **Front door:** "Scheduled work" in the side panel lists responsibilities, their next and recent runs, and "Run now". Runs appear in the conversation list marked ⏱.

## Inventory (M2.2)

The living inventory (design §9.2; T-13): entities and relations from Kubernetes and Argo CD lists, normalized
by deterministic code (`internal/inventory`).

- **Entities:** namespace, workload (Deployment, StatefulSet, DaemonSet, CronJob, and static pods: the node's
  own control plane), image (with the running digest from pods), service, ingress, pvc, storageclass,
  argoapp, repo.
- **Relations:**
  - `in`, `runs`, `mounts`, `uses`, `routes`, `deploys` and `source` are observed (read from object fields);
  - `selects` (a Service's labels) and StatefulSet claim names are inferred.
  - When the same link is both read and inferred, the read one is kept.
  - An Argo CD application `deploys` a workload when the workload carries its tracking label, or when the
    application's own resource list (`status.resources`) names it (annotation tracking); only workloads the
    cluster lists are linked.
- **Unknowns:** pods no known workload owns (one-off Jobs) and Services that select nothing are reported,
  never attributed or managed.
- **Freshness:** collections only add and refresh. An entity is `stale` when a later collection read every
  list that produces it and didn't see it (an image: every workload list). A collection that didn't read a
  list claims nothing about what that list produces.
- **Collection:** the in-cluster collector posts to `POST /b/inventory` every 6 hours (see the [broker decision API](#broker-decision-api--broker-listen)).
  The owner can also collect with their own read-only credentials (`scripts/inventory-collect.py`, to
  `POST /api/inventory/collections`). The script drops what is never stored before sending; the control
  plane projects whatever arrives.
- **Worker reads** (`GET /w/inventory`, `GET /w/inventory/relations?id=`; the worker tools `inventory` and
  `inventory_relations`):
  - only for private (or higher) assignments, since the inventory is internal-private;
  - only when the policy allows `inventory.read` on `inventory:site`: the template, a grant and a rule, as
    for any action; denied by default;
  - every decision is audited;
  - familiar's own namespaces are left out, including evidence read in them.
- **Not policy:** inventory is observation. Nothing here grants anything or makes a resource a managed project.

## Resource history (M2.4, ADR-0008)

The control plane collects resource history itself (`internal/history`, ported from the E-07 spike with
its tests).

- **Source:** Prometheus range queries on the control plane's existing metrics path; no Kubernetes API
  permission.
- **Schedule:**
  - every `-history-every` (default 1 h; 0 disables), backfilling from what Prometheus still keeps
    (`-history-source-retention`, default 15 days);
  - a few days per run, then every 5 minutes until caught up; days older than the source are gap records;
  - deferred unless admission is normal or under pressure; the first run waits for admission's first sample.
- **Bounds:** queries, samples, series and time per run.
- **Identity:** stable workloads, using the inventory's ids, from kube-state-metrics ownership:
  - a Deployment's ReplicaSets are its revisions, kept apart;
  - StatefulSets, DaemonSets and static pods are workloads;
  - Jobs and pause containers are skipped.
- **Storage:** migration 9, mergeable daily histograms (memory working set, RSS, CPU), daily facts and
  15-minute cluster aggregates. Pruned daily (365 days for workloads, 180 for the cluster).
- **Cluster requests** count only Pending and Running pods, as the scheduler does: kube-state-metrics keeps
  exporting finished pods' requests. Migration 11 dropped the aggregates collected before this fix, so they
  were collected again as far back as Prometheus kept them.
- **Reads:**
  - owner: `/api/resources/*`;
  - workers: `GET /w/resources/usage` and the worker tool `resource_usage`, private work only, under the
    policy's `history.read` on `history:site` (denied by default, audited), without familiar's own
    namespaces.
- **Right-sizing report** (`/api/resources/rightsizing`, `GET /w/resources/rightsizing`, the worker tool
  `rightsizing_report`):
  - **Method:** ADR-0006 applied to the merged histograms. It sizes memory requests only; limits are never
    changed but are flagged; reductions are stepped; increases are never suppressed; restarts and OOMs
    block reductions; short or sparse history defers.
  - **Values:** the endorsed ones, each overridable in the policy document's `data.rightsizing`
    (`margin`, `peak_margin`, `floor_mib`, `max_step_down`, `min_change`, `min_days`, `min_coverage`,
    `cycle_days`, `short_history_margin`).
  - **Criticality:** from the [endorsement](#inventory-endorsement-m23) facts; a workload without a
    criticality is "unendorsed" (proposal-only), and familiar's own are excluded.
  - Proposals never apply themselves, and freed requests aren't Familiar's (T-23).
  - Static pods are excluded (kubelet-managed: never scheduled or evicted, so a request would only take
    schedulable room); their rows keep the measured use, and the history and usage reads are unchanged.
  - `?format=compact` gives the proposals as rows of Mi figures (about a third of the JSON); the worker tool
    always uses it, since every later model call carries the result again.
- **Patches (M2.5)** (`GET /api/resources/patches[?days=&workload=&action=]`, `GET /w/resources/patches`, the
  worker tool `rightsizing_patches`, which needs a workload prefix): each increase and decrease rendered by code as a strategic-merge patch of
  the container's memory request only, with the live request and limit and the Argo CD application, repository
  and path from the inventory. Notes flag proposal-only changes, QoS changes and a limit below the new request
  (the limit is never patched). Static pods and other kinds without a GitOps object are listed under `skipped`
  with why, and so are containers the inventory doesn't list in the pod template (init containers, sidecars) and
  proposals the live request contradicts (it changed after the history window, which ends at midnight); a
  live request that merely differs from the history is flagged. Nothing applies a patch; the owner applies it through the source repository. The worker route needs
  both `history.read` and `inventory.read` (it carries inventory facts) and never shows familiar's own.
- **Evidence only:** nothing here reaches policy, admission or grants (H11).

## Inventory endorsement (M2.3)

The owner's curated facts about what the inventory observed (migration 10):

- **Keys and values:**
  - `criticality`: low, medium, high, protected or excluded;
  - `management`: managed, observe-only or unmanaged;
  - `protected`: true or false.
- **Subject:** an inventory id, or `namespace/<ns>` for everything in it. An entity's own fact beats its
  namespace's.
- **Proposals:** GIDEON proposes (`POST /w/inventory/endorsements`, the worker tool
  `propose_classification`) under the same gate as reading the inventory, never about familiar's own
  namespaces, at most 200 waiting. The owner accepts or rejects in the front door ("Waiting for you").
- **Supersession:** accepting a fact supersedes the previously accepted one; history is kept. Collections
  never write here.
- **Use:** the right-sizing report takes criticality from these facts:
  - familiar's own namespaces and "unmanaged" are excluded;
  - protected resources are proposal-only;
  - no criticality means unendorsed, which is proposal-only too.
- **Drift:** `GET /api/inventory/drift` (and `GET /w/inventory/drift`, the worker tool `inventory_drift`,
  under the inventory gate) lists endorsed subjects that are missing or stale, and namespaces with no
  criticality or management fact. The Site view shows it.
- **Grants nothing (S-20):** "managed" makes a resource eligible for proposals, never permitted; policy
  decides every action.

## Alert intake (M4.1, ADR-0013)

Alertmanager routes warning and critical alerts to `POST /b/alerts` (in-cluster only). An alert-triggered
responsibility (`on_alert` in the policy: `severities`, `exclude_alertnames`, `cooldown`, `per_day`) turns a
matching new or re-fired alert into one report-only run:
- deduplicated per alert fingerprint for the cooldown;
- one run at a time, capped per 24 hours;
- never for alerts about familiar itself.

The alert reaches the run as an untrusted `evidence` entry written with the assignment.

## Builds (M3, ADR-0014)

A build is an assignment with a repository from the policy's `repos`, a base branch, owner-set success criteria and
verification commands. The builder (a worker in its builder profile) works on the branch `familiar/<assignment>`
through the forge broker and offers a commit (`POST /w/candidate`). After it finishes, a fresh verifier pod fetches
exactly that commit with a fetch-only token in its fetch step and runs the owner's commands with no credential; the
kubelet's exit code is the verdict. A failure returns to the builder as untrusted evidence (corrections bounded); a
pass becomes a pull request through the forge broker's propose role (or completes, for `no_pr` builds). Evicted
verifiers restart without a verdict.

Before the commit is offered, a separate agent in the builder's sandbox reviews the change for bugs and security
problems ([ADR-0027](../decisions/0027-review-before-merge.md)). Findings of high severity go back to the builder once. A
change to documentation only, or to version numbers only, isn't reviewed. The review is stored with the candidate and
decides nothing; the pull request says how many findings there were, never what they are.
`FAMILIAR_BUILD_REVIEW=0` in the builder image's environment turns reviews off.

| Endpoint | |
|---|---|
| `POST /api/assignments` with `build: {repo, base_branch, criteria, verify[], effort?, no_pr?}` | Start a build (class must be the repo's). `effort` overrides `-build-effort` for its first try |
| `GET /api/builds`, `GET /api/assignments/{id}/build`, `GET /api/repos` | Builds, one build (with `verification`, the verifier's output tail, the candidate's `review` and, once the pull request opened, its diff `pr_diff`: untrusted text, capped at 256 KiB; migration 19), buildable repositories (with default checks per toolchain) |
| `GET /api/build-proposals`, `POST /api/build-proposals/{id}/decide` | Builds GIDEON proposed (`POST /w/build-proposals`), each with `conversation_class`, the proposing conversation's class; `{approve, objective?, criteria?, verify?, budget_usd?, deadline_hours?}`: approving creates the build (`build-<proposal>`), in the proposing conversation's thread. Above the repository's class, the approval releases the text and is audited `release.decided` |
| `POST /api/assignments/{id}/changes` | `{id, changes, budget_usd}`: a follow-up build making the owner's changes on a completed build's pull request: the same repository, criteria, checks and model, on the same branch, with the policy checked again. 201 `{id, state, branch}`. Audited `build.changes_requested` |
| `POST /api/assignments/{id}/retry` | `{id, resume?}`: a new build for a failed or cancelled one, with everything read from the old build, in its thread. It starts from the base branch, or, with `resume`, continues on the old build's branch from the work it saved. Audited `build.retried` |
| `POST /b/build` | For the forge broker: what a builder's or verifier's token may fetch or push |
| `POST /b/repos` | For a broker whose domain includes `repo.read` (ADR-0020): without a token, every GitHub repository in the policy (what the broker keeps a copy of); with an execution's broker token, those it may read now (evaluated, nothing read; a listing naming a higher-class repository raises the execution's class first) |

## Deployments (M4.3, ADR-0016)

A verified pull request on a repository with a `deploy_app` (Gitea only) becomes a deployment the owner approves by
its fingerprint (repository, PR, base and head commits, app, diff, observation window). Each scheduler pass moves an
approved deployment one step: preconditions re-checked (PR open at the approved head, base unmoved, app Synced and
Healthy, not suspended) → merge at exactly that head → sync the Argo application to exactly the merge commit (never
prune) → Synced and Healthy for the window → `succeeded`. Degraded, failed or not converged → Argo rollback to the
previous revision → `rolled_back`, the repository's deployments suspended, a revert build opened; a rollback that
doesn't recover → `failed`, every deployment suspended. Under the repository's `deploy_authority: "A3"` (owner's
policy only) a deployment starts approved by the policy, with every other safeguard; while suspended it needs the
owner again.

| Endpoint | |
|---|---|
| `GET /api/deployments` | Deployments and suspensions |
| `POST /api/deployments/{id}/decide` | `{approve, fingerprint}`: only the exact effect |
| `POST /api/deploy-suspensions/{scope}/resume` | Resume a repository's (or `*`) deployments |
| `GET /api/promotion-evidence` | Per deployable repository, from Familiar's own records (M5.3) |
| `GET /api/watched-rollouts` | Rollouts the owner deploys by merging, which Familiar watches ([ADR-0021](../decisions/0021-change-threads.md) §7, the Watch tier): the app, the merge, and what Argo CD reported. Read only: Familiar never merges or syncs these |

## Skills (M5.1, ADR-0017)

Immutable versions of skills and runbooks. GIDEON proposes (`POST /w/skills`); the owner approves an exact version
(its digest), rejects or revokes; a worker's `use_skill` (`POST /w/skills/use`) pins the project's current approved
version to its assignment. Every broker decision for that assignment checks its pinned skills: a revoked version
starts nothing new, and declared capabilities narrow the actions (never widen).

| Endpoint | |
|---|---|
| `GET /api/skills` | Versions by status |
| `POST /api/skills/{name}/{version}/decide` | `{approve, digest}` |
| `POST /api/skills/{name}/{version}/revoke` | |

## Conversation threads (ADR-0021)

A conversation keeps the builds it proposed, their follow-ups and retries together: its thread. GIDEON proposes next
steps in it; the owner decides each one.

| Endpoint | |
|---|---|
| `GET /api/assignments/{id}/thread` | The conversation's builds, each with its state and pull request status as the watcher last saw it |
| `POST /w/thread-proposals` | Worker: `{kind, build?, title, body, why?}`. `changes`: a follow-up build on the pull request of a completed build of this conversation (`body` is the change). `owner_action`: something only the owner can do (a CI workflow, a repository setting), written out exactly; names no build. `tag`: a release tag `vX.Y.Z[-pre]` (`body`) on the merge commit of a merged build of this conversation, refused if the checks after the merge failed. At most three pending per conversation. Audited `thread.proposed` |
| `GET /api/thread-proposals[?status=]` | Proposals, newest first |
| `POST /api/thread-proposals/{id}/decide` | `{decision, body?, budget_usd?}`: `approve` a `changes` proposal (starts the follow-up build with the owner's edited text and spending limit) or a `tag` (creates the tag through the deploy role's release credential; 501 when none is configured: create it yourself, then mark it done); `done` for an owner action the owner carried out; or `reject`. 409 once decided. Audited `thread.decided` |
| `POST /w/ci-log` | Worker: `{build, check_run}`: the log of a check the watcher saw fail on a pull request of this conversation's thread, if policy allows `forge.ci.read` on the repository. Untrusted text of the repository's class, bounded |

## Work time and waiting (ADR-0022)

A build has two clocks: its work time (`-build-work-time`, counted only while it holds compute; the owner raises it
with `POST /api/assignments/{id}/worktime`) and the lifetime of the owner's last approval or message
(`-approval-lifetime`). Running out of work time suspends a build; it doesn't fail it. When Familiar itself is at
fault (a restart, a lost worker, no room on the node), the owner's work waits and picks up again instead of
failing, and a resume note records where it stopped.

## Home and notifications (ADR-0023)

Home is built in the front door from the lists above. Phone notifications use Web Push:

| Endpoint | |
|---|---|
| `GET /api/push/key` | The push key's public half; 501 when notifications aren't set up (no `-push-key-file`) |
| `POST /api/push/subscribe` | `{endpoint, label}`: a device's subscription; the endpoint must be an https URL on a known push service. Audited `push.subscribed` |
| `POST /api/push/unsubscribe` | `{endpoint}`. Audited `push.unsubscribed` |
| `GET /api/push/latest` | What a notice shows. A notice carries no content: the device asks this, after sign-in, and the answer holds counts only ("GIDEON needs you: 3 things wait for you", scheduled runs that failed, or builds that ended) |

A device gets a notice when something new needs the owner, the owner's work finished or stopped, or scheduled work
stopped or failed (not when it completes) (audited
`push.sent`; a subscription the push service reports gone is removed, `push.gone`).

## Site map (ADR-0024)

The inventory's network policies (`networkpolicies`, `ciliumnetworkpolicies`) become `reaches` relations: what a
policy allows, not traffic seen. Ingress rules give edges from the peer to the policy's workloads; DNS to kube-dns
is left out. A rule with no peers, or a namespace selector of `{}`, allows everyone: those become relations with the
outside entities `anywhere` and `any namespace`. A peer the selectors can't place (match expressions, Cilium
selectors on namespace labels, `toServices`, `toGroups`, multi-spec policies) is noted as unknown, never dropped. The owner reads the map through
`GET /api/inventory/graph`, `GET /api/inventory/entity` and `GET /api/inventory/impact` (Owner API above). GIDEON
reads `GET /w/inventory/neighbors?id=[&depth=2]` (the worker tool `inventory_neighbors`): everything within one or
two relations of an entity, at most 200 relations, with Familiar's own namespaces hidden as in every worker read.

## Model classes (ADR-0026)

- Policy: `"models": [{"class": "opus", "versions": [{"id": "...", "about": "..."}]}]`, oldest first; the first class
  is the default. In a grant, the resource `model-class:opus` stands for exactly the listed versions.
- `GET /api/models`: the versions offered, and per class the `active` one and any newer `offer` not yet decided.
- `POST /api/models/{class}` with `{"version", "newest"}` (owner): what new work uses. `newest` is the newest version
  the page showed; 409 if the policy lists a different one now. Audited as `model.chosen`.

## Another project's records (ADR-0025)

A conversation reads only its own project. GIDEON asks to see another; the owner decides.

| Endpoint | |
|---|---|
| `POST /w/access-requests` | Worker, from a conversation only: `{project, why}`. The card text says what approving would let the conversation read (repositories, confirmed notes) and what it still couldn't, with the reason; the control plane writes it from the policy, not GIDEON. One pending request per project; refused for its own project or an unknown one. Audited `access.requested` |
| `GET /api/access-requests[?status=&conversation=]` | Requests; one left pending when its conversation ends is moot (not listed, not decidable) |
| `POST /api/access-requests/{id}/decide` | `{approve: true|false}`. Approved, that conversation alone reads the other project's repositories and notes until it ends; reading a repository of a higher class raises the conversation's class. Audited `access.approved` or `access.rejected`; reads under it `access.used` |
| `POST /api/access-requests/{id}/remove` | `{}`: withdraws an approval before the conversation ends. Audited `access.removed` |

## Site health (front door)

`GET /api/site/health` (owner): the admission reading the scheduler and policy decisions use: `state` (`normal`,
`pressure`, `degraded`, `stale`), and when there is a reading `memory_requested_frac`, `memory_used_frac` and
`metrics_age_seconds`. Read-only; it makes no cluster call of its own.
