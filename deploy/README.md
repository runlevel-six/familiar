# deploy

Manifests for everything familiar depends on, applied by hand with `kubectl` and `helm` (no GitOps controller yet; Tier B). This repo is the source of truth for them (A7): change the files here, then apply.

| Directory | What |
|---|---|
| [kata](kata/) | Helm values for kata-deploy (A6): the `kata` RuntimeClass, images pinned by digest |
| [access](access/) | The read-only kubeconfig ServiceAccount |
| [base](base/) | familiar's kustomize bases: control plane, workers, model gateway, research, ops and forge brokers |
| [v2](v2/) | The first two designs' manifests, overlay example and Phase 0 tests (decommissioned 2026-12-13; history) |

Site-specific material (the real overlay, the monitoring stack's values and ingress, the Matrix homeserver, app database dumps, host backup scripts, runbooks, the cluster inventory and incident notes) lives in the gitignored `local/` directory: see [Public repository, private details](../docs/v2/explanation/public-and-private.md).

## Rules (design §4.2, T4)

- **Only Jase can push or merge.** The repo is public (2026-11-23) with no collaborators, deploy keys, webhooks or app installations. A ruleset on `main` (same as kitchen-grimoire's) blocks deletion and force pushes and requires a pull request; only Jase's account bypasses it.
- **No familiar component gets a token for this repo.** The Phase 2 `propose-change` token must be scoped to a different repo (the app manifests), never this one, because this repo holds the guardrails.
- **No secrets and no site details in this repo.** It is public. Secrets are created on the cluster and listed by name only; hostnames, addresses and the like go in `local/` (`scripts/check-private.sh` enforces it).
- Claude Code (run by Jase on his laptop) may push here under Jase's account; that's Jase acting, not the agent.
