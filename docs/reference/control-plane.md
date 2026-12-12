# control plane reference (v3, in progress)

`familiar-control`, the v3 control plane ([design](../v3/design.md) §7.1). Source:
[`controlplane/`](../../controlplane). Built in slices (M1.1, [ledger](../v3/progress.md)); this page
describes what exists.

## Flags

| Flag | Default | |
|---|---|---|
| `-db` | `/var/lib/familiar/control.db` | SQLite database on the local-NVMe volume ([ADR-0004](../v3/decisions/0004-durable-storage.md)) |
| `-policy` | `/etc/familiar/policy.json` | The owner's policy document, mounted read-only ([ADR-0002](../v3/decisions/0002-application-policy-backend.md)) |
| `-policy-reload` | `10s` | How often the policy file is checked for changes |
| `-health` | `:8081` | Health listener |
| `-owner-listen` | `:8080` | Owner API; reached only through the authenticating ingress |
| `-worker-listen` | `:8082` | Worker API; reached only by worker pods |
| `-owner` | (required) | The owner identity the ingress asserts in `Remote-User` |
| `-origin` | (required) | The owner UI's origin; state-changing owner requests must carry it |
| `-exec-key-file` | `/etc/familiar/keys/execution` | Execution token key, ≥ 32 bytes |
| `-csrf-key-file` | `/etc/familiar/keys/csrf` | CSRF key, ≥ 32 bytes |

The process sets umask 077: the database, its WAL and SHM files and backups are owner-only.

## Health

| Path | Meaning |
|---|---|
| `GET /livez` | The process is up |
| `GET /readyz` | 200 with the active policy version while a valid policy is active and the database answers; 503 otherwise |

## Owner API (`-owner-listen`)

Every request needs `Remote-User` equal to `-owner` (else 401/403). `POST` also needs `Origin` equal to
`-origin`, `X-CSRF-Token` from `GET /api/csrf`, and a JSON body (≤ 64 KiB, no unknown fields, nothing after it).

| Endpoint | |
|---|---|
| `GET /api/csrf` | The owner's CSRF token |
| `POST /api/assignments` | `{id, project, objective, deadline_hours, budget_usd, max_attempts?, light?}`; the project must hold a grant in the active policy; 201, 409 if the id exists |
| `GET /api/assignments[?state=]`, `GET /api/assignments/{id}` | Assignments; one with its state history |
| `POST /api/assignments/{id}/cancel` | Fences any running execution; returns the sandboxes to terminate |
| `GET /api/approvals[?status=]` | Approval records |
| `POST /api/approvals/{id}/decide` | `{approve, fingerprint}`; refused (409) unless the fingerprint is the one on the record and the approval is pending and unexpired |

## Worker API (`-worker-listen`)

`Authorization: Bearer <execution token>`. The token must be signed by the control plane, for audience
`control`, unexpired (≤ 12 h lifetime), and its execution (fence) must be live for the assignment it names:
cancellation, suspension, finishing, an approval wait or a lost lease revoke it immediately. The worker's
assignment comes from the token; request bodies can't name one.

| Endpoint | |
|---|---|
| `POST /w/heartbeat` | `{}`; renews the lease |
| `POST /w/checkpoint` | `{artifact}`: a `sha256:` digest only |
| `POST /w/finish` | `{code}`: `done` (→ verifying), `needs_owner` (→ blocked) or `cannot_complete` (→ failed); no free text |

## Policy activation

The document is validated before activation; an invalid, missing or unreadable document leaves **no**
active policy (every decision is deny) until a valid one loads. Unchanged content is not re-activated. The
version is the document's declared version plus a prefix of its SHA-256, so any content change is a new
version.

## Audit

One JSON line per event on stdout (`"audit": true`, `seq`, `time`, `kind`, typed fields), for log-keeper.
Values from outside trusted code are reduced to printable text without control or bidi characters and
bounded in length, so they cannot forge lines. Current kinds: `policy.activated`, `policy.rejected`, `assignment.created`, `assignment.cancelled`,
`approval.decided`, `execution.started`, `worker.finished`, `worker.refused`.

## Database

WAL, `synchronous=FULL`, foreign keys on every connection, temp files in memory, incremental auto-vacuum,
WAL capped at 4 MiB after checkpoints; one writer connection (`BEGIN IMMEDIATE`) and two query-only readers;
numbered migrations, each in one transaction; a schema newer than the binary is refused.
