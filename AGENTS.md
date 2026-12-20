# Working on familiar

## Public repository disclosure policy

This repository is public. Treat tracked files, commit messages, pull requests, screenshots, generated
documentation and CI output as public information.

Keep the following in the private `local/` repository (its own git repository, gitignored here, never pushed):

- actual site inventory, topology, identifiers and configuration;
- installed versions observed on a live site;
- capacity, utilization, scheduling measurements and rollout history (what was deployed when);
- site-specific security findings, incidents and verification evidence;
- raw command output, and summaries that reveal the same private facts.

Publish supported architectures, design decisions, software limitations, generic requirements, synthetic
examples and reproducible fixture tests.

When work is verified on a live deployment, publish the software outcome ("verified on a live deployment; the
evidence is in the private ledger") and record the operational evidence in `local/docs/v3/ops-ledger.md`. Label
synthetic data clearly. Product-level security findings are published once fixed, without site details.

Before committing, review the staged diff and the proposed commit message. Ask what a reader could learn about a
real installation even if no private name, address or credential appears. Run the private-data checks in the
trusted environment (`scripts/check-private.sh`, with `local/denylist.txt`, through the pre-commit hook). If the
private denylist is unavailable, report that coverage gap. Never copy the denylist into public CI.
`scripts/check-disclosure.sh` (in CI) flags new measurements and live-rollout wording for this review; it is a
prompt for judgment, not proof.

## Other rules

- Stage explicit paths; never `git add -A` (other work may be in the tree).
- New source files start with `SPDX-License-Identifier: Apache-2.0`.
- Run `scripts/check.sh -race` before pushing.
