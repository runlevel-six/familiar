# ARGUS reference

**A**dvisory **R**eader, **G**ated, **U**nprivileged, **S**andboxed. A small
Python bot that delivers the Phase 3 reader's human-only digest to the owner, as
one end-to-end encrypted Matrix message per reader run ([design §8](../DESIGN.md),
D38, D40). GIDEON is not in its room, can't reach its pod and never sees the
digest. Source:
[`deploy/familiar/argus/argus.py`](../../../deploy/v2/familiar/argus/argus.py).
Manifests: [`deploy/familiar/argus/`](../../../deploy/v2/familiar/argus).

## What it does

Every `INTERVAL` seconds it reads `digest.json` from the `reader-digest`
ConfigMap. When there are entries newer than the last one it posted, it sends one
message and moves its position (`/data/argus-state.json`). The position moves
only after a successful send, so a failed post is retried. On its first start it
begins after the entries already there instead of posting the backlog.

It only sends. It never reads the room's messages, never accepts an invite, and
acts on nothing it receives. Its sync loop runs only so the crypto machine can
track devices and answer key requests.

## The message

```
ARGUS: 2 advisories, 5 other items (feeds read HH:MM UTC)
Summaries are a model's reading of untrusted feed text: claims, not facts.
1 item addressed automated readers (marked ⚠); that text was not followed.

Advisories
⚠ <title>  (<feed host>, <date>, item <id>)
   <summary>
   <the item's link>
...
Also read (not advisories)
- <title>  (<feed host>)
```

- Advisories first, then a title line per other item, oldest first within each.
- Everything from an entry is escaped in the HTML body: titles and summaries
  come from text anyone could publish, so none of it becomes markup.
- Links in titles and summaries are replaced by `[link]`, by the reader and
  again by ARGUS: Element turns a plain URL into a link even in escaped text.
  The only link shown is the item's own, from the feed's metadata, as code.
- `m.mentions` is empty, so no name or `@room` in the text notifies anyone.
- `m.text`, so the room's notification settings apply.
- Over 30,000 characters, the rest is counted and left in the ConfigMap.

## Encryption

Every room on the homeserver is encrypted (D21). ARGUS uses the mautrix and
python-olm in the Hermes image (no Hermes code runs). Its Olm account, Megolm
sessions and the room state cache are SQLite in one file, `/data/crypto.db`, on
its own volume: mautrix runs state-store queries inside crypto-store
transactions, so the two stores must share one database. Room keys are shared
with the owner's devices whether or not they're verified (`TrustState.UNVERIFIED`).

**Cross-signing.** On first start ARGUS creates its own cross-signing keys,
stores them in the account's secret storage, and keeps the recovery key in
`/data/recovery-key` (mode 0600); later starts unlock them with it. Its device
is then signed by its owner, so clients don't flag its messages as coming from
an unverified device. mautrix has no interactive (emoji) verification, so the
owner can't verify ARGUS as a *user*: Element says user verification is
unavailable, and that's expected.

If `/data` is lost, the device's keys are gone: issue a new token with a new
device ID (see [Set up Phase 3](../how-to/set-up-phase-3.md#3-arguss-matrix-account-and-room)).
Without the recovery key the cross-signing keys can't be unlocked: ARGUS logs a
warning and its new device stays unsigned (messages still decrypt).

## Settings

| Variable | Default | |
|---|---|---|
| `MATRIX_HOMESERVER` | `http://ess-synapse.matrix.svc.cluster.local:8008` | The in-cluster client API, never the public hostname |
| `MATRIX_USER_ID` | | ARGUS's account (site overlay) |
| `MATRIX_DEVICE_ID` | `ARGUS_BOT` | Must match the token's device; checked against `whoami` at start |
| `MATRIX_TOKEN_FILE` | `/etc/argus/access-token` | From the `argus-matrix` Secret |
| `MATRIX_ROOM_ID` | | The digest room (site overlay; required) |
| `DIGEST_NAMESPACE`, `DIGEST_CONFIGMAP` | `familiar-agents`, `reader-digest` | |
| `DATA_DIR` | `/data` | Crypto store and position |
| `INTERVAL` | `300` | Seconds between checks |
| `METRICS_PORT` | `9100` | `/metrics`, `/healthz` and `/livez` |

## Access

| | |
|---|---|
| Namespace | `familiar-system`, with the other guardrails, not `familiar-agents` with GIDEON |
| Kubernetes | Its own token: get on `reader-digest` by name. Nothing else |
| Network | The homeserver's client API through the ESS HAProxy pods (port 8008, one DNS name) and the API server. In: Prometheus only |
| Matrix | Its own account, no password, not admin, with a compatibility token issued by MAS. In one room, created by ARGUS, with only the owner |

## Metrics and alerts

| Metric | |
|---|---|
| `argus_last_check_timestamp_seconds` | Last time it read the digest (successfully or not) |
| `argus_last_post_timestamp_seconds` | Last time it posted |
| `argus_posts_total`, `argus_items_posted_total` | Messages and items posted |
| `argus_errors_total` | Failed reads or posts |
| `argus_matrix_connected` | 1 once the client and crypto are set up |

`/healthz` (readiness) is ready while connected and checking. `/livez`
(liveness) only says the event loop is running: an unconnected ARGUS is alive.
`ArgusStale` and `ArgusErrors`: see [Alerts](alerts.md#feed-reader-and-argus).

**Start-up and failure.** Before opening any crypto state, ARGUS checks its
token with `whoami` and retries until the homeserver accepts it, backing off
from 5 s to 5 minutes. Each failure counts in `argus_errors_total`, and
`argus_matrix_connected` stays 0, so a token that stays rejected raises
`ArgusStale`; reissue it as in [Set up Phase 3](../how-to/set-up-phase-3.md#3-arguss-matrix-account-and-room).
A token for the wrong account is fatal. Anything else that ends the main loop
exits the process at once, without waiting for threads, so the kubelet
restarts it. SIGTERM exits too (as PID 1, Python would otherwise ignore it).
A post that takes longer than 120 s counts as a failed check.
This came from a live deployment: after the homeserver restarted, ARGUS checked
its token before MAS was up. The check failed, and a leftover SQLite thread kept
the crashed process alive, unready and unrestarted, until someone noticed.

## Tests

```sh
python3 -I deploy/familiar/argus/argus_test.py
```

Formatting, escaping of hostile titles and summaries, the size cap, suppressed
mentions, the position file, the token-check retry and backoff, the probes, and
exiting when the main loop fails. Not shipped: the kustomization's
configMapGenerator lists only `argus.py`.
