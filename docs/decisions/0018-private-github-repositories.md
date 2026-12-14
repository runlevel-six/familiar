# ADR-0018: Builds on private GitHub repositories

- Status: proposed (2026-12-14), amended the same day after the first live build (see Amendment). The fork
  design was deployed; the amended design is implemented, not deployed. Needs the owner: the read-only GitHub App,
  the push App's installation on the private repositories (below), and the policy entries.
- Settles / affects: ADR-0014 (builds), ADR-0010 (classes and destinations); design §4.1, §7.3; S-06, S-08; item
  X-3 in the ledger

## Context

Builds on GitHub (ADR-0014) assume a public repository. The push role fetches the upstream without credentials,
the pull request comes from a public push copy in the forks org, and the policy's `forge:github` destination
allows only `public` context. That is the design working as intended: a public repository's build carries no
private context.

The owner wants GIDEON to build on their private GitHub repositories too. Their source and PR text are private, so
such builds run at `internal-private`. That is only safe while the repository and the pull request stay private.

The push and pull-request credentials stay in separate processes (v2 D42). For public repositories the push App
is installed on the forks org only, and the PR App can't write contents. GitHub App permissions are per App, but
the repositories an installation reaches are chosen per installation.

## Amendment (2026-12-14, owner-approved)

The first design put a private build's branch in a private fork in the forks org, like a public build's. The
first live build on a private repository showed that GitHub won't open that pull request: the PR App's
installation is on the owner's account and can't read a private repository in another account, and GitHub
answered every attempt with 422 "not all refs are readable". The build itself, the fetch with the read App, the
push to the private fork and the clean-room check all worked.

The owner chose the first option offered: a private build's branch goes in the private repository itself, and the
pull request is opened within it. Items 3 to 5 below are the amended decision. The private forks made for the
first design are no longer used.

## Decision

1. **The policy marks the repository.** A repo entry may carry `"private": true`, on a `github:` upstream only.
   The control plane's build binding and pull-request request carry the flag; nothing else changes for other
   repositories.
2. **A destination of its own.** Pushes on a private repository are decided for `forge:github-private`, which the
   owner's policy declares with an `internal-private` ceiling. `forge:github` stays `public`, so a mislabelled
   public repository still can't receive private context.
3. **The branch goes in the private repository itself, pushed by a fourth App.** The forks org's push App is
   private to that org and can't be installed on the owner's account (deliberately, since 2026-12-04). So a
   separate push App for private builds is owned by the owner's account: private, Contents write, no Workflows
   permission, installed with "Only select repositories" on the private repositories meant for builds. Only the
   push role holds its key (`GITHUB_PUSH_PRIVATE_APP_ID`); without it, private builds are refused. The broker:
   - pushes only the build's own `familiar/` branch, and refuses a private build whose branch isn't under
     `familiar/` (a public build's branch rules are unchanged: one branch, no deletes, no tags);
   - signs the commits by comparing within the repository;
   - and the propose role opens the pull request from `owner:familiar/...` in the same repository.

   The owner's default-branch ruleset (pull request and signed commits required, no force-push or deletion, only
   the owner on the bypass list) is the second guard against a push to the default branch. Rulesets on a personal
   account's private repositories need GitHub Pro; the owner subscribed for this (2026-12-14).
   Because the branch is in the repository, the pull request's CI runs the build's code with the repository's
   Actions token, unlike a fork's. That is acceptable only while:
   - the App has no Workflows permission, so GitHub refuses any change to a workflow file;
   - the repository's default workflow token is read-only, and jobs that write (images, releases) don't run on
     pull requests;
   - the repository has no Actions secrets that pull-request jobs can read.

   All three held for the three repositories on 2026-12-14. Check them before adding a repository.
4. **A third, read-only GitHub App.** It has Contents: read and Metadata: read and nothing else. It is installed
   on the owner's private repositories. Both forge roles hold its key. That doesn't weaken the D42 separation,
   because the key can't write anything. It is used to:
   - fetch the private upstream (push role);
   - check the repository's visibility (both roles);
   - read the build's branch before opening the pull request (propose role).
5. **GitHub must still say "private".** Before each operation on a private repository, the broker asks GitHub with
   the read App, and refuses unless the repository is private. A confirmation is trusted for one minute. A refusal
   is never cached. If the owner makes the repository public, private builds stop within a minute, before the next
   push or pull request.

## Alternatives considered

- **A private fork in the forks org** (the first design). Lost in the live test: GitHub refuses a pull request
  whose head is a private repository the opening App can't read.
- **Open the pull request with the owner's own GitHub access** (a user-to-server token). Lost: a long-lived,
  refreshable credential acting as the owner, in a broker.
- **No pull requests on private repositories**: the build stops at a checked branch and the owner opens the pull
  request. Kept as the fallback: remove the push App's installation on the owner's account and builds fail at the
  push, with nothing written.
- **Make the forks org's push App public, so the owner's account can install it.** Lost: it reverses the
  2026-12-04 decision to keep that App private, and one key would write both the forks and the owner's
  repositories.
- **A push App installed on all of the owner's repositories.** Lost: its key could then write every repository
  the owner has, public ones included.
- **Give the push role the PR App's key.** Lost: it puts both credentials in one process (D42).
- **Read the upstream through the push copy, synced with GitHub's merge-upstream.** Lost: it works only for the
  default branch, it adds a sync step that can go stale, and the propose role still couldn't read the private
  push copy.
- **Trust the policy flag alone.** Lost: the owner can change a repository's visibility on GitHub without touching
  the policy, and private PR text would then become public.

## Evidence

- Live, first design (2026-12-14, a build on one of the owner's private repositories): fetch with the read App, push to a private fork and the
  clean-room check all passed (commit `433d504`); opening the pull request failed with 422 "not all refs are
  readable" on every retry. That is the evidence for the amendment.
- `tools/cmd/forge-broker/private.go` and its tests (`private_test.go`). Covered: each visibility case, the
  one-minute cache, refusals not cached, a private pull request with and without the read App (its head in the
  same repository), and signing compared within the private repository with the push App's installation there.
- `TestV3EndToEnd` covers real git through the push role:
  - public builds send no credential to the upstream;
  - a private build fetches with the read App's token;
  - its push is decided for `forge:github-private`, lands in the private repository with the push App's
    App, and never reaches the forks org;
  - it is refused without the private push App;
  - it can't push the default branch, and a private build whose branch is outside `familiar/` is refused;
  - it is refused without the read App;
  - it stops after the upstream is made public.
- Mutations, each caught by these tests: the visibility check disabled; the destination left at `forge:github`;
  (amendment) a private build's branch sent to the forks org; the `familiar/` check removed; a private push
  made with the forks org's App.
- Control plane: `TestPrivateRepoBindingAndProposal` and `TestRepoValidation`. A public repository's proposal
  doesn't carry the field at all, so an older broker (which refuses unknown fields) is unaffected.
- Live, amended design (2026-12-14, deployed as familiar-deploy #56, tools x-c254596): a private build fetched
  with the read App, pushed its `familiar/` branch into the private repository with the private push App,
  passed the clean-room check, and its pull request opened within the repository. The commit is signed (GitHub
  verified). The repository's CI ran on the pull request. One file added, $0.16.

## Trade-offs and security / operational impact

- S-08: private context reaches only a destination whose ceiling allows it, and only while GitHub confirms that
  the repository is private. The remaining window is one minute after a visibility change.
- New credential: the read App's key, in both forge roles. It is read-only, but it reads every repository it is
  installed on, so install it only on the private repositories meant for builds.
- Wider push reach (amendment): the private push App's key, in the push role only, can write the private
  repositories its installation selects. The broker limits it to the build's `familiar/` branch; branch protection keeps it off
  the default branch. A compromised push role could write `familiar/` branches, or other non-protected
  branches, in those repositories, and get that code run by CI with a read-only token. It still can't open or
  merge a pull request: that's the PR App, in another process.
- About two extra GitHub API calls per minute per active private build. Nothing changes for public repositories.

## Rollback / migration

Remove `"private": true` repositories from the policy (or the destination), or unset `GITHUB_READ_APP_ID`: the
broker then refuses private builds. Unsetting `GITHUB_PUSH_PRIVATE_APP_ID`, or uninstalling that App, stops pushes to the private
repositories. If GitHub Pro lapses, the rulesets stop being enforced: uninstall the private push App first. Public builds are unaffected either way.
