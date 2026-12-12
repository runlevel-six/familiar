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

The process sets umask 077: the database, its WAL and SHM files and backups are owner-only.

## Health

| Path | Meaning |
|---|---|
| `GET /livez` | The process is up |
| `GET /readyz` | 200 with the active policy version while a valid policy is active and the database answers; 503 otherwise |

## Policy activation

The document is validated before activation; an invalid, missing or unreadable document leaves **no**
active policy (every decision is deny) until a valid one loads. Unchanged content is not re-activated. The
version is the document's declared version plus a prefix of its SHA-256, so any content change is a new
version.

## Audit

One JSON line per event on stdout (`"audit": true`, `seq`, `time`, `kind`, typed fields), for log-keeper.
Values from outside trusted code are reduced to printable text without control or bidi characters and
bounded in length, so they cannot forge lines. Current kinds: `policy.activated`, `policy.rejected`.

## Database

WAL, `synchronous=FULL`, foreign keys on every connection, temp files in memory, incremental auto-vacuum,
WAL capped at 4 MiB after checkpoints; one writer connection (`BEGIN IMMEDIATE`) and two query-only readers;
numbered migrations, each in one transaction; a schema newer than the binary is refused.
