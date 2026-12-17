# ADR-0021: Change threads: from a request to production in one conversation

- Status: accepted (owner, 2026-12-17), with §8.2 still under discussion. The owner accepted the design (the
  Tomekeeper examples are fine: it is a public project of theirs) and decided §8.1 and §8.3.
- Settles / affects: ADR-0014 (builds and their amendments), ADR-0016 (deployment effects), ADR-0017 (skills and
  runbooks), ADR-0020 (repository reads); design R-06, S-04

## Context

On 2026-12-16 and 2026-12-17 the owner and the implementer (Claude Code) took one GIDEON build, Tomekeeper's
OpenID Connect sign-in, from request to a merged pull request. Much of that work was on Familiar itself: the push
check, saving work every 5 minutes, "Ask for changes", the DCO broker change. That part stays between owner and
implementer. The owner wants GIDEON's normal flow to give the same benefits as their work together:

- **One continuous thread.** The earlier failures, costs and decisions were remembered, and every step happened
  in one conversation.
- **Noticing without being asked.** "The build passed the push check", "CI failed", "you merged it".
- **Diagnosis.** Finding the real cause, and whether the change or the environment caused it: golangci-lint
  `latest` moving to v2.16.0, a push App without access to the fork, a sign-off falling out of git's trailer block
  under GitHub's co-author lines.
- **Options with a recommendation**, then acting on the owner's choice.
- **Acting across the whole path.** App code, a CI workflow, repository settings, a release, the deploy repo.
- **Learning and applying it next time.** The DCO rule for all the owner's repositories; how Tomekeeper releases.
- **Candour.** Spend reported, mistakes owned, "this one is yours to decide".
- **The guardrails.** Familiar never merges an app repository, outward actions wait for the owner, and an AI
  never signs off.

Today GIDEON's side is a string of separate jobs, and the owner links them. A build opens a pull request and
completes. Familiar doesn't see the pull request's CI, the owner's merge, the image CI publishes, or the release
that has to follow. Cutting v1.6.0 and moving `tomekeeper-deploy` to it would be two more builds, each started by
hand from another page. A step that needs a power GIDEON lacks (pinning a linter in a CI workflow, a repository's
squash setting, a release tag) has no path but the owner doing it.

## Decision

A **change thread** carries one change from the owner's request to production, in the conversation where it was
asked. Familiar watches what happens between steps. Each next step reaches the owner as a proposal whose exact
effect is shown. **Nothing new acts on its own: the new parts are noticing, and proposing at the right moment.**

### 1. The thread

- A thread belongs to the conversation that proposed its first build. A build started from the Builds page gets a
  conversation of its own.
- It links, in order: the builds (including follow-ups, ADR-0014 "Ask for changes"), the pull request, the merge,
  the release, the deploy-repo build and its deployment.
- Each stage reports into the conversation as an entry GIDEON can read on its next turn. Stages: proposed,
  building, checking, PR open, CI result, merged, released, deploying, deployed or rolled back. So a reply like
  "why did that fail?" has the context.
- The thread has its stages, not a separate budget. Each proposal carries its own spend limit, as builds do now.

### 2. Watching the forge (read-only)

The forge broker's propose role already holds a pull-request credential for the repositories Familiar opens pull
requests on. A watcher in the control plane asks it, for each open thread:

- the pull request's state: open, merged and with which merge commit, or closed;
- its check runs, and those of the merge commit on the base branch;
- for a release, whether the image tag is in the registry (an anonymous registry read for a public image).

It polls at most every 2 minutes per open thread, and stops when the thread ends. Webhooks would mean a new
inbound path from the internet. Polling is read-only and outbound, as the brokers already are.

### 3. Reading CI logs (read-only)

A new read action, `forge.ci.read`, on `repo:<id>`: the failed steps' log of a check run on a pull request
Familiar opened, or on its merge commit. Nothing else. The tail is bounded (64 KiB), labelled as untrusted text,
and carries the repository's class, as `repo.read` results do (ADR-0020). With it GIDEON can say "Lint fails:
golangci-lint v2.16.0 now flags `args[1:]` in three files this change didn't touch; master would fail too".

### 4. Proposals for every next step

The build-proposal card (M3.1) becomes the one way a thread moves forward. GIDEON proposes; the owner approves,
edits or declines:

| When | GIDEON proposes | Who acts |
|---|---|---|
| The owner asks for a change | a build: objective, criteria, checks, spend limit | the owner approves |
| A PR check fails | "Ask for changes", with the diagnosis and the fix it would make | the owner approves |
| The fix is outside what a build may change | an owner action, or a protected change (§5) | the owner |
| The PR is merged and master's CI is green | the release, following the project's runbook (§6) | the owner approves, then merges |
| The release PR is merged | the release tag (§5) | the owner approves |
| The image is published | the deploy-repo build, following the runbook | the owner approves |
| The deploy PR is checked | the deployment (ADR-0016), or a Gitea PR the owner merges | the owner approves or merges |

A thread can stop at any step. The owner may merge without releasing, or release by hand. Then the thread says
where it stopped and why.

### 5. Powers GIDEON lacks: two tiers

In the Tomekeeper thread the implementer did what GIDEON can't. In general GIDEON gets a path to those steps
without simply being given the power.

**Tier A: exact-effect actions** the owner approves one at a time, run by a narrow broker action through the
ADR-0005 outbox. Like ADR-0016's deployments, the approval names the exact effect, and a change voids it:

- **`forge.tag`:** create tag `vX.Y.Z` on a commit, and nothing else. The commit must be on the default branch.
  The tag must not exist, and must match the version the release PR set. The checked release PR's checks must
  include the project's release check (Tomekeeper's `task release:check`). The approval shows tag, commit and
  changelog section. No other ref, no delete, no move.
- **`forge.settings`:** set one repository setting from a short allowlist, with its exact old and new value. The
  allowlist starts with the squash-merge title and message source, and the web sign-off requirement. Branch
  protection, rulesets, secrets, Apps and collaborators are never on it.

Each needs a grant (A2: approve each) and a credential that can do only that. The tag App has contents write
for refs, so the broker refuses everything but a new `refs/tags/v*`. The settings path uses the PR App only if
GitHub's permissions allow so narrow a scope; otherwise it has its own App with "Administration: write", on
repositories the owner adds.

**Tier B: changes GIDEON may only propose.** A builder still never pushes `.github/workflows/` (ADR-0014): a
workflow runs with the repository's secrets. Instead GIDEON writes the exact patch and its reason as an owner
action in the thread, with a ready-to-apply diff. The owner applies it, or asks the implementer to. Familiar opens
no pull request for it, and no Familiar identity gains workflow permission. That is what the implementer did with
the linter pin, done GIDEON's way.

### 6. Runbooks hold how a project ships

How a project releases and deploys is per-project knowledge, kept in the ADR-0017 registry as runbooks, a
version the owner approves:

- **release:** for Tomekeeper, its `docs/how-to/cut-a-release.md` (a minor version when a migration is added, the
  changelog section, the version pins, `task release:check`);
- **deploy:** for Tomekeeper, the image pin in `tomekeeper-deploy`, and the migration first (the `await-schema`
  init containers wait for it).

GIDEON follows the approved version and may propose a new one, for example after a release goes differently. A
runbook confers no power (ADR-0017): its steps are still proposals and grants. Rules that hold for every project,
like the DCO rule (ADR-0014 amendment, 2026-12-17), stay site notes the owner confirms.

### 7. Deploying a project

ADR-0016's deployment flow stays the deploy step: approve the exact rendered diff, Familiar merges the deploy
repo, syncs, watches health and rolls back. It reaches a new application only when the owner adds it, per §8's
decision. Until then, a thread's deploy step is a checked Gitea pull request the owner merges, with Argo CD
syncing as it does now. The thread still sees the merge and reports.

### 8. Open decisions for the owner

1. **The release tag: its own approval, or part of merging the release PR?** Decided (owner, 2026-12-17):
   **separate.**
   - Separate (recommended): the tag is an effect in its own right. The card shows exactly which commit gets
     which tag, after the merge commit exists.
   - Folded: the release PR's description says "merging this tags vX.Y.Z at the merge commit". One click less,
     but the approval comes before the exact commit is known.
2. **The deploy flow beyond the canary:** for `tomekeeper-deploy` now, or after more canary runs? Tomekeeper
   needs a one-time fix either way: its migration Job as an Argo CD PreSync hook, so every upgrade migrates first.
3. **The settings action:** build `forge.settings` now, or leave settings as owner actions (Tier B) until a second
   need appears? Decided (owner, 2026-12-17): **build it now, holding only owner actions to start.** GIDEON
   notices that a setting needs changing and proposes the exact change (setting, old value, new value, why) as a
   card in the thread; the owner carries it out. No App with administration rights yet; adding one later turns an
   approved card into a broker action without changing the card.

## Alternatives considered

- **Give the builder more power** (workflow edits, tags, settings in the build's push). It lost: one compromised
  or mistaken build could change CI that runs with secrets, or tag a release, with no owner approval of the
  effect.
- **Webhooks instead of polling.** Faster, but a new inbound endpoint from the internet, with its own secret, for
  events at most minutes apart. Polling can become webhooks later without changing the thread.
- **One "ship it" approval for the whole path**, from build to deploy. It lost: the owner merges app code, and the
  later steps' exact effects (merge commit, image digest, rendered diff) don't exist when the first is approved.
  ADR-0016 voids approvals that change, so a blanket approval would always be stale or be a blank cheque.
- **Leave the thread to the owner.** That's today. It works, but the owner is the one who notices, and the steps
  GIDEON can't take have no path at all.

## Evidence

- The Tomekeeper thread, 2026-12-16 and 17 (ledger entries of those dates): four build attempts; the push 403;
  the PR's Lint failures (golangci-lint `latest`, then the DCO); the owner's merges of tomekeeper #1–#4; master
  red on 3cb9740 and 9ab17cf, green on fbbdabd.
- GitHub: "require sign-off on web-based commits" was on and did not sign the squash merge of #1. Squash merges
  append `---------` and `Co-authored-by:` after the description.
- Master's CI publishes `:edge` and `:sha-<commit>`; a `vX.Y.Z` tag publishes the release image (Tomekeeper's
  `docs/how-to/cut-a-release.md`).

## Trade-offs and security / operational impact

- **New read surface:** CI logs of Familiar's own pull requests and their merges. Untrusted text, bounded, with the
  repository's class. A log can carry anything a test printed, including a secret a test leaked. It is shown and
  reasoned over like a repository read, never released to public research without the owner (ADR-0010).
- **New write powers:** `forge.tag` (and, if decided, `forge.settings`). Each is A2, exact-effect, through the
  outbox, with its own narrow credential. S-04 holds: a runbook or a thread can't widen a grant.
- **No new power to merge an app repository, change a workflow, or sign off.**
- **Cost:** polling is one or two API calls per open thread every 2 minutes, a few hundred an hour at most, well
  within an installation's limits. Model spend is per proposal, as now.
- **Operator burden:** approving each step. The design keeps it to one click a step, with the reason and exact
  effect on the card.

## Rollback / migration

Each part can be turned off alone. Without the watcher the thread doesn't advance by itself, and the owner starts
steps as now. Without `forge.ci.read`, GIDEON diagnoses from the checks' names and states only. Removing a grant
removes `forge.tag`. Existing builds and deployments are unchanged; a thread is an index over them, so dropping
its tables loses no work.

## Order of work

1. The watcher (§2) and `forge.ci.read` (§3): the thread starts to feel continuous ("your PR's Lint failed, here's
   why, want me to fix it?").
2. Threads in the conversation (§1), with stages reported.
3. Runbooks for Tomekeeper's release and deploy (§6), and the release step with `forge.tag` (§5).
4. The deploy step (§7), per the owner's decision on the canary.
