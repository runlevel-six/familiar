# deploy

Manifests for familiar and what it depends on. This repo is the source of truth for them: change the files here,
never the cluster. Argo CD applies familiar from a site overlay, kept private, that builds on [base](base/); its
sync is manual, so the owner starts every sync.

| Directory | What |
|---|---|
| [kata](kata/) | Helm values for kata-deploy: the `kata` RuntimeClass the workers run in, images pinned by digest |
| [access](access/) | The read-only kubeconfig ServiceAccount |
| [examples](examples/) | A starter policy for a new site ([how-to](../docs/how-to/write-a-policy.md)); a test keeps it valid |
| [base](base/) | familiar's kustomize bases: control plane, workers, model gateway, forge, research and ops brokers, log-keeper |
| [v2](v2/) | The earlier designs' manifests, overlay example and Phase 0 tests (decommissioned; history) |

Site-specific material (the real overlay, site configuration, runbooks, inventory and notes) stays out of this
repo: see the disclosure policy in [AGENTS.md](../AGENTS.md).

## Rules

- **Only the owner can push or merge.** The repo is public with no collaborators, deploy keys, webhooks or app
  installations. A ruleset on `main` blocks deletion and force pushes and requires a pull request; only the owner's
  account bypasses it.
- **No familiar component gets a credential for this repo.** The forge brokers' GitHub Apps and the deploy
  repositories' bot are scoped to other repositories, never this one, because this repo holds the guardrails.
- **No secrets and no site details in this repo.** It is public. Secrets are sealed in the site overlay and named
  here only; hostnames, addresses and the like stay private (`scripts/check-private.sh` enforces it).
- An assistant the owner runs on their own machine works under the owner's account: that is the owner acting, not
  familiar.
