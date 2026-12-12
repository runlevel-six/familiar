# deploy/v3

Kustomize bases for familiar v3 (branch `v3`; docs/v3/). **Drafts for owner review: nothing here is applied.**
A site overlay (private) adds the local-NVMe PVs, the owner's policy document, owner/origin/host values and
the image digest, as `overlays/example` does for v2.

| Directory | What |
|---|---|
| [control-plane](control-plane/) | The v3 control plane ([reference](../../docs/reference/control-plane.md)): namespace `familiar-v3` (restricted), its PriorityClass (above familiar's workers, never preempts), default deny, the Deployment with database and restore-witness volumes, one Service per listener, the owner Ingress behind the site's Authelia middleware, read-only admission RBAC, Cilium policies per listener, and an admission policy that lets only the control plane run in the namespace |

What a site provides:

- Two `local-nvme` PVs on separate host directories (owner 65532, mode 0700): the database (backed up as a SQLite
  database) and the restore witness (**never** backed up or restored; ADR-0004 decision 6).
- ConfigMap `familiar-policy` (key `policy.json`, the owner's policy; no name hash, so edits activate in place),
  Secrets `familiar-control-keys` (`execution`, `csrf`) and `familiar-brokers` (`brokers.json`, key hashes only).
- An identity-aware ingress that sets `Remote-User` (two-factor, the owner alone) and the `-owner`/`-origin` args.
