# Familiar v3 — migration and rollback plan (M0.4)

Rules (design §12): v2 keeps running and keeps its protections until each v3 replacement is verified;
no two generations beyond measured capacity; data migrations are explicit and reversible; nothing is
deleted until the owner accepts recovery; GIDEON never performs its own security-plane migration (the owner
and the laptop coding agent do, with the owner's approval per cluster change).

## What exists and where it goes

| v2 component | v3 fate | When | Rollback |
|---|---|---|---|
| model-gate | kept; reservation change deployed (ADR-0003); destination policy added | M1.1 | redeploy previous digest; state file compatible both ways |
| Read brokers (cluster, metrics, ceph, cert, host, vuln) | kept; caller authentication + fences added | M1–M2 | previous digests |
| repo-read, web-search, web-read, drafts, work-repo | kept as research/release/forge adapters | M1–M3 | previous digests |
| forge-broker, dispatcher, builder image | kept; admission policy for build Jobs; digest-bound approvals | M3 | previous digests; v2 label flow stays usable |
| propose-change | folded into the GitOps broker | M2–M3 | keep v2 deployment until the GitOps broker passes T-12/T-16 |
| Sanctum session service + session pods (familiar-sessions) | replaced by the v3 control plane + reasoning worker (ADR-0007) | M1 | v2 sanctum stays deployable from `main`; switch the ingress back |
| GIDEON (Hermes) + memory-auditor | duties move to v3 responsibilities (watch) | M4 | scale v2 back up; memory audited in git |
| ARGUS + quarantined feed-reader | **kept as they are in v3.0** (owner, 2026-12-13, review IR-08): send-only, independent of GIDEON, tool-less validated model runs; integration with v3 inventory/responsibilities is v3.1 at the earliest. Gate before retiring v2: their model-gate role, credentials, ConfigMaps and feed state, Matrix, network policies and scheduling survive the retirement of Hermes and the v2 gateway | — | nothing removed |
| log-keeper | kept as the independent audit sink; coverage extended | M1 | — |
| Work repos (on the forge), registry | kept as artifact/history stores; v3 references them | M1+ | — |

## Data

- **Sanctum transcripts:** not migrated (90-day retention, not backed up by design); v3 conversations start
  fresh in SQLite. The owner may export any worth keeping.
- **Work items, decisions, handoffs (Gitea):** stay; v3 imports references, not copies.
- **GIDEON memory:** stays with Hermes until M4; then an explicit, owner-reviewed import of facts into v3
  knowledge (non-authoritative, labelled), never into policy.
- **Approvals (web-read site approvals):** stay in web-read; v3 policy references them until migrated.
- Each migration: backup first (`VACUUM INTO` / the site's volume backup), versioned conversion, verification, owner sign-off.

## Order and gates

1. **M1 deploy prerequisites (owner):** local-NVMe PV for the v3 database + its backup entry; namespace
   and hostname choice; policy document repository; model-gate reservation deploy; envelope (OD-10).
2. **M1:** v3 control plane + reasoning worker beside v2; owner uses v3 for real discussions; T-03–T-10,
   T-14, T-15, T-22 pass; then v2 session service and familiar-sessions are scaled to zero (kept, not deleted).
3. **M2:** inventory + right-sizing assignment; no effects.
4. **M3:** delegated engineering through brokers; v2 dispatcher label flow retired after T-12/T-16/T-21/T-25/T-26.
5. **M4:** GIDEON's duties as responsibilities; Hermes scaled to zero after T-27–T-31; deleted only after
   the owner accepts recovery.

## Rollback in general

Every step is a GitOps/manifest change with the previous digest pinned; v2 objects are scaled down, never
deleted, until the owner accepts; data stores are backed up before any conversion, and conversions run
forward only after a tested restore.
