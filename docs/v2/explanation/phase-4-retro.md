# Phase 4 retro: the builder

Phase 4 ran on 2026-12-04. It let a coding agent write and run arbitrary code
for the first time:
- Claude Code builds from a design doc the owner merged.
- It runs in throwaway Kata Jobs with no internet.
- It pushes to a fork, and its work reaches the owner only as a pull request
  ([design §9.1a](../DESIGN.md), D41–D45).

This page covers:
- the exit criteria;
- what runs;
- what the first runs found;
- what is still open.

## Exit criteria

All three were met on 2026-12-04 (M4).

- **One design doc implemented end to end into a PR the owner would merge.**
  - **The doc:** stormkeep's `docs/designs/history-custom-ranges.md`. History can show a chosen year or any date range of up to 366 days, with daily points at local midnight across daylight-saving changes.
  - **The build:** issue #4 → PR #5. 2 commits, 10 files, about 580 lines, tests included. 22 Sonnet calls cost $0.61, and the build step took about 9 minutes.
  - **Review and release:** the owner reviewed the PR, tried the preview in the cluster, merged it, and released it as stormkeep v0.3.0. v0.3.0 now runs at the weather station.
- **No egress outside the allowlist; no publish attempts succeed.**
  - **Cilium:** no policy drops in the two hours around the builds.
  - **forge-broker's audit:** every request was forwarded, and none refused. Each build pushed once, to its own branch on the fork. Every read was of its own upstream or fork.
  - **Publishing:** the build step had no route to any registry, so publishing was impossible, not just disallowed.
  - **The one widening:** prefetch may now reach `storage.googleapis.com` (D44).
- **Node healthy during builds.** For the hour ending 22:20 UTC, against the same hour the day before:
  - **Failures:** no evictions, no OOM kills, no node pressure, no container restarts in any namespace.
  - **Ceph:** OSD apply latency averaged 4.5 / 125 / 4.4 ms (osd.0 / osd.1 / osd.2), against 17 / 151 / 15 ms the day before. The peak was 332 ms, against 345 ms.
  - **CPU and memory:** at most 1.9 of 12 cores busy, and at least 10.9 GiB of memory free.
  - Ceph's `HEALTH_WARN` predates the builds: it's the insecure-auth-key warning, due to be fixed at the node OS upgrade.

## What runs

| Part | Where | Holds |
|---|---|---|
| dispatcher | `familiar-system` | the PR App's key (it opens PRs, labels and comments, but can't push); RBAC to create Jobs and Secrets in `familiar-build` only |
| forge-broker | `familiar-system` | the push App's key (it can push to the forks org, and has no access to the owner's repositories) |
| model-gate `builder` role | `familiar-system`, port 8083 | its own Anthropic key, $5 an hour and $10 a day |
| prefetch, build, verify Jobs | `familiar-build`, Kata | a token for one build, one step and one branch, deleted when the step ends |
| builder image | `ghcr.io/runlevel-six/familiar-builder`, one image per Go version | Go, Claude Code, golangci-lint, misspell, betterleaks, node, git |

## What the first runs found

Five things. Each was caught before it could do harm, and each is fixed or
written down:

1. **Claude Code's beta headers depend on its flags.** The capture used
   `--output-format json`, and the Job uses `stream-json`, which adds
   `thinking-display-updates-2026-08-18`. model-gate refused the first
   in-cluster build at its first call, so nothing was spent. The fake model in
   the local rehearsal had seen all nine betas, but the list was never compared
   with the gate's. *Lesson:* record a client's behaviour with exactly the flags
   it will run with, then diff the result against the policy.
2. **GitHub refuses App pushes that carry workflow changes, even upstream's.**
   A fork that's behind its upstream's `.github/workflows/` can't be pushed to
   by an App without the `workflows` permission, and GitHub's "sync fork" API
   refuses for the same reason. This refusal was kept as an extra layer: the
   agent can never push a workflow change. The dispatcher asks the owner to
   click **Sync fork** first (D43).
3. **Secret scanners trust the repository they scan.** By default betterleaks
   honours ignore files and inline `allow` comments in the scanned repository.
   Both scans now point the ignore file at an empty directory and ignore
   inline allows. A rehearsal agent tried all three evasions, plus a config
   file. The scan before the push caught it, and the branch never reached
   GitHub.
4. **The Go module proxy redirects module zips to `storage.googleapis.com`.**
   The dry run's repository had no dependencies, so the first stormkeep
   prefetch was the first time this showed. The owner allowed that host for
   prefetch only (D44).
5. **The image's Go version must match the target's `go.mod`.**
   golangci-lint 2.12.2 can't read the compiled packages of Go 1.27, and the
   offline build can't fetch another toolchain. So there's one builder image
   per Go version, found when the stormkeep checks were rehearsed with no
   network.

**Two smaller findings:**
- **The builder's commits are unsigned.** The pod holds no key, on purpose, and stormkeep's ruleset requires signed commits. The owner squash-merges with the bypass, and GitHub signs the squash commit (D45).
- **I made my own mistake along the way.** I opened stormkeep's CI-guard PR without running its checks, and its US-spelling check failed on "labelling". The builder runs those checks; I hadn't.

## Done after the run

- **Signed builder commits** (2026-12-04). forge-broker recreates the pushed
  commits through GitHub's API, which signs them as `familiar-builder-push[bot]`.
- **CI results on builder PRs** (2026-12-04). The dispatcher labels its PRs
  `ci-passed` or `ci-failed`, and comments which checks failed. No new
  permission was needed: the PR App can read a public repository's check runs.
- **Builder PRs close their issue** (`Closes #N`).
- **Revisions with `build-fix`** (2026-12-04, D46). The builder revises its open PR from the owner's comments since the last revision and the failed CI log tails, which are marked untrusted. Nobody else's text reaches the agent. Tested with a drive-by commenter's text and a CI log carrying instructions; both are verified in the dispatcher's tests.

- **Operations** (2026-12-04):
  - forge-broker and the dispatcher expose metrics and have alerts ([Alerts](../reference/alerts.md#builder)).
  - log-keeper keeps their audit lines and the build Jobs' output past rollouts and the Jobs' one-day TTL.
  - Reference pages for both, and [a how-to for adding a repository](../how-to/add-a-repo-to-the-builder.md).

## Everything, live, on the sandbox (2026-12-04)

A second real cycle in `builder-sandbox`, run with the owner's authorization
while they were away, exercised everything built after M4:

1. **Build:** design doc `shout.md` → issue #6 → PR #7 (verify passed). Its one commit arrived **verified**, from `familiar-builder-push[bot]`.
2. **CI reporting:** after `ci-approved`, CI passed and the dispatcher labelled the PR `ci-passed`.
3. **Revision:**
   - **The feedback:** a changes-requested review, an inline comment on `main.go` and a PR comment, then `build-fix`.
   - **What the agent got:** exactly those three notes, oldest first, and no CI section, since CI had passed.
   - **The revision:** two new commits, both verified, that did all three things asked. Verify passed. The `ci-*` labels were reset, and after `ci-approved` again, CI passed and was labelled.
4. **Merge:** squashed (verified); issue #6 closed through `Closes #6`.
5. **Records:** log-keeper kept the build Jobs' output, the broker counted 0 refusals and 2 signed commits, and the dispatcher counted the revision.

## Still open

- **An in-cluster Go module proxy,** in place of prefetch's access to
  `storage.googleapis.com`.
- **Automatic fork syncing.** This needs a third App with the `workflows`
  permission, held by the dispatcher only.
- **Private repositories:** deferred to a later phase (D47).
- **Python** (wheels only, from a hashed lock file).
