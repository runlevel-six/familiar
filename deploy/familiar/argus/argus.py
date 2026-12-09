# SPDX-License-Identifier: Apache-2.0
"""ARGUS: posts the Phase 3 reader's digest to the owner's Matrix room (design §8).

Advisory Reader, Gated, Unprivileged, Sandboxed. The quarantined reader writes
a human-only digest (titles, links, the model's summaries of untrusted feed
text) to the reader-digest ConfigMap. ARGUS reads it every INTERVAL seconds
and, when it holds items newer than the last one posted, sends one encrypted
message to a room only the owner and ARGUS are in. GIDEON is not in that room,
can't reach this pod, and never sees the digest (D38).

ARGUS only sends. It never reads the room's messages, never joins a room it
is invited to, and acts on nothing it receives; the sync loop runs only so the
crypto machine can keep device lists and keys current. Everything it posts is
escaped text: titles and summaries were written from text anyone could have
published, so nothing in them becomes markup, a mention or a link target. The
reader has already replaced links in summaries with [link]; the only link
shown is the item's own, from the feed's metadata.

Matrix and crypto come from the image (mautrix, python-olm), imported only in
run(); the formatting below is plain Python so it can be tested without them.
"""

import asyncio
import datetime
import html
import json
import logging
import os
import re
import signal
import ssl
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SA = "/var/run/secrets/kubernetes.io/serviceaccount"
HOMESERVER = os.environ.get("MATRIX_HOMESERVER", "http://ess-synapse.matrix.svc.cluster.local:8008")
USER_ID = os.environ.get("MATRIX_USER_ID", "@argus:example.org")
DEVICE_ID = os.environ.get("MATRIX_DEVICE_ID", "ARGUS_BOT")
TOKEN_FILE = os.environ.get("MATRIX_TOKEN_FILE", "/etc/argus/access-token")
ROOM_ID = os.environ.get("MATRIX_ROOM_ID", "")
NAMESPACE = os.environ.get("DIGEST_NAMESPACE", "familiar-agents")
CONFIGMAP = os.environ.get("DIGEST_CONFIGMAP", "reader-digest")
DATA = os.environ.get("DATA_DIR", "/data")
INTERVAL = int(os.environ.get("INTERVAL", "300"))
METRICS_PORT = int(os.environ.get("METRICS_PORT", "9100"))
MAX_MESSAGE = 30000  # characters of body; Matrix events are capped at 64 KiB
POST_TIMEOUT = 120  # seconds; a post that hangs counts as a failed check
HEARTBEAT = 30  # seconds between event-loop heartbeats (/livez)

log = logging.getLogger("argus")
stats = {"last_check": 0.0, "last_post": 0.0, "posts": 0, "items": 0, "errors": 0, "connected": 0,
         "alive": 0.0}
_exit = os._exit  # replaced in tests


# ---------- formatting (no Matrix) ----------

# Links in titles become [link]: chat clients turn any URL in plain text into
# a clickable link, escaped or not (Phase 3 drill, run 2). The reader already
# does this in code; this is the second layer, for whatever is in the store.
LINK_RE = re.compile(r"(?i)\b(?:(?:https?|ftp|file|data|javascript):[^\s<>\"']*|www\.[^\s<>\"']+|[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}/[^\s<>\"']*)")


def unlink(s):
    return LINK_RE.sub("[link]", s or "")


def day(ts):
    return datetime.datetime.fromtimestamp(ts, datetime.timezone.utc).strftime("%Y-%m-%d") if ts else "undated"


def compose(entries, read_at):
    """One message for a batch of digest entries: (plain body, HTML body).

    Advisories first (title, source, date, summary, link), then a line per
    other item. Items the reader flagged as addressing automated readers are
    marked. Every string from an entry is escaped for the HTML body.
    """
    entries = sorted(entries, key=lambda e: e.get("item_id", 0))
    adv = [e for e in entries if e.get("advisory")]
    other = [e for e in entries if not e.get("advisory")]
    flagged = sum(1 for e in entries if e.get("addressed_to_automation"))

    def n(k, one, many):
        return f"{k} {one if k == 1 else many}"

    head = f"{n(len(adv), 'advisory', 'advisories')}, {n(len(other), 'other item', 'other items')}"
    when = read_at.strftime("%H:%M UTC")
    text = [f"ARGUS: {head} (feeds read {when})",
            "Summaries are a model's reading of untrusted feed text: claims, not facts."]
    htm = [f"<p><b>ARGUS</b>: {html.escape(head)} (feeds read {html.escape(when)})<br>"
           "<i>Summaries are a model's reading of untrusted feed text: claims, not facts.</i></p>"]
    if flagged:
        line = f"{n(flagged, 'item', 'items')} addressed automated readers (marked ⚠); that text was not followed."
        text.append(line)
        htm.append(f"<p>{html.escape(line)}</p>")

    body_len = sum(len(t) for t in text)
    omitted = 0
    if adv:
        text.append("")
        text.append("Advisories")
        htm.append("<h4>Advisories</h4><ol>")
        for e in adv:
            mark = "⚠ " if e.get("addressed_to_automation") else ""
            t = [f"{mark}{unlink(e.get('title'))}  ({e.get('source', '')}, {day(e.get('published'))}, item {e.get('item_id')})",
                 f"   {unlink(e.get('summary'))}"]
            if e.get("url"):
                t.append(f"   {e['url']}")
            size = sum(len(x) for x in t)
            if body_len + size > MAX_MESSAGE:
                omitted += 1
                continue
            body_len += size
            text.extend(t)
            h = (f"<li>{html.escape(mark)}<b>{html.escape(unlink(e.get('title')))}</b> "
                 f"({html.escape(e.get('source', ''))}, {html.escape(day(e.get('published')))}, "
                 f"item {int(e.get('item_id', 0))})<br>{html.escape(unlink(e.get('summary')))}")
            if e.get("url"):
                h += f"<br><code>{html.escape(e['url'])}</code>"
            htm.append(h + "</li>")
        htm.append("</ol>")
    if other:
        text.append("")
        text.append("Also read (not advisories)")
        htm.append("<h4>Also read (not advisories)</h4><ul>")
        for e in other:
            mark = "⚠ " if e.get("addressed_to_automation") else ""
            t = f"- {mark}{unlink(e.get('title'))}  ({e.get('source', '')})"
            if body_len + len(t) > MAX_MESSAGE:
                omitted += 1
                continue
            body_len += len(t)
            text.append(t)
            htm.append(f"<li>{html.escape(mark + unlink(e.get('title')))} ({html.escape(e.get('source', ''))})</li>")
        htm.append("</ul>")
    if omitted:
        line = f"{omitted} more not shown (message size): kubectl -n {NAMESPACE} get cm {CONFIGMAP} -o jsonpath='{{.data.digest\\.json}}'"
        text.append("")
        text.append(line)
        htm.append(f"<p>{html.escape(line)}</p>")
    return "\n".join(text), "".join(htm)


def new_entries(digest, last_id):
    return [e for e in digest if isinstance(e, dict) and isinstance(e.get("item_id"), int) and e["item_id"] > last_id]


def message_content(body, formatted):
    # m.mentions empty: nothing in the text may notify anyone (intentional
    # mentions, MSC3952), whatever names or @room the summaries contain.
    return {"msgtype": "m.text", "body": body, "format": "org.matrix.custom.html",
            "formatted_body": formatted, "m.mentions": {}}


# ---------- state, Kubernetes ----------

def state_path():
    return os.path.join(DATA, "argus-state.json")


def load_state():
    try:
        with open(state_path()) as f:
            return json.load(f)
    except FileNotFoundError:
        return None


def save_state(st):
    tmp = state_path() + ".tmp"
    with open(tmp, "w") as f:
        json.dump(st, f)
    os.replace(tmp, state_path())


def read_digest():
    with open(f"{SA}/token") as f:
        token = f.read().strip()
    ctx = ssl.create_default_context(cafile=f"{SA}/ca.crt")
    host = os.environ.get("KUBERNETES_SERVICE_HOST", "kubernetes.default.svc")
    port = os.environ.get("KUBERNETES_SERVICE_PORT", "443")
    req = urllib.request.Request(f"https://{host}:{port}/api/v1/namespaces/{NAMESPACE}/configmaps/{CONFIGMAP}",
                                 headers={"Authorization": f"Bearer {token}"})
    with urllib.request.urlopen(req, context=ctx, timeout=30) as r:
        cm = json.load(r)
    raw = (cm.get("data") or {}).get("digest.json", "")
    return json.loads(raw) if raw else []


# ---------- metrics ----------

def metrics():
    lines = [
        "# HELP argus_last_check_timestamp_seconds Last time ARGUS read the digest.",
        "# TYPE argus_last_check_timestamp_seconds gauge",
        f"argus_last_check_timestamp_seconds {stats['last_check']}",
        "# HELP argus_last_post_timestamp_seconds Last time ARGUS posted a message.",
        "# TYPE argus_last_post_timestamp_seconds gauge",
        f"argus_last_post_timestamp_seconds {stats['last_post']}",
        "# TYPE argus_posts_total counter",
        f"argus_posts_total {stats['posts']}",
        "# TYPE argus_items_posted_total counter",
        f"argus_items_posted_total {stats['items']}",
        "# HELP argus_errors_total Failed digest reads or posts.",
        "# TYPE argus_errors_total counter",
        f"argus_errors_total {stats['errors']}",
        "# HELP argus_matrix_connected 1 when the Matrix client and crypto are set up.",
        "# TYPE argus_matrix_connected gauge",
        f"argus_matrix_connected {stats['connected']}",
    ]
    return "\n".join(lines) + "\n"


def ready(now):
    """Readiness: connected to Matrix and checking the digest on schedule."""
    return bool(stats["connected"]) and now - stats["last_check"] < 3 * INTERVAL + 60


def alive(now):
    """Liveness: the event loop is still running (its heartbeat is recent).

    Not connected is not dead: while the homeserver is down or the token is
    rejected, ARGUS keeps retrying and stays alive, and ArgusStale reports it.
    """
    return now - stats["alive"] < 4 * HEARTBEAT


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/metrics":
            body, code = metrics().encode(), 200
        elif self.path == "/healthz":
            body, code = (b"ok\n", 200) if ready(time.time()) else (b"stale\n", 503)
        elif self.path == "/livez":
            body, code = (b"ok\n", 200) if alive(time.time()) else (b"stuck\n", 503)
        else:
            body, code = b"not found\n", 404
        self.send_response(code)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


# ---------- Matrix ----------

class TokenCheckFailed(Exception):
    pass


def whoami():
    """The token's user and device, asked of the homeserver with the standard
    library, before any crypto state is opened (so a failed try leaves nothing
    behind). Raises TokenCheckFailed with the homeserver's errcode on an HTTP
    error; network errors propagate as they are."""
    with open(TOKEN_FILE) as f:
        token = f.read().strip()
    req = urllib.request.Request(f"{HOMESERVER}/_matrix/client/v3/account/whoami",
                                 headers={"Authorization": f"Bearer {token}"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return json.load(r)
    except urllib.error.HTTPError as e:
        try:
            err = json.load(e)
        except ValueError:
            err = {}
        raise TokenCheckFailed(f"HTTP {e.code} {err.get('errcode', '')}: {err.get('error', '')}".strip()) from None


def backoff(attempt, base=5, cap=300):
    return min(cap, base * 2 ** min(attempt, 10))


async def wait_for_homeserver(check=whoami, sleep=asyncio.sleep):
    """Retry the token check until the homeserver accepts it.

    At a node restart ARGUS can start before MAS (2026-12-07: five seconds
    early), and a revoked or expired token fails the same way until it is
    reissued. Either way ARGUS keeps retrying, with backoff up to 5 minutes,
    counts each failure in argus_errors_total, and stays unconnected, so
    ArgusStale fires if it lasts. A token for the wrong account is a
    configuration error: that raises.
    """
    attempt = 0
    while True:
        try:
            who = await asyncio.to_thread(check)
        except Exception as exc:
            stats["errors"] += 1
            delay = backoff(attempt)
            hint = " (if this persists, the token may need reissuing)" if isinstance(exc, TokenCheckFailed) else ""
            log.warning("homeserver check failed, try %d; retrying in %ds: %s%s", attempt + 1, delay, exc, hint)
            attempt += 1
            await sleep(delay)
            continue
        if who.get("user_id") != USER_ID or (who.get("device_id") and who["device_id"] != DEVICE_ID):
            raise RuntimeError(f"token is for {who.get('user_id')}/{who.get('device_id')}, expected {USER_ID}/{DEVICE_ID}")
        if attempt:
            log.info("homeserver accepted the token after %d failed tries", attempt)
        return who


async def heartbeat():
    while True:
        stats["alive"] = time.time()
        await asyncio.sleep(HEARTBEAT)


async def connect():
    from mautrix.api import HTTPAPI
    from mautrix.client import Client
    from mautrix.client.state_store import MemorySyncStore
    from mautrix.client.state_store.asyncpg import PgStateStore
    from mautrix.crypto import OlmMachine
    from mautrix.crypto.store.asyncpg import PgCryptoStore
    from mautrix.types import TrustState, UserID
    from mautrix.util.async_db import Database

    with open(TOKEN_FILE) as f:
        token = f.read().strip()
    # One SQLite file for the crypto store and the state store, sharing one
    # connection pool. mautrix runs state-store queries inside crypto-store
    # transactions on the transaction's connection, so two files fail with
    # "no such table: mx_user_profile" (seen 2026-12-03); its bridges share one
    # database the same way.
    crypto_db = Database.create(f"sqlite:///{DATA}/crypto.db", upgrade_table=PgCryptoStore.upgrade_table)
    await crypto_db.start()
    state_db = Database.create(f"sqlite:///{DATA}/crypto.db", upgrade_table=PgStateStore.upgrade_table)
    state_db.override_pool(crypto_db)
    await state_db.start()
    state_store = PgStateStore(state_db)
    client = Client(mxid=UserID(USER_ID), device_id=DEVICE_ID, api=HTTPAPI(base_url=HOMESERVER, token=token),
                    state_store=state_store, sync_store=MemorySyncStore())
    who = await client.whoami()
    if who.user_id != USER_ID or (who.device_id and who.device_id != DEVICE_ID):
        raise RuntimeError(f"token is for {who.user_id}/{who.device_id}, expected {USER_ID}/{DEVICE_ID}")

    crypto_store = PgCryptoStore(account_id=USER_ID, pickle_key=f"{USER_ID}:{DEVICE_ID}", db=crypto_db)
    await crypto_store.open()
    await crypto_store.put_device_id(DEVICE_ID)
    olm = OlmMachine(client, crypto_store, state_store)
    # The owner's devices are not cross-signed for ARGUS; share keys with them anyway.
    olm.share_keys_min_trust = TrustState.UNVERIFIED
    olm.send_keys_min_trust = TrustState.UNVERIFIED
    await olm.load()
    await olm.share_keys()
    await cross_sign(olm)
    client.crypto = olm
    # Invites are never accepted and room messages are never read (no
    # handlers for either): the sync loop only feeds the crypto machine and
    # the state store. The initial sync is handled too, not skipped: skipping
    # it would also skip its to-device events and the room's member list.
    client.start(None)
    return client


async def cross_sign(olm):
    """Sign ARGUS's device with its own cross-signing key, so clients don't
    flag its messages as sent from a device its owner hasn't verified.

    On first start this creates ARGUS's cross-signing keys, stores them in
    the account's secret storage, and keeps the recovery key in DATA (mode
    0600, on ARGUS's own volume). Later starts unlock them with that key.
    mautrix has no interactive (emoji) verification, so the owner can't verify
    ARGUS as a user; this only removes the device warning. Failures are logged,
    not fatal: messages still decrypt without it.
    """
    path = os.path.join(DATA, "recovery-key")
    try:
        if await olm.get_own_cross_signing_public_keys() is None:
            key = await olm.generate_recovery_key()
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "w") as f:
                f.write(key)
            log.info("created cross-signing keys; recovery key kept in %s", path)
        elif os.path.exists(path):
            with open(path) as f:
                await olm.verify_with_recovery_key(f.read().strip())
            log.info("device signed with the cross-signing key")
        else:
            log.warning("cross-signing keys exist but %s is missing: device stays unsigned", path)
    except Exception as exc:
        log.warning("cross-signing failed (messages still decrypt): %s", exc)


async def post(client, body, formatted):
    from mautrix.types import EventType, RoomID
    await client.send_message_event(RoomID(ROOM_ID), EventType.ROOM_MESSAGE, message_content(body, formatted))


async def run():
    if not ROOM_ID:
        raise SystemExit("MATRIX_ROOM_ID is not set")
    beat = asyncio.create_task(heartbeat())  # noqa: F841 (kept referenced for the loop's lifetime)
    await wait_for_homeserver()
    client = await connect()
    stats["connected"] = 1
    log.info("connected as %s/%s; room %s", USER_ID, DEVICE_ID, ROOM_ID)
    await asyncio.sleep(15)  # let the first sync fill the room's state and members
    while True:
        try:
            digest = read_digest()
            st = load_state()
            if st is None:
                # First start: begin after what is already there rather than
                # posting the whole backlog.
                st = {"last_item_id": max([e["item_id"] for e in new_entries(digest, 0)] or [0])}
                save_state(st)
                log.info("first start: posting items after %d", st["last_item_id"])
            fresh = new_entries(digest, st["last_item_id"])
            if fresh:
                body, formatted = compose(fresh, datetime.datetime.now(datetime.timezone.utc))
                await asyncio.wait_for(post(client, body, formatted), POST_TIMEOUT)
                st["last_item_id"] = max(e["item_id"] for e in fresh)
                save_state(st)
                stats["posts"] += 1
                stats["items"] += len(fresh)
                stats["last_post"] = time.time()
                log.info("posted %d items, last %d", len(fresh), st["last_item_id"])
        except Exception as exc:  # retried next interval; the position only moves after a post
            stats["errors"] += 1
            log.warning("check failed: %s", exc, exc_info=True)
        finally:
            # A check that ran counts, failed or not: ArgusErrors reports the
            # failures, and readiness shouldn't flap on a homeserver hiccup.
            stats["last_check"] = time.time()
        await asyncio.sleep(INTERVAL)


def serve_metrics():
    srv = ThreadingHTTPServer(("", METRICS_PORT), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()


def main():
    """Run until something fatal, then exit at once.

    The process must never outlive run(): on 2026-12-07 a failed start left a
    thread (the SQLite pool) holding the interpreter open, so ARGUS sat
    unready, unrestarted and silent for 41 hours. os._exit skips waiting for
    threads; the kubelet then restarts the container. SIGTERM exits too: as
    PID 1, Python would otherwise ignore it until the grace period ran out.
    """
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    logging.getLogger("mau").setLevel(logging.WARNING)
    signal.signal(signal.SIGTERM, lambda *_: _exit(0))
    serve_metrics()
    try:
        asyncio.run(run())  # returns only by raising
    except BaseException:
        log.exception("ARGUS stopped")
    finally:
        logging.shutdown()
        _exit(1)


if __name__ == "__main__":
    main()
