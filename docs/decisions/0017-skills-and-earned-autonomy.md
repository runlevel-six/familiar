# ADR-0017: Skills, integrations and earned autonomy (the M5 framework)

- Status: accepted (owner, 2026-12-14; OD-18). Standing authority (A3) is still granted only by the owner,
  per repository and action, in the policy
- Settles / affects: design §5.3, §10, M5.1 to M5.4; R-09, R-10, D-08, S-04, S-14; T-32 to T-36; ADR-0002 (policy),
  ADR-0016 (deployment effects)

## Context

Familiar now builds, verifies, proposes and, on the canary, deploys under per-effect approval (A2). M5 asks for
three things.

1. Reusable procedures (skills and runbooks) that work without per-use approval once a version is approved.
2. Integrations Familiar proposes, with installation and access approved separately.
3. Narrow, evidence-based standing authority (A3) for one eligible low-criticality action, granted only by the
   owner and suspended automatically on failure.

The design's rules apply throughout:
- approval is per version, never per use;
- skills may narrow permissions but never confer them;
- there is no writable path into the approved registry;
- skill content stays untrusted for authorization (S-14);
- trusted enforcement components remain owner-deployed;
- promotion is proposed with evidence and granted only by owner action.

## Decision

### 1. Skill and runbook registry (M5.1)

- **What a version is.** Each version records:
  - a name and kind (`skill`: instructions; `runbook`: an ordered procedure whose effects are still authorized
    one by one);
  - the project it applies to;
  - its content (Markdown, bounded) and the content's sha256 digest;
  - declared capabilities: the actions it may use, which can only narrow an assignment's scope;
  - tests: example situations with expected outcomes, as text the owner reads;
  - its status: proposed, approved or revoked.
- **The only way in is a proposal.** GIDEON proposes a version with a `propose_skill` tool. Familiar never writes
  an approved version, and no tool can.
- **Approval.** The owner approves one exact version (name, version and digest) in the front door's review. The
  approval is an authenticated owner action and is audited.
- **Use.**
  - Every conversation and run sees its project's approved skills as names and one-line summaries.
  - `use_skill(name)` loads the content as data, never as instructions about authority, and pins the version to
    the assignment.
  - Every later decision for that assignment carries the pinned skill. The policy checks the skill is approved
    and not revoked, and that the action is within its declared capabilities. A revoked version can't start new
    effects.
- **Rollback.** Revoking the newest version makes the previous approved one current. Versions are never edited:
  a change is a new version.

### 2. Integrations (M5.2)

- **Proposal.** An integration proposal records:
  - the adapter: a build whose PR adds code under `tools/` or a deploy repository's manifests;
  - its declared operations, egress, credentials needed and budget;
  - its tests;
  - and, for privileged adapters (anything that holds a credential), a trusted-computing-base flag.
- **Two separate owner approvals:**
  - **Install:** merge the adapter's PR and deploy it through the owner's normal deploy path. Familiar never
    deploys trusted components.
  - **Grant:** a policy PR adding the grant. Installing grants nothing.
- **First case:** a synthetic representative one (a canary read adapter), so the lifecycle is proven without
  widening real access.

### 3. Promotion evidence and A3 (M5.3)

- **Evidence**, per repository, application and action, computed by the control plane from its own records (never
  from a worker):
  - deployments that succeeded, failed or were rolled back;
  - precondition refusals;
  - suspensions;
  - builds' correction rounds;
  - owner interventions (rejections, edits to proposals);
  - time since the last failure.

  The front door shows it.
- **Proposing.** GIDEON may propose a promotion (A2 to A3 for one repository's deployments) with that evidence and
  its known limitations.
- **Granting.** Only the owner grants it, by a policy change: the repository's `deploy_authority: "A3"`.
- **Under A3.** A verified deployment on that repository starts without per-effect approval. Everything else in
  ADR-0016 still holds: preconditions, merge only at the verified head, sync without prune, the health window,
  rollback, and suspension.
- **Falling back.** Any failure suspends the repository and drops it back to A2 until the owner restores it.
- **Eligibility.** A repository is eligible only if:
  - it is low-criticality by the owner's endorsement;
  - its app holds no sensitive credentials or data;
  - it has trusted verification;
  - it has a deploy target.

  The canary is the first candidate. A3 is not mandatory: the owner may defer it.

### 4. Observation (M5.4)

- The evaluation runs for an owner-chosen period.
- It demonstrates suspension and revocation:
  - a skill revoked mid-assignment;
  - A3 suspended by a failed health check;
  - recovery.
- Residual risks are documented, along with the lessons that carry over to an enterprise setting.

## Trade-offs

- **The registry is in the control plane's database, not in Git.** That keeps approval one authenticated click per
  version. Git remains the record for grants and authority: policy, and the promotion itself.
- **Skills are context, not code.** Runnable helpers in a skill run only inside an existing sandbox and grant (the
  "temporary helper" rule), so a skill can't smuggle in an effect.
