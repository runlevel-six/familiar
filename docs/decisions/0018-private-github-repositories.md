# ADR-0018: Builds on private GitHub repositories

- Status: proposed (2026-12-14). Implemented; not deployed. Needs the owner: a read-only GitHub App (below) and
  the policy entries.
- Settles / affects: ADR-0014 (builds), ADR-0010 (classes and destinations); design §4.1, §7.3; S-06, S-08; item
  X-3 in the ledger

## Context

Builds on GitHub (ADR-0014) assume a public repository. The push role fetches the upstream without credentials,
the pull request comes from a public push copy in the forks org, and the policy's `forge:github` destination
allows only `public` context. That is the design working as intended: a public repository's build carries no
private context.

The owner wants GIDEON to build on their private GitHub repositories too. Their source and PR text are private, so
such builds run at `internal-private`. That is only safe while the repository, its push copy and the pull request
stay private.

The push and pull-request credentials stay in separate processes (v2 D42). The push App is installed on the forks
org only, and the PR App can't write contents. GitHub App permissions are per App, not per installation: installing
the push App on the owner's account would let it write the owner's repositories.

## Decision

1. **The policy marks the repository.** A repo entry may carry `"private": true`, on a `github:` upstream only.
   The control plane's build binding and pull-request request carry the flag; nothing else changes for other
   repositories.
2. **A destination of its own.** Pushes on a private repository are decided for `forge:github-private`, which the
   owner's policy declares with an `internal-private` ceiling. `forge:github` stays `public`, so a mislabelled
   public repository still can't receive private context.
3. **A third, read-only GitHub App.** It has Contents: read and Metadata: read and nothing else. It is installed
   on the owner's private repositories and on their push copies. Both forge roles hold its key. That doesn't weaken
   the D42 separation, because the key can't write anything. It is used to:
   - fetch the private upstream (push role);
   - name the base commit when signing, since the push App can't see the upstream (push role);
   - read the push copy's branch before opening the pull request (propose role).
4. **GitHub must still say "private".** Before each operation on a private repository, the broker asks GitHub with
   the read App, and refuses unless:
   - the upstream is private;
   - the push copy is private;
   - the push copy is a fork of that upstream.

   A confirmation is trusted for one minute. A refusal is never cached. If the owner makes the repository
   public, private builds stop within a minute, before the next push or pull request.
5. **Push copies are private forks in the forks org**, made by the owner (or with the owner's approval), as for
   public repositories. The broker doesn't create them.

## Alternatives considered

- **Install the push App on the owner's account.** Lost: App permissions are per App, so its key could write the
  owner's repositories directly.
- **Give the push role the PR App's key.** Lost: it puts both credentials in one process (D42).
- **Read the upstream through the push copy, synced with GitHub's merge-upstream.** Lost: it works only for the
  default branch, it adds a sync step that can go stale, and the propose role still couldn't read the private
  push copy.
- **Trust the policy flag alone.** Lost: the owner can change a repository's visibility on GitHub without touching
  the policy, and private PR text would then become public.

## Evidence

- `tools/cmd/forge-broker/private.go` and its tests (`private_test.go`). Covered: each visibility case, the
  one-minute cache, refusals not cached, a private pull request with and without the read App, and the base
  commit taken from the read App when signing.
- `TestV3EndToEnd` covers real git through the push role:
  - public builds send no credential to the upstream;
  - a private build fetches with the read App's token;
  - its push is decided for `forge:github-private`;
  - it is refused without the read App;
  - it stops after the upstream is made public.
- Two mutations, each caught by these tests: the visibility check disabled, and the destination left at
  `forge:github`.
- Control plane: `TestPrivateRepoBindingAndProposal` and `TestRepoValidation`. A public repository's proposal
  doesn't carry the field at all, so an older broker (which refuses unknown fields) is unaffected.
- To verify live once deployed:
  - GitHub allows forking a user-owned private repository into the forks org;
  - comparing a commit SHA against a branch works within the private fork network;
  - a pull request from a private fork opens on the private upstream.

## Trade-offs and security / operational impact

- S-08: private context reaches only a destination whose ceiling allows it, and only while GitHub confirms that
  the repository is private. The remaining window is one minute after a visibility change.
- New credential: the read App's key, in both forge roles. It is read-only, but it reads every repository it is
  installed on, so install it only on the private repositories meant for builds and on their push copies.
- About two extra GitHub API calls per minute per active private build. Nothing changes for public repositories.

## Rollback / migration

Remove `"private": true` repositories from the policy (or the destination), or unset `GITHUB_READ_APP_ID`: the
broker then refuses private builds. Public builds are unaffected either way.
