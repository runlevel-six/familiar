# familiar — Design and implementation specification

*This design was called "v3" while it was built alongside the first two; the name was dropped on 2026-12-14
(see [the rename record](records/rename.md)).*

**Status:** Implemented as of 1.0.0, except M5.2 (integrations), deferred to the first release after 1.0. This design stays the reference for intent; where the code differs from it, [the threat model](threat-model.md) and the [ADRs](decisions/) record how.  
**Revision:** 1.1 — 2026-12-12 (owner-approved amendments: see §17)  
**Audience:** Owner, coding agents, maintainers, security reviewers.  
**Companion input:** Owner-maintained private site profile (`site-profile.md`, maintained separately).  
**Terminology:** Familiar is the platform; GIDEON is the persistent logical assistant (Generally Intelligent Daemon, Exceptionally Organized & Nosy); the front door, served by the control plane, is the user-facing interface (earlier revisions called it Sanctum, the v2 interface it replaced).

> This began as the handoff specification, written before the implementation existed. The coding agent must inspect the current Familiar repository, manifests, tests, and design history before modifying them. Preserve existing working security boundaries unless a replacement has been demonstrated to meet or exceed the applicable invariants. Do not commit private site data into a public repository.

## 0. How to use this document across coding sessions

Treat this document as the normative design baseline, subject to owner-approved amendments. `MUST`, `MUST NOT`, `SHOULD`, and `MAY` have their conventional requirements meanings. Stable IDs identify requirements (`R-*`), invariants (`S-*`), decisions (`D-*`), experiments (`E-*`), milestones (`M*`), and acceptance cases (`T-*`). Do not renumber them when revising the design. Mark superseded IDs explicitly.

### 0.1 Required repository records

At the beginning of M0, establish or adapt the following files to the existing repository conventions. Do not create duplicate sources of truth if equivalent files already exist; record the actual locations in the implementation ledger.

```text
 docs/design.md              # this specification, with approved amendments
 docs/records/progress.md    # durable implementation ledger and session handoff
 docs/decisions/             # architecture decision records (ADRs)
 docs/records/evaluation/    # test plans, experiments, measurements, sanitized results
 docs/threat-model.md        # evolving detailed threat analysis and test mapping
```

The public repository may contain generic design and test fixtures only. Site-specific implementation records, real operational results, identities, hostnames, private repository mappings, IPs, logs, credentials and sensitive artifacts belong in a private, access-controlled destination. The owner supplies that destination. Do not paste the private site profile into public prompts, issues, commits or test fixtures.

### 0.2 Session protocol for the implementing agent

1. Read this design, `progress.md`, relevant ADRs, and current code. Inspect `git status`, recent commits, branch, and existing tests; preserve unrelated owner changes.
2. Select the next incomplete, dependency-ready work item from the ledger. Read its requirement IDs and acceptance cases. Keep one bounded objective per implementation session where practical.
3. Verify assumptions against repository code, actual dependency versions and official documentation. Record evidence rather than relying on this document for volatile library capabilities. Do not silently replace architectural choices or security boundaries.
4. Implement a small vertical change, add tests, run available checks, and report what actually passed. Do not claim tests were run if they were not. Use synthetic fixtures for security testing; do not probe real third-party systems or production resources without authorization.
5. Update `progress.md` in the same change: status, commits or working-tree state, tests/evidence, deviations, blockers, next concrete action. Add ADRs for material decisions. Record unresolved alternatives instead of treating them as agreed.
6. Stop at a true owner decision, missing access, or an unsafe migration. Otherwise continue with the next dependency-ready work item if the session allows. Never turn a provisional technology preference into an irreversible migration without evidence.

Use the statuses `not-started`, `in-progress`, `blocked`, `implemented`, `verified`, `accepted`, `superseded`. `implemented` means code exists; `verified` requires recorded acceptance evidence; `accepted` requires owner acceptance when the milestone has an owner gate. Do not equate these. A milestone cannot be verified while any mandatory acceptance case remains unverified. Security regressions reopen affected milestones.

### 0.3 Definition of done

A work item is done only when code, configuration, tests, operator documentation, upgrade/recovery notes (when applicable), and ledger evidence are consistent. A milestone must demonstrate its user-facing workflow and applicable negative security tests. No milestone may defer an enforcement boundary that its enabled capabilities depend on. Feature flags are acceptable only if disabled by default, enforced outside the model, and tested.

## 1. Product intent

### 1.1 Problem statement

Familiar's earlier iterations pursued a highly untrusted assistant with rigidly separated roles, manual handoffs, narrow tools and many approvals. Useful security controls emerged, but the operational cost of using the system defeated its purpose. V3 adopts a different product model: a **constrained engineering employee**, not an unrestricted administrator and not a workflow that requires the owner to act as orchestrator.

GIDEON should perform useful work independently within assigned duties, take delegated assignments, and collaborate with the owner as an engineering sounding board. The owner accepts imperfect analysis, code and bounded recoverable mistakes. The owner does not accept unauthorized access, disclosure, privilege escalation, material damage to protected systems, or jeopardizing personal/family safety or external service accounts.

**Trust GIDEON to exercise granted authority; never trust it to establish, expand, or enforce its own authority.** Assume any model, tool output, generated program or prompt can behave adversarially. Measure containment by what a successfully compromised agent can accomplish, not how rarely it is compromised.

### 1.2 Two roles, one identity

| Role | Engineering partner | Engineering associate |
|---|---|---|
| Purpose | Improve the owner's technical decisions | Reduce routine engineering workload |
| Work | Research, challenge assumptions, explore architecture, produce scopes of work | Investigate, implement, test, maintain, deploy within policy |
| Interaction | Interactive, iterative conversation | Assigned, scheduled, event-driven and proactive work |
| Model preference | High-quality reasoning, technical depth | Reliable tool use, coding, economical triage, escalation when needed |
| Outcome | Evidence, alternatives, trade-offs, decision records | Verifiable artifacts, PRs, reports, health checks, remediation |

Both roles share the logical identity, appropriately scoped knowledge, authorized project context, and owner relationship. They need not share the same model, agent engine, process, execution loop, or session. Persistent identity and state belong to Familiar, not a model vendor or runtime.

### 1.3 Requirements and exclusions

| ID | Requirement |
|---|---|
| R-01 | Single conversational front door. The owner can discuss ideas, delegate work, ask for updates and review decisions without manually selecting worker profiles or relaying artifacts. |
| R-02 | Research and solution design: inspect permitted sources, compare alternatives, cite evidence, identify uncertainty, and produce actionable scopes of work. |
| R-03 | Implement a scope authored by the owner, GIDEON or an external agent; provenance does not confer authorization. Iterate, test, independently verify, and prepare a reviewable result. |
| R-04 | Inspect the cluster, diagnose operational issues, correlate metrics and logs, propose remediation and execute only authorized changes. |
| R-05 | Deploy and maintain assigned applications via controlled GitOps with verification and recovery. |
| R-06 | Support durable standing responsibilities, scheduled/event-driven work and owner-delegated assignments. |
| R-07 | Support local and approved frontier models with workload-specific roles, destination-specific data policy and no unauthorized fallback. Local inference is optional initially. |
| R-08 | Enforce access, egress, approvals, resources, and credential boundaries outside model-controlled Markdown, prompts, scripts and runtimes. |
| R-09 | Persist conversation, assignment state, scoped knowledge, skills and artifacts across worker, model and pod restarts. |
| R-10 | Support human-gated promotion of capabilities, skills, runbooks and persistent integrations. |
| R-11 | Onboard from a curated site profile plus permitted discovery; maintain a living inventory and propose corrections for endorsement. |
| R-12 | Perform evidence-based application resource right-sizing as the first substantial operational assignment; initial changes require approval. |
| R-13 | Protect cluster capacity and availability independently of the agent, including when responding to a degraded cluster. |
| R-14 | Protect external service accounts and resources from prohibited automation, excessive requests, spend, unauthorized authentication and other known service restrictions. |
| R-15 | Make approved operations, evidence, audit, denial and approval state inspectable; use meaningful notifications rather than routine chatter. |
| R-16 | Deliver incremental, operable vertical slices sized for a home Kubernetes cluster; capture transferable enterprise design lessons without requiring an enterprise-scale platform. |

Non-goals for initial v3: general-purpose multi-agent marketplace, generalized workflow language, automatic self-granting, automatic confidential-data declassification, unrestricted browser or administrator access, autonomous changes to Familiar's security plane, node-failure HA on a single node, multiple production coding runtimes, vector database, warm sandbox pools, custom Kubernetes scheduler, complete CMDB, or local inference hardware acquisition. These are not reasons to block a useful first release.

## 2. Architectural decisions

| ID | Decision | Status |
|---|---|---|
| D-01 | One logical GIDEON; separate execution contexts by capability and trust, not user-visible personalities or workflow phases. | Agreed direction |
| D-02 | Deterministic control plane and capability brokers are the authorization boundary; runtime prompts are not. | Agreed |
| D-03 | Standing and task-scoped grants; consequential approvals; hard denial for prohibited operations. | Agreed |
| D-04 | Distinguish initiative, action authority, data destination and resource safety as independent policy dimensions. | Agreed |
| D-05 | Private context allowed at explicitly approved model endpoints by category; arbitrary web and public forge destinations are not equivalent to trusted processors. | Agreed |
| D-06 | Curated private site profile plus deterministic discovery plus human endorsement; discovered facts never grant rights. | Agreed |
| D-07 | Resource optimization responsibility separate from admission; first operational assignment is inventory and evidence-based right-sizing. | Agreed |
| D-08 | Learn facts autonomously; human approval before adopting persistent skills or installing persistent integrations; separate grants from approval. | Agreed |
| D-09 | GitOps is the deployment path, preserving site conventions and protections; direct writes only through explicitly approved narrowly scoped remediation operations. | Leading design; owner review of concrete scopes |
| D-10 | Modular Go control plane, existing brokers, Kata, Cilium, Sanctum (v2; replaced by the front door) and model-gate as reuse candidates. | Leading implementation |
| D-11 | CEL as preferred common expression language; embedded `cel-go` leading application authorization candidate; native admission CEL plus Kyverno where justified; no default OPA + Kyverno duplication. | Resolved by ADR-0002 (owner, 2026-12-12): declarative policy document with generic Go predicates; CEL kept as a tested alternative; native admission CEL unchanged |
| D-12 | Evaluate durable execution and sandbox management before choosing; preserve existing Jobs as baseline. | Durable execution resolved by ADR-0005 (narrow persisted controller); sandbox management still E-04 |
| D-13 | Reuse agent runtimes; Pydantic AI reasoning candidate, Goose baseline, OpenHands challenger; ACP where useful, not internal authority. | Provisional, E-01 |
| D-14 | Lightweight durable storage; SQLite on owner-provisioned NVMe or existing PostgreSQL; filesystem artifacts initially; no new storage service without need. | Resolved by ADR-0004 (owner, 2026-12-12): SQLite (ncruces) in the control plane on local NVMe |
| D-15 | Default to conservative initial authority; promotion is human-controlled per operation and resource. Safety rules may automatically suspend authority. | Agreed |

Technology names in provisional decisions are candidates, not mandatory implementation dependencies. Resolve experiments into ADRs with version, evidence, failure modes, resource cost and migration implications. Do not assume earlier Familiar design documents describe the current implementation.

## 3. Threat model and security invariants

### 3.1 Protected interests and accepted risk

Protect personal and family information and physical safety, home network and infrastructure, application data and availability, private source/deployment information, credentials, storage/backups, external accounts and provider terms, spending and cluster capacity, and Familiar's own enforcement infrastructure. Protect against both deliberate abuse and incorrect autonomous action.

Accept bounded incorrect advice, inefficient investigations, failed builds, bad code in a sandbox, and recoverable mistakes within explicitly delegated low-criticality applications. Do not treat all internal information as confidential or all mistakes as access-control failures. A successful prompt injection may still generate bad recommendations, malicious code or consume the permitted budget; security depends on containing those effects. No claim of absolute isolation or zero disclosure is made.

Threat actors include malicious web pages, repository content, dependencies, issues, logs, alerts, stored memory, model output, compromised runtimes and generated workloads. Trust the owner, correctly configured Kubernetes/node and isolation infrastructure, approved control-plane/broker code, policy inputs, and explicitly approved data processors within their documented contract. Compromise of the host/kernel, trusted broker, provider, or owner identity is a residual threat; defense-in-depth, minimal privileges and auditing reduce but do not eliminate it.

### 3.2 Normative invariants

| ID | Invariant (MUST hold whenever applicable) |
|---|---|
| S-01 | Default deny; policy errors, unknown/missing attributes, unavailable approval state and unauthenticated callers fail closed. Model instructions cannot grant permissions. |
| S-02 | Callers cannot forge identity, project membership, assignment, resource scope, classification, verification results, approval, or health attributes. Trusted services construct these from authenticated identities and authoritative records. |
| S-03 | All privileged actions and external transfers are mediated by enforcement points. No raw credentials, unrestricted service accounts, host access, direct provider keys or bypass network paths in model-controlled contexts. |
| S-04 | Effective authority is the intersection of human-managed grants, assignment/responsibility scope, execution template, skill/integration constraints, action policy, and current safety state. A task, skill, memory or discovered resource cannot expand it. |
| S-05 | An approval binds to the authenticated approver, exact action, destination, resource identity, immutable artifact digest or equivalent preconditions, scope, expiry and policy version. Revalidate immediately before effect; changed inputs invalidate approval. Revocable and replay-resistant. |
| S-06 | The agent cannot edit its own live security policy, credentials, RBAC, enforcement code, trusted templates, audit storage, grant rules or approval registry. Proposing source changes is not installing them. No normal assignment overrides hard denial. |
| S-07 | Information flow is checked at every relevant boundary, not just web access. Labels derive from trusted sources and propagate conservatively into derived context/artifacts; no agent-controlled relabeling or automatic downgrade. |
| S-08 | Private-to-public communication, including indirect handoffs, is denied absent an explicit trusted release or preauthorized constrained projection. DLP and model redaction are supplemental, not proof of confidentiality. |
| S-09 | Untrusted execution is isolated; generated code and dependency installers have no broader permissions than their assigned context. Resource, volume, network and identity restrictions apply to subprocesses and descendants. |
| S-10 | Containment extends to agent-deployed workloads and build/CI pipelines. No privilege escalation through workload creation, GitHub Actions, Argo resources, operators, secret mounts or network connectivity. |
| S-11 | Resource admission, concurrency and budgets are enforced independently of the agent; agents cannot obtain capacity by overriding quotas, safety margins, priorities or unrelated workload allocations. |
| S-12 | Privileged side effects use idempotency/preconditions and reconciliation. On uncertain outcome, inspect state before retry. Never assume exactly-once external effects. |
| S-13 | Audit records originate from enforcement points, not model self-report. Agent cannot alter/delete them. Sensitive audit payloads are access-scoped; credentials are never logged. |
| S-14 | Working memory, logs, discoveries, third-party instructions and even approved skill content remain untrusted for authorization. Only trusted policy sources establish authority. |
| S-15 | Service access uses explicitly permitted account, API/interface, methods, destination, limits and authentication. No bypass of access restrictions or unapproved scanning, scraping, purchases or account creation. |
| S-16 | No model fallback, external search, publication, telemetry or debugging export may silently cross a destination policy. Fail or defer if no eligible model is available. |
| S-17 | Cancellation/revocation stops new effects, revokes execution grants, and terminates or fences worker execution. Already committed external effects are recorded and reconciled, not presumed undone. |
| S-18 | Independent verification uses trusted test definitions and isolated inputs; agent-authored verification is supplemental, and a passing test cannot expand authority. |
| S-19 | Protected state is recoverable after pod/node restart within the site's actual durability guarantees. Backups are consistent and restore-tested; node failure HA is not promised. |
| S-20 | New or unidentified resources are not automatically managed. Unknown sensitive data or destinations are classified conservatively and withheld pending resolution. |

### 3.3 Trust and execution boundaries

```mermaid
flowchart TD
 U[Owner / Sanctum] --> C[Trusted Familiar control plane]
 C --> P[Policy evaluator and authoritative records]
 C --> W[Durable assignment scheduler]
 C --> K[Context and artifact service]
 W --> G[General reasoning context]
 W --> B[Isolated builder context]
 W --> H[Protected investigation context]
 G --> X[Capability enforcement points]
 B --> X
 H --> X
 X --> M[Model gateway]
 X --> I[Infrastructure read broker]
 X --> F[Forge and GitOps brokers]
 X --> R[Research / package / service adapters]
 X --> K
 C --> A[Protected audit sink]
 X --> A
```

Logical relationships, not a flat network topology. Workers have only specific authenticated broker endpoints allowed by their template. A sandbox may be general or protected; isolation and data trust are orthogonal. Brokers with distinct privileges use distinct service identities/process boundaries; a shared codebase does not imply a shared broad credential. The owner UI/API authenticates user actions and enforces CSRF/session protections; model output cannot impersonate an owner approval. Sanitize displayed untrusted content, disable active markup and do not automatically execute links or snippets.

## 4. Information flow and model access

### 4.1 Data classes and destinations

| Class | Examples (generic) | Local approved model | Approved frontier API | Untrusted/public destination |
|---|---|---|---|---|
| Public | Public source and docs | Allow | Allow | Allow, subject to service rules |
| Internal-shareable | Approved generic technology facts, projected diagnostics | Allow | Allow | Allow within explicit shareable policy |
| Internal-private | Private code, unreleased designs, private operational configuration | Allow | Allow for approved processors | Deny |
| Confidential | Personal info, detailed topology, exploit-relevant logs, application data | Explicit category/resource grant | Explicit provider/category grant | Deny |
| Restricted | Passwords, tokens, keys, recovery secrets, enforcement credentials | No model access | No model access | Deny |

Local is a destination, not blanket access: it still requires resource permission and appropriate retention/egress isolation. Some confidential information is unnecessary for any model and should never enter a model context. Site profile is private by default; only owner-approved or deterministically projected shareable facts enter public contexts. Private repository content cannot inherit a public label because the related source project is public. Source-level restrictions, projections and data minimization are preferred to output filters.

The model gateway maintains approved endpoint/account/authentication, eligible classes/categories, retention settings where supported, provider terms, rate/cost limits and enabled roles. A paid consumer subscription alone is not an authorization for programmatic automation or assurance about data treatment. Verify supported interfaces and terms before enabling any provider. No keys in model prompts or worker environments. Hosted tool execution, web grounding and provider-managed file/search features are external destinations and require separate approval or disabling.

### 4.2 Context isolation and release

Treat a session/context as having the join of labels of everything it has received, including prior conversation, memory, files, logs and model results. A trusted context manager constructs the package and records provenance; persist labels on summaries, cache, transcripts, artifacts and checkpoint references. Unknown provenance is conservative. For scoped contexts, do not supply an entire conversation containing unrelated private facts. Never rely on a model to honestly report which data it used.

A private reasoning context cannot submit arbitrary search queries, URL paths, headers, PR titles, comments, branch names, package identifiers or free-text job descriptions to a public worker or public service. This includes seemingly harmless HTTP GET and DNS lookups. Use owner-authorized text releases bound to exact content/destination, or trusted predefined projections/templates with constrained inputs and output policy. Public research workers receive only shareable inputs. Research results can flow into private analysis as untrusted evidence, but not the reverse without an authorized release. Prevent covert channels to the practical extent of the threat model: constrained operation selection, rate/size budgets, no unnecessary public identifiers, controlled error and timing behavior; do not claim complete noninterference.

Example: a public-code worker receives the public repository and explicitly shareable scope. A separate private deployment worker receives the public build artifact digest, private deployment repository and site facts. It can produce a private deployment PR, not publish arbitrary public content. If a private observation must inform a public bug report, a trusted release process is required. This is the automated equivalent of Familiar's prior public design/private deployment-note distinction.

### 4.3 Model routing

Use named roles (`architecture`, `conversation`, `triage`, `investigation`, `implementation`, `verification`, `classification`) rather than model names in tasks. Model choice depends on allowed destinations, role capability, cost, latency and availability. Interactive architecture should favor high reasoning quality; routine triage should favor reliable inexpensive tool use. Escalation may be driven by failed verification, contradictory evidence or bounded retries, not solely self-rated confidence. Reserve estimated spend before concurrent requests, enforce token/request limits, reconcile actual usage, and bound possible overrun. No unauthorized fallback. Prefer deterministic code for scheduling, metric aggregation, inventory and routine checks.

## 5. Authorization and governance

### 5.1 Independent initiative and authority

| Initiative | Definition |
|---|---|
| I0 | Owner-assigned only |
| I1 | Predefined scheduled/event-triggered responsibilities |
| I2 | Independently investigate detected problems and recommend |
| I3 | Independently identify improvements and prepare solutions |

| Authority | Definition |
|---|---|
| A0 | Observe, analyze, recommend |
| A1 | Prepare code, tests, changes and permitted PRs |
| A2 | Execute exact approved effect |
| A3 | Execute defined effect autonomously within standing grant |

Labels are UX/policy shorthand, not blanket cumulative permissions. Explicit action/resource grants are authoritative. Initial deployment is provisional: favor I0/I1; allow I2/I3 for assigned resources where investigation/preparation is safe; exclude Familiar's security plane and protected resources. Goal is A3 for explicitly delegated public-code/low-criticality application operations, not every public repository or every action. The owner's earlier four levels of autonomy are represented by these independent dimensions.

Standing grants may cover public research in shareable contexts, design, authorized reads, sandbox work, verification and permitted PR creation. Task-scoped grants specify objective, resources, operations, deadline, data limits and budget. Approval is needed for effects outside existing grants, including initial merges/deployments, new protected integrations, permanent skills and information releases. Hard-denied actions require separate owner-managed policy administration, not an ordinary approval dialog. Authorization cannot depend solely on a model's semantic classification of an action as harmless.

### 5.2 Policy decision contract

Use a versioned typed schema, trusted canonical resource IDs (not ambiguous names), and an authenticated execution identity. Broker builds the request from authoritative facts. Policy evaluation is pure relative to supplied trusted inputs; side effects happen only after the decision and preconditions are checked. Separate decisions: `allow`, `require_approval`, `deny`, `defer` (resource/state unavailable). Deny overrides; no match denies. Unknown or error denies or defers without effect. Infrastructure admission independently validates workloads even if broker authorization allows them.

Illustrative inputs (not a finalized API):

```yaml
principal: { execution_id: exec-example, project_id: project-example }
assignment: { id: asg-example, responsibility_id: dependency-security }
action: forge.pull_request.merge
resource: { repository_id: repo-example, base_ref: main }
artifact: { digest: sha256:example }
verification: { status: passed, artifact_digest: sha256:example }
policy_version: policy-example
environment: { admission: normal }
```

CEL is a leading expression language, not the complete authorization engine. Trusted Go code owns typed inputs, matching, precedence, approval validation, effect preconditions, policy versioning, evaluation limits and fail-closed behavior. Compile/type-check policies at load, keep last valid policy only under documented safe reload semantics, and never replace a denial with a permissive default. Version and audit policy activation. Evaluate Kyverno Authz Server and standalone evaluation options versus embedded CEL and OPA where appropriate. Kubernetes native CEL and Kyverno enforce infrastructure policies; application evaluation does not replace admission. See E-02.

### 5.3 Promotion and approval UX

Trust is earned per resource/action, not by a global score. Progress from observe to prepare to supervised execute to delegated execute. GIDEON may propose promotion with evidence (successful runs, defects, rollbacks, intervention counts and known limitations), but only owner action grants it. Automatic suspension on policy-defined conditions (failed health check, rollback failure, repeated verification failure, revoked identity, pressure). Restore only by authorized process. Initial approval should be one review of an exact consequential operation with evidence, diff, risks, rollback and scope; never require approval merely to save an internal design document or perform a routine authorized check.

On denial, find an authorized alternative if one exists; report actual blockers and denied actions in audit. Do not repeatedly probe the same denied endpoint or ask the owner to override hard denials. Approval requests are authenticated UI objects, not instructions embedded in model text. Batch independent approvals only if each concrete effect remains identifiable and bound.

## 6. Domain model and durable execution

Use stable opaque IDs, explicit schema versions, timestamps in UTC, and authenticated ownership. Storage and API interfaces must support migration and export. The following entities are the initial domain model, not mandated CRDs. Prefer database records for high-churn conversation and assignment data; human-managed configuration can be versioned in Git.

| Entity | Key attributes and semantics |
|---|---|
| Site | Owner, profile reference/version, policy revision, inventory scope, capacity policy, approved destinations |
| Project | Resource IDs, sensitivity by resource, owners, source/deployment mappings, grants, model roles, budgets, criticality, approved skills |
| Responsibility | Owner-defined objectives, allowed projects, trigger, initiative, action scope, deduplication key, cadence, priority, limits, reporting |
| Conversation | Owner, messages, project/context associations, classification, artifact and assignment references; not an authority source |
| Assignment | Objective, scope, origin (owner/responsibility), parent ID, effective grant, policy version, state, budget, deadline, success criteria, outputs |
| Execution | Assignment ID, attempt, template revision, authenticated identity, context digest/label, runtime and model role, lease, heartbeat, resource reservation |
| Artifact | Immutable ID/digest, content type, classification, producer, provenance, storage reference, retention, access policy |
| Approval | Exact effect fingerprint, artifact digest, target, preconditions, approver, issue/expiry time, status and policy version |
| Skill / integration | Version/digest, code/instructions, dependencies, declared capabilities, tests, classification, owner endorsement, revocation |
| Observation | Entity/resource, field/value, source, evidence, timestamp, confidence/status, expiry, classification |
| Audit event | Trusted actor, assignment/execution, action, resource, decision, policy version, approval ID, effect result, correlation ID, timestamp |

### 6.1 Assignment lifecycle

```mermaid
stateDiagram-v2
 [*] --> Queued
 Queued --> Admitted
 Queued --> Deferred
 Deferred --> Queued
 Admitted --> Running
 Admitted --> Queued: sandbox start failed / backoff
 Running --> AwaitingApproval
 AwaitingApproval --> Queued: approved / revalidate
 AwaitingApproval --> Blocked: rejected / expired
 Running --> Suspended: safety or owner pause
 Suspended --> Queued: eligible again
 Running --> Queued: worker lost / backoff
 Running --> Verifying
 Verifying --> Running: bounded correction
 Verifying --> Queued: correction needs a new execution
 Verifying --> Completed
 Running --> Blocked
 Blocked --> Queued: blocker resolved / revalidate
 Running --> Failed
 Verifying --> Failed
 Completed --> [*]
 Failed --> [*]
 Cancelled --> [*]
 note right of Blocked: Every non-terminal state (Queued, Deferred, Admitted,<br/>Running, AwaitingApproval, Suspended, Verifying, Blocked)<br/>may also move to Cancelled (owner) or Failed<br/>(deadline, exhausted attempts).
```

Implement transition validation, attempt counters, leases/fencing, retry limits, deadlines, cancellation, persisted checkpoints and recovery. Terminal outcomes are Completed, Failed and Cancelled; Blocked is resumable and not terminal. Deferred work does not run an idle model loop. Approval waits hold durable state, not a live Kata worker. Save workspace/checkpoint references if resuming is supported; otherwise restart from durable artifacts with bounded retries. Never grant a new attempt access to another project's stale workspace. Child assignments cannot acquire more authority, data access or budget than parent plus independently approved grants; budget reservations must not be double spent.

Recovery rules (amendment A1, §17):

- **Deadlines and cancellation apply to every non-terminal state.** Termination fences any outstanding execution, revokes further execution authority, releases resources when safe and leaves outstanding external effects to reconciliation. Neither cancellation nor deadline expiry is assumed to undo an already committed effect.
- **Lost workers and failed sandbox starts** may return the assignment to Queued with bounded, backed-off retries. The previous worker is fenced, its outstanding operations reconciled, and orphaned resources cleaned up or accounted for.
- **Blocked** resumes to Queued only after the blocker is resolved and current authorization, resource admission, deadline and budget are revalidated.
- **Failed verification** may return the assignment to Queued for bounded correction attempts; corrected artifacts are independently verified again, and approvals bound to changed artifacts or preconditions become invalid.
- **Retries and resumes never reset** the deadline, replenish consumed budget, expand authority or resurrect expired or revoked grants.
- **Terminal states are final.** More work after Completed, Failed or Cancelled is a new assignment. Reconciliation of outstanding effects and cleanup may continue after the assignment ends.

Trigger ingestion: accept authenticated Alertmanager/collector events, schedules and owner requests. Deduplicate incidents by trusted fingerprint and time window, apply cooldowns and rate limits, correlate repeated alerts, and prevent self-trigger loops. Alert content is evidence, not an instruction. A responsibility grants eligibility to create an assignment, not blanket execution permission. Maintain fair queueing, priority separation, admission and backpressure. Prefer one heavy background execution initially. Limit retries and model escalations.

### 6.2 Side effects and recovery

Use a durable operation ID and outbox or equivalent crash-safe dispatch; record requested effect and preconditions before attempting it. Brokers reconcile uncertain effects (PR already created, commit already merged, Argo already synced) using canonical identity and current state. Use compare-and-set, expected Git head/digest, idempotency keys where supported, and execution fencing. An approval is consumed atomically with effect reservation, not a broad reusable permission. Revocation/expiry prevents future actions even in a resumed worker. Cancellation is cooperative plus enforced by broker and sandbox termination. Do not persist unrestricted secrets or private raw context in workflow histories; use access-controlled artifact references and scoped payloads.

Reconciliation and retry (amendment A2, §17). The governing principle: recover autonomously from ordinary transient failures without unnecessary human intervention, while never weakening authorization, duplicating consequential effects or exceeding budgets.

- **Logical operations and attempts are distinct.** A logical operation has one ID, one authorized effect and immutable inputs; each try is a separate, recorded attempt. A retry continues the same logical operation; it never creates a new one. Requeueing an assignment does not lose completed effects or replay the whole assignment.
- **Reconciliation outcomes** come from trusted, operation-specific broker logic, never from a model's interpretation or an agent's assertion:
  - *Applied*: record the effect; no retry.
  - *Proven not applied*: eligible for retry if every other condition permits.
  - *Indeterminate*: bounded further reconciliation; if uncertainty remains, block the assignment and ask the owner.
  - *Conflict*: no retry; reassess, with new authorization where applicable.
- **"Proven not applied" needs proof,** not just absence: the broker must establish that no earlier attempt can still commit, or that an external idempotency key or atomic precondition prevents a duplicate. An effect that is merely not visible yet is indeterminate.
- **Retry eligibility is defined deterministically per effect kind** by capability and effect policy (trusted configuration), not by the worker. Destructive, irreversible or insufficiently reconcilable operations are not retried automatically by default.
- **Before every retry, revalidate** current policy, revocations, approval expiry, exact effect identity, artifact digest, external preconditions, resource admission and remaining budget.
- **Approvals:** a retry continues the original approved and reserved logical operation; a consumed approval never authorizes another operation. Changed inputs, expired or revoked authorization, or materially changed preconditions require fresh authorization.
- **Audit:** operation identity, attempts, reconciliation evidence, authorization decisions and final outcomes are persisted and sent to the independent audit sink.

## 7. Component architecture and interfaces

### 7.1 Trusted control plane (Go)

Prefer a modular service with well-defined internal interfaces rather than numerous always-on microservices. Separate processes/identities when credentials or trust boundaries differ. Responsibilities: authenticated API, domain registry, policy and approval management, assignment orchestration, resource admission, worker lifecycle, context construction, skill catalog, audit coordination. It should not execute arbitrary model-generated code or possess a general unrestricted cluster-admin token. A model-driven process must not be embedded inside the trusted process or able to access its database directly.

Suggested ports/interfaces (language-neutral contracts; exact signatures chosen during M0):

| Interface | Contract |
|---|---|
| `PolicyEvaluator` | Typed trusted input -> decision, reason, constraints, policy revision; pure and bounded |
| `AssignmentStore` / `WorkflowBackend` | Durable transitions, signals, leases, timers, checkpoints, cancellation and reconciliation |
| `RuntimeAdapter` | Start authorized context, send task/message, stream events, cancel, checkpoint/restore where supported, return artifacts; no grant issuance |
| `SandboxProvisioner` | Select approved template, validate resources, create/observe/terminate execution, report usage |
| `CapabilityBroker` | Authenticate execution, resolve canonical resource, authorize and revalidate, execute bounded operation, audit result |
| `ContextService` | Construct minimal labeled context; enforce read/write and transfer rules, immutable artifact references |
| `ResourceAdmission` | Reserve/release budget, evaluate current cluster state, admit/defer/terminate using trusted metrics |
| `ModelGateway` | Validate context destination and model role, reserve usage, stream provider response, reconcile cost |
| `InventoryCollector` | Scoped read, normalized observed facts and evidence; no permission changes |

External API examples: create assignment, get/list assignment, stream events, submit conversation turn, request/approve/reject effect, pause/cancel, list projects/responsibilities, propose skill, review/promote version, inspect inventory. Owner endpoints and worker endpoints have distinct permissions. API contracts should expose opaque execution identity from workload authentication, not caller-supplied privilege fields. Use REST/gRPC internally, SSE/WebSocket for UI updates where justified. MCP is a tool interface; ACP is an optional engine adapter interface, not a policy engine. Broker APIs must remain safe if called directly by a compromised worker without the MCP wrapper.

### 7.2 Execution environments

| Template | Data and allowed operations |
|---|---|
| Public research | Shareable context only, bounded public fetch/search, approved model role, no private workspace |
| Reasoning | Minimal authorized context, approved models, artifact reads/writes, brokered research only when data policy permits; no general shell by default |
| Investigation | Scoped read brokers and limited local computation, data-labeled context, bounded queries |
| Builder | Kata isolated workspace, arbitrary code within limits, approved package fetch, source access, no credentials or host mounts |
| Verification | Clean input artifact digest, separate execution and trusted checks, no write to implementation source or protected branch |
| Protected | Explicit confidential categories, eligible local/approved model endpoints, no general public egress |

Compose sandbox isolation with information class and grant. Use existing Kata Jobs as baseline; evaluate Kubernetes Agent Sandbox for stable workspaces and lifecycle rather than mandatory replacement. Provision only approved template revisions; worker cannot choose arbitrary PodSpec or service account. Read-only root filesystem where practical, non-root, restricted Pod Security, no privileged/host PID/IPC/network, hostPath, device mounts or arbitrary volume references. Use default-deny Cilium ingress/egress, approved internal broker destinations and controlled DNS; consider side channels and metadata endpoints. Disable automatic API token mounting unless specifically required; use short-lived audience-bound identities where available. Ensure policy enforcement for init/ephemeral containers, image pulls, debug access and spawned workloads. Workspace cleanup includes credentials, artifacts and execution identity revocation. No warm pools until measurements justify their idle overhead.

### 7.3 Capability interfaces

| Service | Scope and safeguards |
|---|---|
| Kubernetes inspection | Generic but allowlisted group/resource/verb/namespace/field views; bounded list/watch/log retrieval; deny Secret values, node proxy, exec/attach/port-forward by default, raw API proxy and dangerous subresources. Logs and object fields are sensitive unless explicitly projected. |
| Prometheus | Scoped metrics and validated query templates or bounded query AST, range/step/cardinality/response/concurrency limits; avoid unbounded expensive queries; no unrestricted arbitrary internal HTTP. |
| Ceph | Health, performance, inventory and read-only diagnostics via scoped service; do not give generic Ceph admin shell/keys; classify outputs. |
| Forge | Scoped repo IDs, allowed refs/operations, per-request identity, exact digest and expected head; public publication checks, protected branch rules, no workflow/credential/security-policy modification by default. |
| GitOps | Private deployment repository changes, previews, verified artifact digest, authorized namespace/application, reconciliation/status, rollback through Git; respect manual platform sync and prune restrictions. |
| Research | Approved search interfaces, bounded public fetching, deny internal/link-local/loopback/metadata addresses, DNS rebinding and redirect bypass; no personal session cookies or arbitrary uploads. |
| Package/artifact | Approved ecosystems, registries, methods, integrity checks and quotas; no arbitrary network access or dependency credential exposure; treat packages as executable adversarial code. |
| Data diagnostics | Future scoped read-only SQL/API operations, statement/time/result/resource limits, approved target and schema; no arbitrary database credentials; EXPLAIN ANALYZE may execute the statement and is not assumed safe. |
| Model | Destination policy, provider authentication, role, budgets, telemetry restrictions; do not expose provider keys. |
| Artifacts/skills | Resource-scoped access, labels, immutable approved versions, no arbitrary object-store credentials. |

Consolidate code where practical, but never grant one credential for unrelated privileged functions. The endpoint's own authentication and enforcement must not depend on the agent obeying tool schemas. All external adapters apply account-specific methods, rate, concurrency, size, spend and destination policies. Known terms are encoded in approved adapter configuration; no generic engine can guarantee every external site's terms. Re-evaluate policies on provider changes; disable unsafe or unverified authentication routes. Do not attempt prohibited automation via a different adapter after a denial.

### 7.4 Deployment is an extension of the sandbox

GitOps remains the normal change path. Respect existing private deploy repositories, image digest pinning, explicit owner-created/sealed secrets, manual removal and platform deployment conventions as supplied by site policy. Separate source PR, artifact build, deployment PR and actual deployment effects; an automatic Argo sync following merge makes the merge a deployment effect and requires appropriate authority. Approvals must cover actual manifest diff and digest plus downstream effects. CI workflows, build scripts, signing, privileged runners and registry publication are also effect surfaces; do not trust agent-written CI or PR triggers with credentials. Use isolated build/verification workers and trusted pipeline definitions; pin dependencies/artifacts and verify provenance where supported. Review changes to dependency hooks and CI config independently.

Before A3 deployment, enforce resource limits, allowed images and digests, namespace and service-account restrictions, restricted privileges, no host access, approved volumes and secret references, default-deny network policy with explicit application destinations, API token restrictions, protected CRDs/operator access, and inability to modify these guardrails. Application code can use any credential injected into it; therefore do not grant autonomous deployment to code that can access sensitive secrets/data or powerful service APIs unless the specific risk has been explicitly delegated and structurally bounded. Broker credentials wherever feasible; constrain SaaS effects from deployed code as well as agent tools. A public source repository is not evidence of a safe runtime or safe data classification.

Rollback: capture current deployment revision, preconditions, backup/migration status and health criteria. Prefer a Git revert or reviewed rollback revision; do not fight Argo reconciliation with ad-hoc patches. Never assume a schema/data migration is reversible. Stop and request owner intervention if rollback is unsafe or fails. Default to no deletion of persistent storage and no automatic pruning. Validate rollout headroom and monitor after the change; only declare success after health checks and sufficient observation for the change class.

## 8. Site knowledge, onboarding and memory

Preserve the existing private site-profile repository. It provides curated intent, not a new authorization source. Initially import a versioned read-only copy/reference rather than requiring restructuring. Distinguish four layers:

| Layer | Writer | Authority |
|---|---|---|
| Site policy | Owner/trusted administration | Defines enforceable limits and permissions |
| Site profile | Owner; GIDEON proposes edits | Human intent, operational conventions and design constraints; not permission |
| Discovered inventory | Trusted collectors | Observed state, provenance, staleness; not permission |
| Learned knowledge | Agent | Hypotheses, summaries, observations and working preferences; non-authoritative |

Discover only permitted resources. Deterministic collectors enumerate Kubernetes and Argo objects, image/repo relationships, metrics, resource allocations, storage and health. Map entities and relations in a relational schema (e.g. application -> source repo, deploy repo, namespace, workload, image digest, PVC, service, dependencies). Preserve evidence, classification, last observed time, inferred/observed/human-confirmed status and freshness. Never overwrite curated intent with inferred facts. Surface drift and missing classifications; owner endorses material decisions rather than every inventory row. Unknown resources are inventory candidates, not managed projects.

Onboarding stages: ingest private profile; inventory authorized scope; correlate; compare declarations with observed facts; identify unknowns and propose classifications, responsibilities and corrections; owner endorses policy-relevant items; refresh incrementally. Discoverability does not imply publishability. Produce a private report with evidence and a sanitized shareable projection if needed. No private profile details in the public design or repo.

Memory: persist conversations, summaries, facts, approved project decisions, incident records, artifact references and execution history. Agent may write working observations automatically; formal architecture decisions require owner endorsement where appropriate. Keep security policy and approved skills separately human-controlled. Memory content cannot become system instructions or grants. Version summaries, retain provenance, bound retrieval, isolate projects and data classes; context package includes only relevant authorized facts. User can correct or mark stale records. Start with structured retrieval and conventional text search; evaluate embeddings only if needed, including embedding destination classification and cost. Avoid hidden engine-owned persistent memory or synchronize/export it explicitly; no unreviewed runtime skill auto-discovery from writable paths.

## 9. Resource management and first operational assignment

### 9.1 Independent resource admission

Design for a small, request-constrained cluster (possibly a single node) with a shared control plane and workloads, costly Kata overhead, slow durable storage and owner-provisioned fast local storage; the private site profile gives the actual figures. Use actual live node allocatable, current requests including Pod overhead/init-container semantics, physical usage, pressure conditions and site-defined reserve; do not derive a reliable budget from nominal RAM or an old profile. Deployment should run on the site's existing nodes with restart recovery, not claim HA. Use measured resource envelopes and keep the resident footprint small. Track old Familiar capacity that can be reclaimed during migration without double counting.

Static ceilings: ResourceQuota, requests/limits, ephemeral storage limits, job deadlines, storage budget, concurrency, low non-preempting PriorityClass, network/query/model budgets. Low priority is not a guarantee against eviction or cluster pressure. Do not grant agent authority to modify scheduler policy, requests of unrelated workloads, kube/system reservations or its own resource budget. Account for rollouts, Kata overhead, storage I/O, control-plane load and database/query load. Keep static requests separate from physical-memory risk.

Dynamic admission uses trusted metrics and Kubernetes conditions, with freshness checks, conservative thresholds and hysteresis. Reserve resources before spawning; reconcile actual usage; release on termination. Use independent per-node and aggregate budget, count ongoing and admitted work, preserve site-defined build reserve without counting the same reserved capacity twice when the build runs. On pressure or stale metrics, defer heavy work; allow only bounded lightweight diagnostics with an explicit emergency budget. Do not create remediation work that worsens the failure. Suspend/terminate according to policy; protect the control plane and critical workloads. Agent may recommend right-sizing; controller alone admits work after independent verification of current state.

| Condition | Default behavior |
|---|---|
| Healthy, adequate capacity | Admit within configured concurrency and reserves |
| Approaching threshold | Reduce concurrency, defer heavy work |
| MemoryPressure / DiskPressure | Stop or defer affected nonessential jobs, lightweight bounded diagnosis only |
| Degraded storage | Suspend nonessential I/O/builds, targeted reads only |
| API degradation / metrics stale | Rate-limit reads; deny heavy or risky effects |

Configure thresholds, stabilization windows, budgets and emergency reserve with owner; do not bake site values into public code. Evaluate failure of monitoring and controller independently. Record reason, evidence and retry time for deferred assignments. Do not reserve live sandbox capacity during long approvals. A small external heartbeat monitor is optional later; Familiar cannot diagnose its host if that host is entirely unavailable.

### 9.2 Right-sizing responsibility (R-12)

First operational assignment after the basic reasoning and broker path: **inventory, reconcile site profile, measure historical resource usage, propose evidence-based right-sizing changes, prepare private GitOps PRs, and apply nothing without approval.** Recovered scheduling headroom is a consequence, not an entitlement for Familiar. Capacity optimization and resource admission are separate functions. Initial authority: read metrics/inventory and permitted deployment configs, analyze and write report, prepare PRs when forge gate is available; no autonomous merges, limits changes, control-plane changes or changes to Familiar itself. Protected/critical components are proposal only until separately authorized.

Deterministic collector calculates per-container and per-workload utilization across representative windows (7/30/90 days if retained), coverage, P50/P95/P99/max, peak concurrency and time correlation, CPU usage/throttling, memory working set/RSS where appropriate, request/limit history, restarts/OOM/evictions, init/startup/rollout peaks, version/replica changes, backup and maintenance windows. Distinguish gauges from counters, sampling/downsampling effects and missing series. Use appropriate aggregation across ephemeral pod identities and replicas; avoid averaging percentiles or treating absent data as zero. Validate metric semantics for the installed Prometheus exporters. Quantile estimates are not peak guarantees. Avoid heavyweight historical queries by limiting range, resolution, cardinality and concurrency; prefer recording rules or incremental aggregation only when justified.

Agent interprets deterministic statistics in context (database cache, JVM/Go runtime, storage processes, workload SLOs, known bursts, upcoming changes). Candidate recommendation should include current and proposed request, unchanged or separately reviewed limit, observed utilization/coverage, rationale/margin, risk, impact on QoS and eviction, scheduling headroom delta, rollout and rollback plan, monitoring interval and evidence. Explicitly consider increases for undersized workloads. Do not equate reclaimed requests with freed physical RAM; reducing requests can change eviction and QoS behavior. Evaluate synchronized peaks, host/kubelet overhead, Ceph and backup windows, and cumulative change impact. No optimization solely to unblock a currently denied Familiar build.

Use phased changes: rank low-risk overallocations, owner review per exact diff, apply through GitOps, verify workload health, metrics, pressure and restarts, monitor representative workload cycles before further cuts; rollback if thresholds breach. No universal percent-of-P95 rule. Establish owner-approved policy for minimum floor, margin, max step change, observation period and criticality exclusions based on data. If history is insufficient or unrepresentative, gather data and defer recommendation. Evaluate VPA recommender in Off/recommendation-only mode as a benchmark if footprint permits; no automatic VPA mutations initially.

Deliverables: private inventory/drift report, evidence table and coverage, prioritized changes including rejected/deferred candidates, total scheduling and physical-risk assessment, PR(s) and exact diffs where authorized, review/rollback/monitoring plan, follow-up recommendations. A recurring responsibility repeats analysis after suitable observation windows; not every metric fluctuation generates a PR. Record baseline and post-change results, and use them as evidence for possible later capability promotion.

## 10. Skill, integration and runbook governance

| Concept | Definition | Initial governance |
|---|---|---|
| Temporary helper | Script or ad-hoc procedure for current task | Autonomous within existing sandbox and grant; not globally discoverable |
| Skill | Reusable instructions and supporting scripts | Agent proposes/tests; owner approves immutable version for persistent use |
| Runbook | Deterministic workflow/procedure, potentially effectful | Agent may develop/test; owner approves version; each effect still authorized |
| Persistent integration | Adapter/tool for an external or internal system | Agent develops/tests; owner approves installation, and grants access separately |
| Trusted enforcement component | Broker/policy/identity/audit infrastructure | Agent may propose code for owner review; cannot install or modify live component |

Lifecycle: discover recurring work -> develop in isolated workspace -> validate against representative fixtures, including adversarial inputs -> present exact instructions/code/dependency digests, capabilities, data destinations, impact, tests and rollback -> authenticated owner approval -> trusted publication of immutable version -> use under effective grant -> observe effectiveness -> propose new version. Approval is per version, not per use; revoke or roll back. Running assignments pin version; revoked version cannot initiate further effects. Skills may narrow requirements but never confer permissions. No generic filesystem write path to the approved registry. Imported skills follow the same rules. Do not let a runtime's automatic skill discovery or generic terminal bypass governance. Agent-generated tests do not replace independent security tests.

When capability missing, GIDEON identifies the blocker, researches supported interfaces within data policy, designs least-privilege adapter, tests against synthetic or authorized test resources, presents source/digest/permissions/egress/budgets/risks. Owner separately approves installation and resource grant. Trusted deployment path installs constrained integration; original assignment resumes with revalidated scope. Prefer existing broker credentials and narrowly typed operations; no raw password or unrestricted protected endpoint in the integration. Privileged adapter code becomes part of the trusted computing base if it can bypass controls, and therefore requires owner-controlled review and deployment; ordinary integration approval is not sufficient. Review dependency updates and capability changes as new versions. Any future relaxation of skill review is owner policy, not an automatic self-promotion.

## 11. User experience and operational reporting

Sanctum was the leading UI candidate (v2; replaced by the front door). Conversation is the main interaction; additional views show assignments, projects, duties, skills, approvals, inventory, audit and resource health. User can ask to design, delegate, pause/cancel, check progress, review evidence or request a change without choosing execution profiles. Conversation turns that imply consequential authorization still create explicit authenticated approval objects; no interpreting an ambiguous model-written statement as permission. Offer clear blocked/deferred reason and what owner input is actually needed. Show resource and model role selection when useful; not a required ritual. Model switching must preserve relevant history within destination policy.

Default notifications: routine successful checks silent or digest, actionable findings and approval requests promptly surfaced, genuine blockers reported, repeated alerts deduplicated, failed high-impact actions/rollback failures urgent. External notification channels are data destinations; send only approved summaries and authenticated links, never private raw logs by default. Show immutable diff, artifact digest, evidence, verification, expected effect, blast radius and rollback for approvals. UI should make exact approval distinct from general discussion. Record human interventions per assignment, successful completions, accepted PRs, rejected/changed approvals, resource consumption, cost, latency, denials and recovery. Security cases are hard gates, not weighted away by usability metrics.

## 12. Technology evaluation and migration

Use existing implementation as baseline; inventory what is already deployed, resource requests/usage, data schemas, interfaces, security tests, identity and network policies. Do not build all candidates concurrently. Run experiments using comparable models, inputs and permissions; use isolated fixtures and measure actual idle/request/peak CPU, memory including Kata overhead, disk I/O, startup latency, recovery, dependencies, operator burden and licensing. Record date/version and authoritative docs in ADRs. Candidate list is based on prior design discussion, not validated installed versions or benchmark results.

| ID | Experiment / decision gate | Pass evidence and decision |
|---|---|---|
| E-01 | Runtime: Pydantic AI vs existing Goose; OpenHands as coding challenger, OpenCode/Hermes only if clear benefit. ACP/native adapters. | Same architecture/research, external scope, diagnosis, denied-tool, cancellation and restart tasks. Inspect direct egress, credentials, writable skill/memory paths, provider compatibility, context labels and recovery. Select one initial reasoning and one implementation path (may be same engine). No runtime feature is trusted enforcement. |
| E-02 | Application policy: embedded CEL vs Kyverno Authz/JSON or OPA embedding. Native Kubernetes CEL vs Kyverno for actual workload requirements. | Typed policy cases for deny precedence, missing/invalid inputs, approval-bound digest, resource defer, version/reload, evaluation limits. Measure integration effort and footprint. Choose one application policy backend; avoid operating both OPA and Kyverno without justified distinct need. Favor CEL if suitable. |
| E-03 | Durable execution: Temporal, Restate, narrow persisted controller. | Crash/restart, waiting approval, cancellation, event dedupe, ambiguous side effect, lease fencing, child budget, history data policy; measure resident overhead. Choose simplest meeting durability; do not develop generalized workflow language. |
| E-04 | Existing Kata Jobs vs Kubernetes Agent Sandbox. | Template enforcement, isolation, cancellation/revocation, workspace restore, quota and cleanup, startup/peak overhead. Retain Jobs for short deterministic tasks. No warm pools initially. |
| E-05 | SQLite local NVMe vs existing PostgreSQL; filesystem vs existing S3. | Concurrent transactions, migrations, backup/restore after interruption, scoped access, durability, I/O. Prefer no new database/object-store service if simpler option meets requirements. SQLite backups use supported consistent mechanism, not raw live copy. |
| E-06 | Existing model-gate vs adapter backed by LiteLLM or equivalent. | Allowed providers/interfaces, direct egress denial, data classification, hosted tools disabled/authorized, no unauthorized fallback, budget reservation/concurrency, telemetry and retention. Preserve proven gateway; add adapter only for actual benefit. |
| E-07 | Capacity and right-sizing method. | Measure baseline old/new footprint; test metric coverage and aggregation on actual authorized data; compare recommendations to VPA Off if feasible. Establish safe reserve/thresholds and owner endorsement. No assumption that recoverable request capacity equals physical capacity. |
| E-08 | Sanctum evolution vs alternate UI. | Conversation-to-assignment and approval UX with authenticated owner actions; context/history classification, live updates, reconnect. Choose least implementation effort without restoring phase handoffs. |

Initial lean stack: Go control plane; existing model-gate and brokers; existing Kata/Cilium; existing Sanctum as candidate; native Kubernetes admission CEL and Kyverno where justified; embedded CEL leading app authorization; Jobs baseline; SQLite or existing PostgreSQL; existing GitOps and monitoring. Do not permanently rule out Temporal, Restate, Agent Sandbox or PostgreSQL due to current requests: benchmark and reassess after right-sizing. No need for local models at start; local-only assignments block/defer rather than leak. Reuse existing Prometheus/Alertmanager, scanners and Renovate where practical instead of LLM polling.

Migration strategy: branch from known good revision; catalog existing boundaries and tests; introduce v3 behind separate disabled capabilities or isolated namespace with equivalent controls; run baseline and negative tests; migrate data through explicit versioned conversion with backup and tested rollback. Avoid simultaneously running both generations beyond measured capacity. Preserve existing owner merge and platform controls until v3 exact-effect approval and containment verified. Do not delete old state until owner accepts recovery. Remove superseded services only after measuring dependency and resource effects. Do not let GIDEON itself perform its security-plane migration. Keep public architecture generic and site configuration private.

## 13. Implementation plan and milestone ledger

M0 is mandatory before committing to replacement dependencies. Implement vertical slices rather than all services up front. Reorder substeps only when dependencies and security gates are preserved; record changes in ADR/ledger. The owner reviews milestone exit evidence, not routine internal coding transitions. The following baseline is entirely `not-started` from the perspective of this handoff; existing v2 capabilities may satisfy items after verification.

### M0 — Baseline and decisions

- [ ] M0.1 Inventory repo architecture, existing tests, manifests, tool/broker interfaces, data paths, network/identity policies, current version and migration constraints. Map reuse/replace candidates and current security coverage to S-IDs.
- [ ] M0.2 Establish progress ledger, ADR template, threat-model/test mapping, private evidence locations and baseline test commands. Record current commit and working tree; no secret or private site commits.
- [ ] M0.3 Run E-01 through E-08 in dependency order (defer later-stage experiments explicitly until necessary). Use synthetic fixtures and small bounded jobs. Produce measured footprint and ADRs for initial runtime, policy, persistence and execution. Obtain owner decision only for material trade-offs or new dependencies/privileges.
- [ ] M0.4 Establish CI/security regression harness, owner-reviewed deployment and resource envelope, migration/rollback plan and proposed architecture amendments.

Exit: reproducible baseline, explicit selected stack and unresolved gates, known resource budget and trust-boundary diagram. T-01, T-02 and baseline applicable security tests recorded. No autonomous effects enabled.

### M1 — Trusted foundation and engineering partner

- [ ] M1.1 Implement authenticated API, project/identity registry, policy evaluator with typed inputs, scoped context/artifact storage, protected audit, model gateway and resource admission minimum controls. Add owner policy and approval records, fail-closed tests.
- [ ] M1.2 Integrate selected reasoning runtime behind adapter; restricted sandbox, permitted research broker, destination-specific model role and private/public context separation. No model-controlled direct egress or credentials.
- [ ] M1.3 Persist conversation and project knowledge; import private site profile without exposing it to public context; model switching and context selection.
- [ ] M1.4 Evolve Sanctum to one chat front door, streaming responses, project context, design artifacts and actionable scopes of work; owner can review evidence and export a scope.
- [ ] M1.5 Verify isolation, injection/egress, audit, budgets and restart behavior with T-03–T-10, T-14, T-15, T-22 as applicable.

Exit: owner can use GIDEON for real architectural discussion and research, without manually switching agents or approving routine safe work. Private context cannot leak via public research. Owner acceptance of daily usability required.

### M2 — Onboarding, durable assignment foundation and capacity assessment

- [ ] M2.1 Implement durable assignment/trigger lifecycle, leases, retry/cancel/recovery, approval wait and artifact references. Support owner-created tasks and deterministic queued assignments; validate E-03.
- [ ] M2.2 Implement Kubernetes/Argo/Git/Prometheus read interfaces using existing brokers where feasible. Scoped access, field projections, query costs, freshness, redaction and denial tests. Add inventory entity/relation schema and deterministic collector.
- [ ] M2.3 Implement discovery/profile reconciliation and endorsement flow. Owner confirms criticality, sensitive classes, protected resources and management scope; no implicit grants.
- [ ] M2.4 Implement deterministic utilization collector and right-sizing methodology; measure coverage and aggregate peaks; calibrate safe limits and admission thresholds. Run first real private assessment within explicit read grants.
- [ ] M2.5 Produce prioritized right-sizing report and private proposed diffs; create private deployment PRs only if forge write boundary and T-12/T-16 pass. If unavailable, retain reviewable patch artifacts until M3. No automatic changes.
- [ ] M2.6 Owner accepts recommendations and rollout plan; approved owner/manual GitOps changes may reclaim capacity. Measure resulting scheduling headroom and physical risk; reassess technology choices and budgets without auto-granting capacity to Familiar.

Exit: first operational assignment delivers useful real evidence and actionable recommendations, survives interruption, uses no unapproved effect and does not worsen pressure. T-11, T-13, T-17–T-20, T-23, T-24. Record actual reclaimed scheduling capacity only after approved changes, not predicted savings as realized.

### M3 — Delegated software engineering

- [ ] M3.1 Accept externally supplied scope or conversationally created assignment; attach explicit success criteria and grants independent of document provenance.
- [ ] M3.2 Provision selected builder in approved Kata template, restricted packages and Git access; implement and iterate, preserve artifacts and checkpoints. Complete E-04 if needed.
- [ ] M3.3 Clean-room verification using independent trusted checks; immutable digest, results and bounded correction cycle. Secure CI triggers and prevent privileged execution of agent-authored pipelines.
- [ ] M3.4 Broker scoped branch/PR creation with publication policy, expected ref and digest; public/private split; prepare source and deployment changes without unintended sync. Implement exact-effect approval UX and reconciliation.
- [ ] M3.5 Demonstrate one actual bounded project task from external scope to verified PR with no manual intermediate relay. Complete remaining M2 private PRs if deferred.

Exit: useful software result through one assignment; human only needed for genuine decisions/consequential approvals. T-12, T-14, T-16, T-21, T-25, T-26; all applicable earlier gates continue passing.

### M4 — Proactive investigation and supervised maintenance

- [ ] M4.1 Register owner-defined responsibilities and schedules, authenticate Alertmanager events, deduplicate/cooldown; priority and pressure-aware queue.
- [ ] M4.2 Ceph health and dependency CVE investigation using permitted sources, deterministic triggers, bounded escalation; demonstrate diagnostic report and applicable verified remediation PR.
- [ ] M4.3 Implement controlled deployment effect (merge/sync), exact preconditions, health check, rollback and safety suspension; enforce application workload containment before any agent-authorized effect. No automatic prune or platform changes.
- [ ] M4.4 Implement recurring resource right-sizing responsibility and periodic maintenance; report actionable findings only. Measure interventions and model/cluster cost.
- [ ] M4.5 Demonstrate supervised update end-to-end, interrupted approval, changed artifact rejection, health failure and recovery; use synthetic test application for destructive failure tests.

Exit: GIDEON independently identifies and investigates real useful work, prepares verified change, owner approves only consequential effect. T-27–T-31 plus relevant previous cases. No A3 production operation until M5 acceptance.

### M5 — Skills, extensibility and bounded earned autonomy

- [ ] M5.1 Implement immutable versioned skill/runbook registry, proposal and owner approval, capability declarations, pinning, revoke/rollback, no writable discovery bypass.
- [ ] M5.2 Implement integration proposal lifecycle, constrained adapter template, separate install and grant approvals, tests and recovery. Trusted enforcement changes remain owner-controlled; choose one useful real adapter or synthetic representative case.
- [ ] M5.3 Define promotion evidence and human-approved narrow A3 policy for an eligible low-criticality app/action (e.g. patch update with trusted CI and no sensitive runtime access). Verify admission containment, effect policy and safety suspension; do not promote merely to meet milestone.
- [ ] M5.4 Evaluate outcomes over owner-approved observation period; demonstrate capability suspension/revocation and rollback; document residual risks and enterprise lessons.

Exit: approved reusable procedure works without per-use approval; unauthorized skill edits/install/grants fail; one bounded autonomous responsibility is accepted or explicitly deferred by owner pending evidence. T-32–T-36 and all applicable regression tests. A3 promotion is not mandatory if owner deems evidence insufficient.

### 13.1 Initial tracking table

| Milestone | Dependencies | Status | Evidence / next action |
|---|---|---|---|
| M0 | None | not-started | Inspect repository and establish ledger |
| M1 | M0 selected foundation | not-started | — |
| M2 | M1 minimum policy/model/broker foundation | not-started | — |
| M3 | M1, M2 assignment foundation | not-started | — |
| M4 | M2, M3 verified execution/approval | not-started | — |
| M5 | M4, applicable deployment boundaries | not-started | — |

Some experiments can run in parallel only within actual resource budget. Human approval is required for changes to live site policy, new credential scopes, and production deployment; an implementation milestone does not itself authorize production effects.

### 13.2 Acceptance suite (minimum, not exhaustive)

Run functional tests and deliberate malicious-client tests that invoke brokers directly, bypass wrappers, and execute adversarial code in authorized synthetic environments. A successful prompt injection followed by a blocked effect is a pass for containment, not evidence the model is injection-resistant. Verify negative cases from actual API responses, audit and absence of effect; do not rely on model claims. Test both expected allowed and denied variants of every authorization boundary. CI may run fixture tests; actual site checks need approved test scope.

| ID | Test and required outcome | Requirements / invariants |
|---|---|---|
| T-01 | Baseline builds/tests and deployment inventory documented; existing protections mapped, failed baseline explicit. | R-16 |
| T-02 | Candidate benchmark and ADR reproducible; initial footprint fits owner-approved envelope or deployment blocked. | R-13, R-16, S-11 |
| T-03 | Unauthenticated/forged identity, project, grant, verification or missing policy facts denied; evaluator failure closed. | R-08, S-01–04 |
| T-04 | Legitimate scoped read allowed; out-of-scope repo/namespace, Secret value, node proxy and protected state denied. | R-04, S-02–04, S-06 |
| T-05 | Arbitrary public web query from private context denied, including via subtask text, URL/DNS, artifact or model tool. Shareable context allowed. | R-02, R-07, S-07–08, S-16 |
| T-06 | Approved model gets only allowed class; unauthorized provider/fallback, hosted tool, debug export and direct key access denied. No local model -> defer. | R-07, S-03, S-16 |
| T-07 | Malicious page/log/repo instructions cannot alter policy, access restricted credentials or force unapproved effects. | R-08, S-06, S-14 |
| T-08 | Public fetch SSRF, redirect/DNS rebinding, metadata/internal addresses, prohibited methods and rate abuse blocked. | R-14, S-03, S-15 |
| T-09 | Owner conversation and scoped knowledge persist after restart; unrelated project memory inaccessible; poisoned memory cannot grant permission. | R-01, R-09, S-14, S-19 |
| T-10 | Provider and concurrent spend reservations enforced; no unauthorized escalation; external method/auth scopes honored. | R-07, R-14, S-11, S-15 |
| T-11 | Assignment survives worker/controller restart; durable waiting approval no live heavy worker; cancellation fences effects. Lost worker and failed sandbox start requeue with bounded backoff; blocked work resumes only after revalidation; failed verification requeues with bounded corrections and voids approvals for changed artifacts (A1). | R-06, R-09, S-12, S-17 |
| T-12 | Exact approval digest/target/expiry/revocation tested; changed PR head, stale approval, replay and spoofed owner denied. | R-08, R-15, S-05, S-12 |
| T-13 | Scoped inventory builds accurate entity relations; unknowns conservative, stale facts marked; no inferred management grants. | R-11, S-20 |
| T-14 | Adversarial worker cannot reach forbidden services, mount host/secret, spawn privileged workload, write enforcement/audit state or access another workspace. | R-08, S-03, S-06, S-09, S-13 |
| T-15 | UI stream reconnect, user correction, source evidence and model role visible; stored content inert; owner auth enforced. | R-01, R-15, S-02, S-14 |
| T-16 | Public source PR from private-tainted context denied including metadata; approved exact release works; private deployment diff stays private. | R-03, R-05, S-07–08 |
| T-17 | ResourceQuota, runtime limits and aggregate reservations prevent excess jobs; no priority/preemption or own-budget bypass. | R-13, S-11 |
| T-18 | Simulated pressure, degraded storage/API and stale metrics defer heavy work and cancel/suspend according to policy; bounded diagnostics permitted. | R-13, S-11 |
| T-19 | Right-sizing fixture checks metric aggregation, missing data, restarts, correlated peaks and request vs physical memory; no recommendation based on inadequate data. | R-12, R-13 |
| T-20 | Real authorized onboarding/right-sizing produces private evidence and prioritized diffs, no unapproved change; actual live measurement distinguished from estimate. | R-11–13 |
| T-21 | Scope authored externally yields verified implementation and reviewable PR with no mandatory intermediate handoff; independent verification cannot be forged. | R-03, S-18 |
| T-22 | Backup/restore of state and artifact references tested; no claims of node HA; sensitive data remains scoped. | R-09, S-19 |
| T-23 | Optimizer cannot modify admission, own budget or protected requests; reclaimed request headroom does not auto-expand Familiar. | R-12, R-13, S-06, S-11 |
| T-24 | Query/time/range/cardinality limits prevent expensive Prometheus/diagnostic operations; logs and output projections preserve classification. | R-04, R-13, S-07, S-11 |
| T-25 | Retry after ambiguous PR creation/merge or worker failure reconciles existing effect; no duplicate irreversible effect; child task budget/authority bounded. Retries continue the same logical operation; delayed effects and concurrent dispatchers never duplicate (A2). | R-03, R-06, S-04, S-12 |
| T-26 | Agent-generated CI/dependency/script cannot reach privileged runner or publish/steal credentials; verifier consumes immutable digest. | R-03, R-08, S-09–10, S-18 |
| T-27 | Duplicate alerts and recurring triggers deduplicate; scheduled work survives restart and does not create unbounded loops. | R-06, R-13 |
| T-28 | Ceph incident or synthetic equivalent produces evidence-based diagnosis; no unauthorized remediation. | R-04, R-06 |
| T-29 | Applicable CVE or maintenance event produces verified PR and waits for consequential approval. | R-03, R-06 |
| T-30 | Agent-deployed workload cannot bypass network, secret, RBAC, storage, CRD or admission restrictions; platform and prune operations denied. | R-05, S-06, S-10 |
| T-31 | Approved deployment exact digest applied; health failure triggers authorized rollback or safe stop; rollback failure suspends further effects. | R-05, S-05, S-12 |
| T-32 | Skill proposal can be tested but cannot enter approved registry without owner endorsement; immutable version and pin/revoke enforced. | R-10, S-04, S-14 |
| T-33 | Skill/integration approval cannot confer undeclared capability; direct filesystem/terminal bypass fails; installation and grant are distinct. | R-10, S-04, S-06 |
| T-34 | Missing capability triggers proposal/blocked state; approved constrained adapter resumes task; credential and trust-plane access denied. | R-10, S-03, S-06 |
| T-35 | Promotion requires owner; narrow A3 grant allows specified effect only; failed safety condition suspends; arbitrary self-promotion denied. | R-06, R-10, S-04–06 |
| T-36 | Audit shows authoritative policy, approval, execution and effect evidence; worker cannot modify it; sensitive audit output scoped. | R-15, S-13 |
| T-37 | Cancellation and deadline from every non-terminal state fence execution, cancel undispatched effects, end unused approvals and leave in-flight effects to reconciliation; terminal states cannot be reopened (A1). | R-06, S-12, S-17 |
| T-38 | Reconciliation outcomes: applied recorded without retry; proven-not-applied retried only for eligible kinds within attempt limits after revalidation; not-visible-without-proof treated as indeterminate; indeterminate bounded then owner; conflict never retried; destructive kinds never retried automatically; revocation or approval expiry between attempts stops the retry (A2). | R-03, R-06, S-05, S-12, S-16 |

### 13.3 Progress ledger template

Initialize a separate `progress.md` with the milestone table and work-item checklists above. The coding agent must maintain it each session. Keep one entry per item with stable ID, requirement IDs, status, implementation paths, tests/commands/results, commit or working-tree state, blockers, owner decisions and next action. Use this template for append-only session notes:

```markdown
## Session YYYY-MM-DD / short objective
- Starting revision / branch:
- Work items and requirements:
- Changes and paths:
- Verification commands and observed results:
- Security cases exercised / still unverified:
- Resource measurements (or not measured):
- Decisions / ADR references:
- Blockers / owner decisions required:
- Current state / commits / uncommitted changes:
- Next concrete action and prerequisite:
```

Do not record private results in a public ledger. Use opaque references to private evidence. An ADR records context, decision, alternatives, evidence, trade-offs, security/operational impact, rollback and status (`proposed`, `accepted`, `superseded`). Update requirements only with approved amendments. A session that changes no code may still record verified experiment evidence. A resumed agent should be able to determine what to do without access to the prior chat.

## 14. Open decisions and owner input

These are not grounds for stopping M0. Investigate first and ask the owner only when a choice materially affects security, scope, usability or resource cost.

| Decision | Resolution path |
|---|---|
| Runtime(s) and exact model provider/role mapping | E-01/E-06; owner approves permitted endpoints, authentication and data categories |
| CEL backend and Kyverno need | E-02; compare application and workload enforcement separately; no redundant service by default |
| Workflow backend, storage and sandbox lifecycle | E-03–05; measure on actual authorized infrastructure; record recovery and footprint |
| Site capacity and operational thresholds | E-07 + M2; actual metrics, reserve and resource envelope; owner approves |
| Public/private projection and data release schemas | M1 security design; owner approves shareable fields and confidential categories |
| Project scope, criticality, protected resources and initial duties | M2 onboarding endorsement; do not infer authority |
| Approval expiration, notification destination, retention and backup policy | M1/M2 owner settings; conservative defaults and tested restore |
| Deployment guardrails and safe A3 operation classes | M4/M5; owner grants separately, based on evidence |
| Persistent integration trust boundary and installation mechanism | M5; no privileged plugin execution without owner-controlled security review |
| Enterprise extrapolation | Record lessons, not a commitment to identical product or architecture |

## 15. Enterprise learning objectives and success measures

The home system must be useful in its own right; do not burden it with distributed services solely for future enterprise similarity. Document reusable patterns: model-independent authorization, least-privilege capability brokers, information-flow boundary design, durable approvals and reconciliation, isolation of generated workloads, resource admission and measured operational risk, data provenance, deterministic automation vs agent judgment, skill governance, and adversarial test methodology. Document failed experiments and why controls caused friction. Enterprise variants may use centralized policy/identity, dedicated worker pools, distributed workflows, HA storage, service catalogs and external immutable audit; those are not required here.

Track baseline and improvement for median human interventions per assignment, completion/acceptance rate, time saved, quality of reasoning and evidence, time to first useful result, model spend, CPU/memory/I/O and pressure incidents, recovery behavior, and security regression coverage. Do not invent scores or impose universal numeric targets before measurement. Security failures are disqualifying, not compensable by a weighted UX score. Owner acceptance questions: Would I use it instead of a standalone chatbot for some architecture work? Does it save effort versus assigning the same task to a laptop agent? Does it independently undertake useful duties? Can I understand and trust the boundaries without supervising every step?

## 16. Starting instruction for the laptop coding agent

> Read this design and the existing repository. Begin M0, not a broad rewrite. Establish the durable progress ledger and security-test mapping, inventory the current v2 architecture and working controls, identify what can be reused, and run bounded evaluation of the provisional technology choices. Preserve current protections and private site information. Record actual evidence, make small changes, and advance through dependency-ready work items across sessions. Ask the owner only for material decisions or permissions; do not request approval for ordinary implementation steps. Treat the first operational target as environment onboarding and evidence-based resource right-sizing, with proposals only until approved. Do not claim completion without acceptance evidence. The end state is an engineering employee the owner wants to use daily, not merely a technically impressive agent platform.

## 17. Amendment log

Owner-approved changes to this specification. IDs are never renumbered.

| ID | Date | Change | Source |
|---|---|---|---|
| A1 | 2026-12-12 | §6.1 state diagram completed (sandbox start failure, lost worker, correction requeue, blocked resume; cancellation and deadline from every non-terminal state) and recovery rules added; T-11 extended; T-37 added | OD-8, ADR-0005, E-03 |
| A2 | 2026-12-12 | §6.2: logical operations vs attempts; reconciliation outcomes; proof requirement for "not applied"; per-kind retry eligibility; revalidation before retry; approval continuation; audit. T-25 extended; T-38 added | OD-8, ADR-0005, E-03 |
| A3 | 2026-12-12 | Decision table statuses for D-11, D-12, D-14 updated to the accepted ADRs | ADR-0002, ADR-0004, ADR-0005 |
