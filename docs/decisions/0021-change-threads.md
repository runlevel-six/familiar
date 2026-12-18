# ADR-0021: Change threads: from a request to production in one conversation

- Status: accepted (owner, 2026-12-17). The owner accepted the design (the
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

### 6. Each app's profile says how it ships

Tomekeeper was the first example, not the template. A survey of the owner's ten deployed apps on 2026-12-17
found the thread's shape holds everywhere, but three things vary by app:

- **How it releases.** Every app tags `v*` and its CI publishes the image on the tag. But only one keeps a
  changelog with GitHub releases, three have a release check, and the deploy repos pin `0.15.0`, `v0.4.2`
  or `v0.5.1@sha256:…`.
- **How its schema changes reach the database.** Three kinds, which decide the deploy step and whether a
  rollback is safe:
  - **none** (three stateless apps): rollback is trivially safe;
  - **SQLite migrated at start-up** (five apps): the deploy is a rollout. A rollback puts an older binary on a
    newer schema, which is untested;
  - **an explicit migrate step behind a schema check** (two Postgres apps): the migration must run before the
    rollout (an Argo CD PreSync hook), and an automatic rollback of a release that adds one fails. The survey
    found the second of these without its hook, as Tomekeeper had been. It was fixed the same day.
- **What is at stake.** One app trades with real money, one is a network path, one is a family member's.

So each app has a **profile**, kept **in its deploy repo** (owner, 2026-12-17). The deploy repos are private,
and a profile names site details: the deploy files to bump, hooks, secret names, health checks. A profile may
point into the app's own repository for steps that are already public there and safe to be, such as
Tomekeeper's `docs/how-to/cut-a-release.md`. Nothing site-specific moves into a public repository.

A profile holds:

- **release:** the steps, or a pointer to them; the version scheme (a minor version when a migration is added);
  how the tag becomes an image tag; the release check, if any;
- **schema:** none, at start-up, or explicit, and the hook that runs it;
- **deploy:** the files and image references to bump, and the health signals to watch;
- **deploy tier** (§7).

**Approving a profile is merging it.** The owner already reviews and merges deploy-repo PRs. Familiar reads the
profile at the commit it was merged at, and that commit is the approved version (the ADR-0017 registry entry
names it). GIDEON drafts an app's first profile from its repository and CI, and proposes changes later, each as a
deploy-repo PR. A profile confers no power (ADR-0017): its steps are still proposals and grants. Rules for every
project, like the DCO rule (ADR-0014 amendment, 2026-12-17), stay site notes the owner confirms.

Third-party apps (media servers, photo galleries, search, sync) don't fit a code-change thread: their changes
are upstream version bumps. They are out of scope here.

### 7. Deploy tiers

How far Familiar goes after the deploy PR is set **per app**, in its profile, by the owner:

| Tier | The owner | Familiar | Fits |
|---|---|---|---|
| **Watch** (the default for every app) | merges the deploy PR; Argo CD syncs as now (auto-sync and self-heal stay on) | watches the rollout and health for the app's window, reports into the thread, and on failure proposes a revert PR | everything |
| **Deploy** (ADR-0016) | approves the exact rendered diff | merges, syncs, watches, rolls back, and suspends on failure; the app moves to manual sync | apps where rollback is proven safe and the stakes are low |
| **Watch only, permanently** | as Watch | as Watch; never more | apps the owner names: money, network paths |

The Deploy tier reaches an app only when the owner sets it, after Watch has a record there, and after its
rollback has been tested. For an app with an explicit migrate step, Familiar refuses automatic rollback of a
release that adds a migration: the card says so, and a failure suspends and goes to the owner.

Watching needs read access to the Argo CD application (its sync and health), which Familiar's read-only cluster
access doesn't cover yet. It is the §2 watcher pointed at Argo CD.

### 8. Open decisions for the owner

1. **The release tag: its own approval, or part of merging the release PR?** Decided (owner, 2026-12-17):
   **separate.**
   - Separate (recommended): the tag is an effect in its own right. The card shows exactly which commit gets
     which tag, after the merge commit exists.
   - Folded: the release PR's description says "merging this tags vX.Y.Z at the merge commit". One click less,
     but the approval comes before the exact commit is known.
2. **The deploy flow beyond the canary:** for `tomekeeper-deploy` now, or after more canary runs? Decided (owner,
   2026-12-17): **per app, with Watch as the default** (§7). No app gets the Deploy tier yet.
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
3. Profiles in each deploy repo (§6), drafted by GIDEON, and the release step with `forge.tag` (§5).
4. The Watch tier for every app (§7): read access to the Argo CD applications.

## Implementation record

- **Step 1, watching and CI logs (2026-12-17).**
  - Forge broker, propose role: `POST /v3/watch` (a pull request's state; the check runs on its head and, once
    merged, on its merge commit) and `POST /v3/ci-log` (a GitHub Actions job's log tail, 64 KiB, cleaned). The
    log's redirect to blob storage is followed by hand, without the token.
  - Control plane: migration 22 (`forge_watch`), and `WatchPass` in the scheduler, one look per pull request
    every 2 minutes. Events go to the thread as `evidence` with a `forge` field: checks failed or passed, merged,
    the merge commit's checks, closed. Failed checks and finished post-merge checks wake a Blocked thread; the
    others are only reported. A build a follow-up continues stops being watched. Pull requests that existed
    before step 1 start done.
  - `POST /w/ci-log`: only a check the watcher saw fail, only on a build of the caller's own thread, and only if
    policy allows `forge.ci.read` on `repo:<id>`. It is in conversation scopes and the read-only action set, and
    the policy needs a grant and an allow rule for it.
  - GIDEON: a `read_ci_log` tool, a label for forge events, and instructions to diagnose and suggest the fix. The
    proposal card for "Ask for changes" comes in step 2.
  - Front door: forge events render as cards (the event, the pull request link, the failed checks as text).
  - Private repositories need `Checks: read` and `Actions: read` on the read-only App (owner action, when one
    needs it).
- **Step 2, threads and next-step proposals (2026-12-17).**
  - Migration 23 (`thread_proposals`). GIDEON proposes a next step with `propose_changes` (to a completed build
    of its own thread that has a pull request) or `propose_owner_action` (an exact change only the owner may
    make: a CI workflow, a repository setting, an App permission). There are at most three pending per
    conversation.
  - `GET /api/thread-proposals`, and `POST …/{id}/decide`: approving changes starts the follow-up build (the same
    path as the "Ask for changes" button, with the owner's edited text and spend limit); "done" closes an owner
    action; "reject" either. The decision goes into the conversation as evidence, without waking it.
  - `GET /api/assignments/{id}/thread`: the builds a conversation started, and their follow-ups, with what the
    watcher last saw of each pull request.
  - Front door: "Next steps GIDEON proposes" on the waiting page (counted in the badge), and "This conversation's
    work" on the conversation page, giving each build's stage in words.
  - This is §5's settings decision as built: repository settings are owner actions for now.
- **Step 3, profiles and the release (2026-12-17).**
  - Policy `repos[].deploy_repo` links an app to its deploy repository: another, kustomize repository, checked
    when the policy loads. GIDEON's context lists the project's repositories and the deploy repositories they
    name (its `repositories` tool).
  - Profiles are `PROFILE.md` in the deploy repository (`docs/how-to/write-an-app-profile.md`). A deploy build's
    builder reads it in its own workspace. So GIDEON's conversation never pulls private deployment details in,
    and its class stays as it was.
  - Release tags: GIDEON proposes one (`propose_release_tag`) on a merged build of its thread. Its merge commit,
    as the watcher saw it, is fixed in the proposal. It is refused if the checks after the merge failed. The
    owner approves that tag on that commit.
  - The deploy role's optional `/v3/tag` (a release App with Contents: write, unset by default) creates an
    annotated `vX.Y.Z` tag only if the commit is on the default branch. The same tag on the same commit is a
    retry; on another commit, a refusal. No other ref, no move, no delete. Without the App, approval fails and
    says so: the owner tags by hand and marks the step done.
  - The release watch follows the workflow runs the tag's push started (the propose role's
    `/v3/release-status`, read-only), and reports `released`, `release_failed`, or, after 2 hours,
    `release_not_seen`. It wakes the conversation for the deploy build.
  - Migration 23 holds both tables (it wasn't deployed before step 3).
- **Step 4, the Watch tier (2026-12-17).**
  - A deploy repository's policy entry may name `watch_app`, the Argo CD application it deploys. When the owner
    merges a deploy build's pull request there, the watcher starts a deploy watch (migration 24).
  - The deploy watch reads the application through the deploy role's `/v3/app-status`: its own get-only Argo token
    (`ARGO_WATCH_TOKEN_FILE`) and allowlist (`WATCH_APPS`), never the sync token.
  - Reports: `deployed` (running the merge commit, Synced and Healthy for the observation window,
    `observe_minutes` or 5; not waking); `deploy_unhealthy` (Degraded or Missing at the merge commit) and
    `deploy_not_seen` (not running it after 30 minutes), which wake the conversation, where GIDEON diagnoses and
    may propose a fix or a revert build. Familiar never syncs or rolls back in this tier.
  - `watch_app` stays unset until the owner mints the watch token. Without it a watch couldn't read the app, and
    would report `deploy_not_seen`.

- **Retried builds stay in the thread** (2026-12-18, migration 25). The owner found that Retry build started an
  unlinked build: its pull request's checks would never reach the conversation. Retry is now a server route
  (`POST /api/assignments/{id}/retry`, owner only; only a failed or cancelled build, one live retry at a time). It
  copies the old build's spec on the server and records `retry_of`. The thread walk and the thread's build list
  follow `retry_of` as they follow `follows`. A plain retry starts from the base branch. A retried follow-up
  (asked-for changes) works on the branch it followed again, so the change it adjusts is kept.
