# SPDX-License-Identifier: Apache-2.0
"""log-keeper: keeps familiar's audit logs across rollouts (design S-13, ADR-0004 S7).

The control plane, the model gateway and the brokers write their audit lines
(one JSON object per line, "audit": true) to stdout, and the kubelet deletes a
pod's logs with the pod. v3 since 2026-12-20: v2's log-keeper went with v2. log-keeper follows every
container in the target namespaces through the Kubernetes API (pods/log,
read-only) and appends each line, unchanged, to a file on its own volume:

    ARCHIVE/<namespace>/<YYYY-MM-DD>/<pod>_<container>.log

Each line is the kubelet's RFC 3339 timestamp, a space, and the line as the
container wrote it. Nothing is parsed or executed: the lines carry text that
came from the cluster, through the tool servers. One fixed string is counted:
a tool call refused for naming familiar's own namespaces (OUT_OF_SCOPE, D34).

When it restarts, it resumes each container after the last line it kept. A
pod deleted while log-keeper is down loses its last lines; LogKeeperStale
alerts on that window. Standard library only.
"""

import datetime
import json
import os
import re
import shutil
import ssl
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SA = "/var/run/secrets/kubernetes.io/serviceaccount"
# namespace[:label selector], comma separated
TARGETS = os.environ.get("TARGETS", "familiar-v3,familiar-v3-gate,familiar-v3-forge,familiar-v3-research,familiar-v3-ops")
ARCHIVE = os.environ.get("ARCHIVE", "/archive")
RETAIN_DAYS = int(os.environ.get("RETAIN_DAYS", "400"))
POLL = int(os.environ.get("POLL", "15"))
# A follow stream with no lines for this long is reopened (quiet is normal).
STREAM_TIMEOUT = int(os.environ.get("STREAM_TIMEOUT", "900"))
METRICS_PORT = int(os.environ.get("METRICS_PORT", "9100"))

NAME = re.compile(r"^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$")
TS = re.compile(r"^(\d{4}-\d\d-\d\d)T(\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$")

# A tool server's audit line for a call refused because it named something
# hidden from the tools (mcp.OutcomeOutOfScope). The servers log JSON, which
# escapes quotes inside values, so text in a call's arguments can't produce
# this exact byte string; only the outcome key can.
OUT_OF_SCOPE = b'"outcome":"out_of_scope"'

lock = threading.Lock()
following = {}  # (namespace, pod, container) -> thread
done = {}  # (namespace, pod, container) -> container ID read to its end
stats = {"lines": {}, "out_of_scope": {}, "errors": 0, "last_poll": 0.0}


def ts_key(ts):
    """Sortable key for a kubelet timestamp; None if it isn't one."""
    m = TS.match(ts)
    if not m:
        return None
    return (m.group(1), m.group(2), (m.group(3) or "").ljust(9, "0"))


def api(path, query=None, timeout=30):
    host = os.environ["KUBERNETES_SERVICE_HOST"]
    port = os.environ.get("KUBERNETES_SERVICE_PORT", "443")
    url = f"https://{host}:{port}{path}"
    if query:
        url += "?" + urllib.parse.urlencode(query)
    with open(os.path.join(SA, "token")) as f:  # re-read: the token rotates
        token = f.read().strip()
    ctx = ssl.create_default_context(cafile=os.path.join(SA, "ca.crt"))
    req = urllib.request.Request(url, headers={"Authorization": "Bearer " + token})
    return urllib.request.urlopen(req, context=ctx, timeout=timeout)


def pod_dir_files(ns, pod, container):
    """The container's files, newest day first."""
    base = os.path.join(ARCHIVE, ns)
    try:
        days = sorted((d for d in os.listdir(base) if re.fullmatch(r"\d{4}-\d\d-\d\d", d)), reverse=True)
    except FileNotFoundError:
        return []
    out = []
    for d in days:
        p = os.path.join(base, d, f"{pod}_{container}.log")
        if os.path.exists(p):
            out.append(p)
    return out


def last_kept(ns, pod, container):
    """Timestamp of the last line kept for this container, or None."""
    for p in pod_dir_files(ns, pod, container):
        with open(p, "rb") as f:
            f.seek(0, os.SEEK_END)
            size = f.tell()
            f.seek(max(0, size - 65536))
            lines = f.read().splitlines()
        for line in reversed(lines):
            ts = line.split(b" ", 1)[0].decode("ascii", "replace")
            if ts_key(ts):
                return ts
    return None


class Writer:
    """Appends lines to the right day's file, switching files at midnight UTC."""

    def __init__(self, ns, pod, container):
        self.ns, self.pod, self.container = ns, pod, container
        self.day, self.f = None, None

    def write(self, day, line):
        if day != self.day:
            self.close()
            d = os.path.join(ARCHIVE, self.ns, day)
            os.makedirs(d, exist_ok=True)
            self.f = open(os.path.join(d, f"{self.pod}_{self.container}.log"), "ab")
            self.day = day
        self.f.write(line + b"\n")
        self.f.flush()

    def close(self):
        if self.f:
            self.f.close()
            self.f = None


def follow(ns, pod, container, container_id=None):
    key = (ns, pod, container)
    w = Writer(ns, pod, container)
    try:
        last = last_kept(ns, pod, container)
        query = {"container": container, "follow": "true", "timestamps": "true"}
        if last:
            # sinceTime has whole seconds; lines up to `last` are skipped below.
            query["sinceTime"] = last.split(".")[0].rstrip("Z") + "Z"
        last_key = ts_key(last) if last else None
        with api(f"/api/v1/namespaces/{ns}/pods/{pod}/log", query, timeout=STREAM_TIMEOUT) as r:
            for raw in r:
                line = raw.rstrip(b"\n")
                ts = line.split(b" ", 1)[0].decode("ascii", "replace")
                k = ts_key(ts)
                if k is None:
                    continue  # not a kubelet-timestamped line
                if last_key and k <= last_key:
                    continue  # already kept
                w.write(k[0], line)
                last_key = k
                oos = OUT_OF_SCOPE in line
                with lock:
                    stats["lines"][ns] = stats["lines"].get(ns, 0) + 1
                    if oos:
                        stats["out_of_scope"][ns] = stats["out_of_scope"].get(ns, 0) + 1
        # The stream ended by itself: the container stopped (or the API closed
        # it). If it had stopped, its log is complete; don't reread it.
        with lock:
            done[key] = container_id
    except TimeoutError:
        pass  # quiet for STREAM_TIMEOUT; the next poll reopens it
    except urllib.error.HTTPError as e:
        # 400: the container hasn't started yet, or is gone. Retried next poll.
        if e.code not in (400, 404):
            error(f"follow {ns}/{pod}/{container}: HTTP {e.code}")
    except Exception as e:  # noqa: BLE001 - keep the keeper alive
        if "timed out" not in str(e):
            error(f"follow {ns}/{pod}/{container}: {e}")
    finally:
        w.close()
        with lock:
            following.pop(key, None)


def error(msg):
    with lock:
        stats["errors"] += 1
    print(json.dumps({"time": datetime.datetime.now(datetime.UTC).isoformat(), "level": "ERROR", "msg": msg}), flush=True)


def targets():
    for t in TARGETS.split(","):
        t = t.strip()
        if t:
            ns, _, sel = t.partition(":")
            yield ns, sel


def namespaces():
    """Each target namespace once (a namespace may be listed with several selectors)."""
    return list(dict.fromkeys(ns for ns, _ in targets()))


def poll():
    seen = set()
    for ns, sel in targets():
        q = {"labelSelector": sel} if sel else None
        with api(f"/api/v1/namespaces/{ns}/pods", q) as r:
            pods = json.load(r)["items"]
        for p in pods:
            pod = p["metadata"]["name"]
            status = p.get("status", {})
            # Init containers too: the build's secret scan runs in one.
            statuses = {c["name"]: c for c in status.get("initContainerStatuses", []) + status.get("containerStatuses", [])}
            for c in p["spec"].get("initContainers", []) + p["spec"]["containers"]:
                name = c["name"]
                cs = statuses.get(name, {})
                st = cs.get("state", {})
                if "running" not in st and "terminated" not in st:
                    continue  # not started: nothing to read yet
                if not (NAME.match(pod) and NAME.match(name)):
                    continue  # names become file names; Kubernetes guarantees these
                key = (ns, pod, name)
                seen.add(key)
                with lock:
                    if key in following or ("terminated" in st and done.get(key) == cs.get("containerID")):
                        continue
                    t = threading.Thread(target=follow, args=key + (cs.get("containerID"),), daemon=True)
                    following[key] = t
                    t.start()
    with lock:
        for key in [k for k in done if k not in seen]:
            del done[key]  # the pod is gone
        stats["last_poll"] = time.time()


def prune():
    cutoff = (datetime.datetime.now(datetime.UTC) - datetime.timedelta(days=RETAIN_DAYS)).strftime("%Y-%m-%d")
    for ns in namespaces():
        base = os.path.join(ARCHIVE, ns)
        if not os.path.isdir(base):
            continue
        for d in os.listdir(base):
            if re.fullmatch(r"\d{4}-\d\d-\d\d", d) and d < cutoff:
                shutil.rmtree(os.path.join(base, d), ignore_errors=True)


def metrics():
    with lock:
        lines = dict(stats["lines"])
        oos = dict(stats["out_of_scope"])
        out = [
            "# HELP log_keeper_last_poll_timestamp_seconds When the pod list was last read",
            "# TYPE log_keeper_last_poll_timestamp_seconds gauge",
            f"log_keeper_last_poll_timestamp_seconds {stats['last_poll']}",
            "# HELP log_keeper_followed_containers Containers being followed now",
            "# TYPE log_keeper_followed_containers gauge",
            f"log_keeper_followed_containers {len(following)}",
            "# HELP log_keeper_errors_total Failed polls, streams and writes",
            "# TYPE log_keeper_errors_total counter",
            f"log_keeper_errors_total {stats['errors']}",
            "# HELP log_keeper_lines_total Lines kept, by namespace",
            "# TYPE log_keeper_lines_total counter",
        ]
    for ns in namespaces():
        # Not "namespace": Prometheus's target label would rename it.
        out.append(f'log_keeper_lines_total{{source_namespace="{ns}"}} {lines.get(ns, 0)}')
    out += ["# HELP log_keeper_out_of_scope_total Tool calls refused for naming familiar's own namespaces",
            "# TYPE log_keeper_out_of_scope_total counter"]
    for ns in namespaces():
        # Every series from 0, so increase() sees the first refusal.
        out.append(f'log_keeper_out_of_scope_total{{source_namespace="{ns}"}} {oos.get(ns, 0)}')
    try:
        st = os.statvfs(ARCHIVE)
        out += [
            "# HELP log_keeper_archive_free_bytes Free space on the archive volume",
            "# TYPE log_keeper_archive_free_bytes gauge",
            f"log_keeper_archive_free_bytes {st.f_bavail * st.f_frsize}",
            "# HELP log_keeper_archive_size_bytes Size of the archive volume",
            "# TYPE log_keeper_archive_size_bytes gauge",
            f"log_keeper_archive_size_bytes {st.f_blocks * st.f_frsize}",
        ]
    except OSError:
        pass
    return ("\n".join(out) + "\n").encode()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/metrics":
            body, ctype = metrics(), "text/plain; version=0.0.4"
        elif self.path == "/healthz":
            with lock:
                ok = time.time() - stats["last_poll"] < max(4 * POLL, 120)
            body, ctype = (b"ok\n" if ok else b"stale\n"), "text/plain"
            if not ok:
                self.send_response(503)
                self.send_header("Content-Type", ctype)
                self.end_headers()
                self.wfile.write(body)
                return
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


def main():
    os.makedirs(ARCHIVE, exist_ok=True)
    srv = ThreadingHTTPServer(("", METRICS_PORT), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    with lock:
        stats["last_poll"] = time.time()  # healthy while the first poll runs
    last_prune = 0.0
    while True:
        try:
            poll()
        except Exception as e:  # noqa: BLE001
            error(f"poll: {e}")
        if time.time() - last_prune > 3600:
            try:
                prune()
            except Exception as e:  # noqa: BLE001
                error(f"prune: {e}")
            last_prune = time.time()
        time.sleep(POLL)


if __name__ == "__main__":
    main()
