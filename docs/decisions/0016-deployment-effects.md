# ADR-0016: Controlled deployment effects (exact-effect approval, merge and sync, health, rollback)

- Status: accepted (owner, 2026-12-14; OD-18), and verified on the canary ([M4.5](../records/m4.5-verification.md)).
  Direction from the owner: a new canary app; per-effect approval (A2); this order of work.
- Settles / affects: design §7.4, §6.2, M3.4 (exact-effect approval UX, reconciliation), M4.3, M4.5; T-12, T-16,
  T-21, T-25, T-26; ADR-0005 (operations outbox), ADR-0014 (builds)

## Context

Builds end at a verified pull request that the owner merges. M4.3 is the first effect where Familiar changes what
runs: merging a verified PR on a deploy repository and syncing its Argo CD application, under exact preconditions,
with a health check, rollback and safety suspension.

The design requires approvals that cover the actual manifest diff, the digest and the downstream effects (§7.4).
It also requires: no fighting Argo with ad-hoc patches, no automatic prune, no platform changes, and success
declared only after health checks. ADR-0005 already provides a durable operations outbox: retry modes, approval
and fingerprint binding, dispatch and reconciliation through broker Execute and Inspect.

## Decision

1. **Scope: one canary only, at first.** The app lives in Gitea repo `apps/familiar-canary-deploy`, namespace
   `familiar-canary`, with Argo Application `familiar-canary` (manual sync, no prune). It runs a tiny HTTP server
   (the tools image's `canary`, about 16 Mi requested) whose health can be made to fail on purpose. No other
   repository or application has a deployment effect until the owner adds it, and M5 promotion governs that.
2. **A deployment is one owner-approved unit with an exact fingerprint.** It is proposed after a verified build on
   a repository with a deploy target. The approval card shows, and the fingerprint covers:
   - the repository, PR, base commit and verified head commit;
   - the files changed, and the rendered manifest diff between base and head (`kustomize build` of both, made by
     the verifier and kept as an artifact);
   - the Argo application and its expected target revision;
   - the health checks and the rollback plan.

   Anything that differs at execution time voids the approval: a new head, a moved base, or a changed diff.
3. **Two operations through the ADR-0005 outbox:**
   - **`forge.merge`:** merge the PR only if its head is exactly the approved commit and its base is the approved
     base. It uses Gitea's merge with `head_commit_id`, so a moved head is refused atomically. Retry mode:
     retry only if proven not applied. Inspect checks whether the PR is merged and with which merge commit.
     It runs as the forge broker's propose role, and the `familiar-builder` bot is on the canary repo's merge
     allowlist only.
   - **`deploy.sync`:** sync the Argo application to exactly the merge commit, with no prune, through a new
     deploy broker whose Argo token can only get and sync that one application (an Argo project role). Retry mode:
     idempotent (syncing to the same revision twice is harmless). Inspect checks the application's synced
     revision.
4. **Preconditions, checked again just before each operation:**
   - the approval stands and is unexpired;
   - the PR is open and mergeable at the approved head;
   - `main` is still the approved base;
   - the application is Synced and Healthy before the change;
   - admission is not in pressure;
   - deployment effects aren't suspended.
5. **Health and success.** After sync, the application must report Synced at the merge commit and Healthy, and
   stay so for an observation window (5 min for the canary). Readiness probes come from the app's own manifest.
   Success is declared only after that.
6. **Rollback, without fighting Argo.**
   - If health fails, or sync doesn't converge within the timeout, the deploy broker syncs the application back
     to the previous revision. It uses Argo's own rollback (manual-sync apps allow it), so it's a GitOps operation,
     not a patch.
   - `main` then holds a commit that isn't deployed. Familiar opens a revert PR (a build) for the owner, and never
     force-pushes.
   - Rollback itself is a recorded operation. If rollback fails, everything stops and goes to the owner.
7. **Safety suspension.** A failed health check suspends deployment effects for that repository until the owner
   resumes them. A failed rollback suspends them everywhere. Suspension is durable, shown in the front door, and
   audited.
8. **Reconciliation.**
   - After merge: `main` must equal the merge commit, and the merge commit's parents must be the approved base
     and head.
   - After sync: the application's revision must equal the merge commit.
   - A mismatch is recorded as a reconciliation failure and goes to the owner. Nothing is retried blindly.
9. **No prune, and no platform changes.** The sync call never prunes. Only repositories the policy marks with a
   deploy target can be deployed; platform repositories never are.
10. **M4.5 tests on the canary:**
    - a supervised update end to end;
    - an interrupted approval (the approval waits with no pod held, then resumes);
    - a changed artifact rejected (the head moves after approval, so the merge is refused and the approval voided);
    - a health failure (a canary build that fails `/healthz` triggers rollback, suspension and a revert PR);
    - recovery (the owner resumes, and a good change deploys).

## Owner actions (all done, 2026-12-14)

- Accepted this ADR (OD-18).
- The canary repository and Argo Application: created through argocd-apps-deploy #2; the owner applied bootstrap.
- `familiar-builder` is on the canary repo's merge allowlist, and on no other repository's. On the owner's decision,
  the canary repo requires no Gitea approval: the owner's approval is Familiar's, of the exact fingerprint.
- An Argo project role for the deploy broker, scoped to get and sync `familiar-canary` only: its token was minted and
  sealed by the owner.

## Amendments from verification (M4.5, 2026-12-14)

- **The deployed revision is Argo's newest history entry**, not `status.sync.revision`. For an app tracking a branch,
  the latter is the branch head even after a rollback. One rollback is issued at a time, to the newest history entry
  with the previous revision, looked up afresh (Argo's history is bounded).
- **A change on top of a rolled-back merge may deploy.** After a rollback the app is OutOfSync by design. The
  precondition accepts that only when a deployment Familiar rolled back explains it: same repo and app, its merge is
  this change's base, and what runs is its previous revision.

## Trade-offs

- **New authority:** this is Familiar's first effect on running workloads. It is bounded by:
  - one synthetic application;
  - per-effect approval of an exact fingerprint;
  - the merge allowlist on one repository;
  - an Argo role on one application;
  - no prune;
  - suspension on failure.
- **Rollback:** Argo rollback leaves `main` ahead of what is deployed until the revert PR is merged. This is
  deliberate: GitOps stays the source of truth, and the gap is visible and owned.
