# Dropping "v3" from the name

*Record and plan. Owner request, 2026-12-14: no 1.0.0 was ever released, so the current design is simply familiar.
"v3" was a working name while it was built beside the first two designs (now in [docs/v2](../v2/README.md)).*

The references fall into five kinds, done in order of risk. The first three change nothing that runs.

| Stage | What | Status |
|---|---|---|
| 1. Branch | `v3` merged to `main` (fast-forward) and deleted locally and on GitHub; CI runs on `main` | **done** 2026-12-14 |
| 2. Docs | `docs/v3/` → `docs/design.md`, `docs/threat-model.md`, `docs/decisions/`, `docs/records/` (ledger, verifications, evaluation, reviews), `docs/screenshots/`; every relative link rewritten; titles of living documents | **done** 2026-12-14 |
| 3. Repository paths and internal names | `deploy/v3/` → `deploy/base/`; the first designs' `deploy/familiar`, `overlays`, `tests` → `deploy/v2/`; `scripts/v3-*` → `scripts/*` (`scripts/check.sh` is the CI harness); `.github/workflows/check.yml`; Go packages `v3broker` → `brokerkit`, `v3tools` → `toolserver`; policy test data | **done** 2026-12-14 |
| 4. Wire contracts | Env vars (`V3_ONLY`, `V3_DECIDE_URL`, `V3_BROKER_KEY_FILE`, `V3_LISTEN`, `V3_ROLE`, `V3_CALLER_KEY_SHA256`, …), HTTP routes (`/v3/pull`, `/v3/git/…`, `/v3/search`, …), metric names (`*_v3_*`), the pod label `familiar/v3-role`, the gateway role `v3-reasoning`, secret mount paths (`/secrets/v3-broker`), broker names (`*-v3`) | planned, together with stage 5 |
| 5. Cluster names | Namespaces `familiar-v3`, `-workers`, `-gate`, `-research`, `-ops`, `-forge` | planned, with the owner |

Stages 4 and 5 run as one migration with the owner present. The broker names (`web-search-v3`, …) are identities in
the control plane's sealed broker registry, so stage 4 needs resealing too. Stage 5 reseals every secret anyway, so
doing both together needs one resealing pass and one rollout instead of two.

## Records keep their history

Past ledger entries, ADR bodies, verification and exit records, and evaluation reports describe what happened under
the old name and are left as written, apart from file paths that moved. Their links were rewritten so they still
resolve. Images already published keep their `v3-…` tags; new tags drop the prefix.

## Stage 4: wire contracts (one deploy, no namespace change)

Components talk to each other through these names, so each rename must land in the images and the manifests together.
- **HTTP routes:** brokers serve both the old and the new route for one release, so a rolling update never has a
  caller and a callee disagree. The old routes are removed in the next release.
- **Env vars, labels, mount paths, metric names:** they change in the same pod specs, so they deploy atomically per
  pod. The site overlay's patches that address env vars by index (and the `V3_CALLER_KEY_SHA256` values) change in
  the same pull request.
- **Alert rules** referencing renamed metrics change in the same pull request.
- **The admission policies and network policies** select on `familiar/v3-role`. They change with the pods: the
  network policies first (allowing both labels), then the pods, then the policies narrow to the new label.
- **Old behaviour to delete, not rename:** `V3_ONLY` exists because brokers once also served the first design.
  That design is gone, so the switch and the old serving paths go away instead of being renamed.

Verification: `scripts/check.sh -race`, a render of the site overlay, a deploy outside the backup window with no
build running, then a conversation, a build to a pull request, and a canary deployment (the M4.5 supervised
update).

## Stage 5: namespaces (a migration, with the owner present)

New names keep the `familiar-` prefix, because the read brokers hide every namespace with that prefix from GIDEON. A
control plane in a namespace called plain `familiar` would become visible to the agent it governs.

| From | To |
|---|---|
| `familiar-v3` | `familiar-system` |
| `familiar-v3-workers` | `familiar-workers` |
| `familiar-v3-gate` | `familiar-gate` |
| `familiar-v3-research` | `familiar-research` |
| `familiar-v3-ops` | `familiar-ops` |
| `familiar-v3-forge` | `familiar-forge` |

Why it waits for the owner:
- **Every sealed secret is bound to its namespace.** All of them must be resealed for the new names, and only the
  owner writes sealed values.
- **The control plane's database is on a node-local volume.** The volume is rebound to a claim in the new namespace,
  after a consistent backup; the restore witness moves with it.
- **Outside this repository:** the Argo CD project's destinations, the forge's network policy on the site's Git
  server, Alertmanager routing, the host backup list, and monitoring selectors (a private checklist is in the
  site's records).

Order:
1. Back up the database, stop the control plane, and confirm no worker pods remain.
2. Apply the new namespaces with resealed secrets.
3. Rebind the database volume and start the control plane.
4. Verify as in stage 4.
5. Remove the old namespaces (the owner's call; nothing is pruned automatically).
