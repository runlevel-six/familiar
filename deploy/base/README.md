# deploy/base

Kustomize bases for familiar ([design](../../docs/design.md)). A site overlay (private, applied by the owner's GitOps)
adds the local-NVMe PVs, the owner's policy document, owner/origin/host values and
the image digest, as `../v2/overlays/example` did for the earlier design.

| Directory | What |
|---|---|
| [workers](workers/) | M1.2 worker namespace `familiar-v3-workers` (restricted): default deny, egress only to the control plane's worker API, the v3 model gateway and DNS; a token-less worker ServiceAccount; an admission policy fixing the worker pod shape (Kata, pinned image, its own token Secret only, ≤ 512Mi); the control plane provisioner's Role (pods and token Secrets here, nothing else). Apply before the control plane's provisioner is enabled |
| [model-gate](model-gate/) | The v3 model gateway (OD-15): namespace `familiar-v3-gate`, model-gate in token mode (one role, `v3-reasoning`), ingress from v3 workers only, egress to the provider API and the control plane's broker port only, an admission policy pinning the gateway; site overlay: the sealed API key and broker key |
| [control-plane](control-plane/) | The v3 control plane ([reference](../../docs/reference/control-plane.md)): namespace `familiar-v3` (restricted), its PriorityClass (above familiar's workers, never preempts), default deny, the Deployment with database and restore-witness volumes, one Service per listener, the owner Ingress behind the site's single sign-on middleware, read-only admission RBAC, Cilium policies per listener, and an admission policy that lets only the control plane run in the namespace |

What a site provides:

- Two `local-nvme` PVs on separate host directories (owner 65532, mode 0700): the database (backed up as a SQLite
  database) and the restore witness (**never** backed up or restored; ADR-0004 decision 6).
- ConfigMap `familiar-policy` (key `policy.json`, the owner's policy; no name hash, so edits activate in place),
  Secrets `familiar-control-keys` (`execution`, `csrf`) and `familiar-brokers` (`brokers.json`, key hashes only).
- An identity-aware ingress that sets `Remote-User` (two-factor, the owner alone) and the `-owner`/`-origin` args.
