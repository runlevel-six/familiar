# deploy/base

Kustomize bases for familiar ([design](../../docs/design.md)). They are generic: a site overlay, kept private and
applied by Argo CD, pins the image digests and supplies the site's values and sealed Secrets.

| Directory | What |
|---|---|
| [workers](workers/) | Worker namespace `familiar-v3-workers` (restricted): default deny; egress only to the control plane's worker API, the model gateway, the brokers each kind of worker may use, DNS and (for builders and verifiers) Go's public advisory database; a token-less worker ServiceAccount; an admission policy fixing the worker, builder and verifier pod shapes (Kata, images pinned by digest, their own token Secret only); the control plane provisioner's Role (pods and token Secrets here, nothing else). Apply before the control plane's provisioner is enabled |
| [model-gate](model-gate/) | The model gateway ([reference](../../docs/reference/model-gate.md)): namespace `familiar-v3-gate`, model-gate in token mode, ingress from workers only, egress to the provider API and the control plane's broker port only, an admission policy pinning the gateway |
| [control-plane](control-plane/) | The control plane ([reference](../../docs/reference/control-plane.md)): namespace `familiar-v3` (restricted), its PriorityClass (above familiar's workers, never preempts), default deny, the Deployment with database and restore-witness volumes, one Service per listener, the owner Ingress behind the site's single sign-on middleware, read-only admission RBAC, Cilium policies per listener, and an admission policy that lets only the control plane run in the namespace |
| [forge](forge/) | Namespace `familiar-v3-forge`: the forge broker's three roles (`forge-push` for builders and verifiers, `forge-propose` and `forge-deploy` for the control plane only), `repo-read` for reasoning workers, and `go-proxy`, the builders' only route to modules; network policies and monitoring |
| [research](research/) | Namespace `familiar-v3-research`: `web-search` (through SearXNG) and `web-read` (public HTTPS only), reached from workers only |
| [ops](ops/) | Namespace `familiar-v3-ops`: the read brokers `cluster-read`, `metrics-query`, `vuln-read` and `ceph-health`, each with its own read-only identity, and the `inventory-collect` CronJob (list-only) |
| [log-keeper](log-keeper/) | Keeps the audit lines the control plane, the model gateway and the brokers write to stdout, read through the API (`pods/log` in those namespaces only) onto its own volume. Not the workers' namespace; no broker, nothing reaches it but Prometheus |

The brokers are described in [tools/README.md](../../tools/README.md).

## What a site overlay supplies

- **Image digests.** Every familiar image in the bases is `:unbuilt` (`familiar-control`, `model-gate`,
  `familiar-tools`); the overlay pins each by digest. It also adds the control plane's `-worker-image` and
  `-builder-image` args (`familiar-worker` and `familiar-builder-go`, by digest); without them no worker or build
  starts.
- **Storage.** Two `local-nvme` PVs on separate host directories (owner 65532, mode 0700), named by the control plane's
  claims: the database (backed up as a SQLite database) and the restore witness (**never** backed up or restored;
  ADR-0004 decision 6). log-keeper's archive claim uses the `ceph-block` storage class; a site without it patches the claim.
- **Policy.** ConfigMap `familiar-policy` (key `policy.json`, the owner's policy; no name hash, so edits activate in
  place). Until it is valid, every decision is deny.
- **Control plane Secrets.** `familiar-control-keys` (`execution`, `csrf`) and `familiar-brokers` (`brokers.json`,
  key hashes only).
- **Broker Secrets.** Each broker's key to the control plane (`<broker>-v3-broker`, key `key`), the model gateway's
  provider API key, the GitHub App keys (`github-push-app`, `github-pr-app`, `github-read-app`), the deploy
  repositories' bot token (`gitea-builder-token`), the Argo CD deploy token (`argo-deploy-token`) and the research
  denylist (`web-search-denylist`). Each manifest's header lists its Secrets.
- **Site values.** The control plane's `-owner` and `-origin`, the Ingress host and its single sign-on middleware (an
  identity-aware proxy that sets `Remote-User`, two-factor, the owner alone); the forge roles' App ids, `FORKS_ORG`
  and `V3_CALLER_KEY_SHA256`; `forge-deploy`'s `DEPLOY_APPS`; `web-read`'s `SITE_DOMAINS`; and `go-proxy`'s
  `ECOSYSTEMS` if builds need npm or PyPI. The bases carry placeholders (`example.org`, `unset`, `"0"`) for these.
