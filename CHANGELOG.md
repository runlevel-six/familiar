# Changelog

All notable changes to familiar. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and
versions follow [Semantic Versioning](https://semver.org/) from 1.0.0. Before 1.0.0 the project was built in
milestones (M0–M5, [design §13](docs/design.md)); its day-by-day record is the [ledger](docs/records/progress.md).

## [1.0.0] - 2026-12-30

The first release of familiar v3: GIDEON, an AI engineering colleague for a self-hosted Kubernetes site, behind
controls the model can't change. 1.0.0 is the design's M5 exit, with M5.2 (integrations) deferred to the first
release after it.

### Added

- **One front door** behind the site's single sign-on, installable on a phone: Home built around what needs you
  (one card per decision, then what's working, waiting and your turn), conversations with a project's notes and
  context, builds, deployments, research, knowledge, scheduled work and the site map. Phone notifications that
  carry no content.
- **Conversations as threads** ([ADR-0021](docs/decisions/0021-change-threads.md)): a conversation keeps the
  builds it proposed, their follow-ups and retries; GIDEON proposes next steps (changes to an open pull request,
  an action only the owner can take, a release tag), and watches pull requests, checks and rollouts it doesn't
  carry out.
- **Delegated software engineering** ([ADR-0014](docs/decisions/0014-delegated-engineering.md)): builds in a
  Kata sandbox on Go, Node.js and Python repositories, verified by a separate pod with no credential on exactly
  the offered commit, proposed as pull requests; private GitHub repositories; repository reads in conversations.
- **A code and security review of each change** ([ADR-0027](docs/decisions/0027-review-before-merge.md)): a second
  reader checks a build's change for bugs and security problems before it is offered; serious findings go back to
  the builder once, and the rest are on the build's page, apart from the checks. It advises: read the diff.
- **What work costs**: what is left of the month's model budget on Home, and an estimate from finished builds before
  you approve one.
- **Where and how hard models run** ([ADR-0028](docs/decisions/0028-where-and-how-hard-models-run.md)), all optional:
  public work processed anywhere and everything else only in the US, decided by the control plane and set by the
  gateway; a first effort for builds, raised after a failed verification; and another model for summaries.
- **Controlled deployments** ([ADR-0016](docs/decisions/0016-deployment-effects.md)): a verified change is
  approved by its exact effect, merged and synced, watched for health, and rolled back on its own when the app
  doesn't stay healthy, with the repository's deployments suspended until the owner resumes them.
- **Site knowledge**: an inventory of what runs, endorsed by the owner; the site map from network policies, a page
  for each thing, and what a deployment touches on its approval card
  ([ADR-0024](docs/decisions/0024-site-map.md)); resource history and right-sizing proposals.
- **Responsibilities and alerts**: owner-defined scheduled work and alert-triggered investigations, deduplicated
  and bounded.
- **Skills** ([ADR-0017](docs/decisions/0017-skills-and-earned-autonomy.md)): reusable procedures approved one
  exact version at a time, which only narrow what a task may do; promotion evidence for standing authority, which
  only the owner grants.
- **Work that waits instead of failing** ([ADR-0022](docs/decisions/0022-park-dont-fail.md)): a build's work
  time counts only while it runs; Familiar's own faults make work wait and resume, with a note where it stopped.
  Scheduled work that reaches a spending limit waits too, and a phone notice says so.
- **Another project's records on request** ([ADR-0025](docs/decisions/0025-cross-project-access.md)): a
  conversation asks; the owner approves for that conversation only.
- **Model classes** ([ADR-0026](docs/decisions/0026-model-classes.md)): choose a class of model; a newer version is
  offered once and used only when you say so, and work keeps the version it started with. Opus 5.5 and 5.6.
- **Decisions where the work is discussed**: a build, a change or a release tag GIDEON proposes is approved in its
  conversation as well as on Home. A project whose policy grants no web research says so before a conversation
  starts, and GIDEON isn't offered search there.

### Security

- Every action goes through a broker that holds the only credential for it and asks the control plane, which
  decides from the owner's policy; default deny, fail closed; execution tokens fenced on cancel.
- Data classes only rise; private work reaches the public only through a release the owner approves by its
  exact text.
- Approvals bind to the exact effect and expire; deployments re-check their preconditions before each step.
- Audit lines come only from enforcement points and are kept for 400 days by log-keeper.
- Two red-team passes ([2026-12-14](docs/records/redteam-2026-12-14.md),
  [2026-12-20](docs/records/redteam-2026-12-20.md)) with the model assumed hostile; every finding of medium
  severity or above is fixed. Acceptance cases: [record](docs/records/acceptance-2026-12-20.md).
- CI scans the whole history for secrets (betterleaks, pinned) and for site-revealing wording on every push.
- A security review of the whole codebase before release. Fixed: the forge broker decides every git fetch request,
  not only the ref listing; the Go module proxy's checksum-database route can't name another host; and a build
  of non-public data can't make the public module mirror fetch a module path it chose (which would have sent that
  path, and anything encoded in it, to the host it names). Such builds use modules the mirror already has; only
  builds of public data may have it fetch new ones.
- [SECURITY.md](SECURITY.md): report vulnerabilities privately through GitHub.

### Known limitations

- No ResourceQuota backs Familiar's own admission in its namespaces (accepted for 1.0).
- Degraded storage isn't an admission input, and running work isn't suspended under pressure.
- Verification runs the candidate's own checks, and the automatic review reads untrusted code in the builder's
  sandbox; the owner's review of the diff is the control.
- What was added after the second red-team pass (model classes, the review of a change, holds for warm prompts, where
  requests run) has fixture tests but no red-team pass of its own.
- A check that fails on the pull request of a build proposed outside a conversation (by a scheduled review, say) shows
  on the build's page, but no conversation is woken and no notice is sent.
- One site has run it so far; the deployment guide hasn't been followed on another.
- "What deploying touches" is the site as it is, not as the change would leave it.
- Low-severity findings still open are listed in the [2026-12-20 red-team record](docs/records/redteam-2026-12-20.md).

### Deferred

- M5.2, integrations Familiar proposes (with separate install and grant approvals), and the acceptance cases that
  depend on it (T-33's integration half, T-34): the first feature after 1.0.
