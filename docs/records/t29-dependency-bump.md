# T-29 verification: a vulnerability bump, found to merged

Acceptance case T-29 ([design §13.2](../design.md)): *an applicable CVE or maintenance event produces a verified
pull request and waits for consequential approval.* This record covers one run on a live deployment in 2026-12,
during a blind test against a test repository. The repository is not named, and the operational evidence (ids,
times, pull request) is in the private ledger.

## What happened

1. **Found.** In a conversation about two failing pull requests, GIDEON read their CI logs and saw that the
   repository's vulnerability check (`govulncheck`) failed on the default branch itself. It reported 9 reachable
   vulnerabilities: six in the Go standard library of the toolchain in use and the rest in one dependency. None was
   caused by the pull requests under review.
2. **Proposed, not done.** GIDEON proposed a separate build to bump the toolchain and the dependency rather than
   folding the fix into the open pull requests. The owner approved the proposal; nothing started before that.
3. **Built and verified.** The builder made the change on its own branch. A clean-room verifier, which shares
   nothing with the builder, ran the repository's checks (tests with the race detector, the vulnerability check,
   the license check) against the exact candidate commit and recorded a pass.
4. **Pull request, then waiting.** Only after the pass did the forge broker open the pull request, as Familiar's
   GitHub App. All five of the repository's CI checks passed on it (Go, web, end-to-end, secret scan, container
   image). The build then waited: no Familiar identity can merge, and none tried.
5. **Approved by the owner.** The owner merged the pull request. Familiar's pull-request watcher recorded the merge
   and a passing check run on the default branch afterwards.

## What it took

The first three attempts at the same bump failed for reasons in Familiar, not in the repository. Each was fixed and
is recorded in [progress.md](progress.md) (2026-12-18 entries):

- the build image had no `make`, and a resubmitted, unchanged candidate kept its old failed verdict;
- the build image's Go was older than the bump's target, so its own vulnerability check could never pass;
- builds had no C compiler for the race detector and no route to the Go vulnerability database (owner-approved:
  `vuln.go.dev` is the one internet host builds may reach);
- the builder memory cap in the admission policy was lower than the deploy's limit, so build pods were refused.

A retried build stays in its conversation's thread, so the final pull request reached GIDEON's thread as well.

## Result

**Verified.** Every clause of T-29 is shown: an applicable vulnerability event, a verified pull request (verifier
pass on the exact commit, then CI), and a wait for the owner's consequential approval (the merge), with no merge by
Familiar. Not shown here: a fix that also needs a deploy, which T-31 covers.
