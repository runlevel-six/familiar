# SPDX-License-Identifier: Apache-2.0
"""A fake Kubernetes API (pods/secrets in one namespace) and Prometheus
(the admission queries) for the local end-to-end run. Writes what the
provisioner creates to OUT_DIR. Standard library only."""
import json
import os
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

OUT = sys.argv[2]
objs = {"pods": {}, "secrets": {}}


class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def send(self, code, body):
        b = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b)

    def prom(self, q):
        now = time.time()
        v = lambda x, m=None: {"status": "success", "data": {"resultType": "vector", "result": [{"metric": m or {}, "value": [now, str(x)]}]}}
        if "kube_pod_status_phase" in q:
            return v(1, {"namespace": "x", "pod": "p"})
        if "kube_pod_container_resource_requests" in q and "init" not in q:
            return v(8 << 30, {"namespace": "x", "pod": "p"})  # 8 GiB requested of 32
        if "allocatable" in q:
            return v(32 << 30)
        if "up{" in q:
            return v(1)
        if "kube_node_status_condition" in q:
            return v(0)
        if "timestamp" in q:
            return v(2)
        if "MemAvailable" in q:
            return v(0.4)
        return {"status": "success", "data": {"resultType": "vector", "result": []}}

    def do_GET(self):
        if self.path.startswith("/prom/api/v1/query"):
            from urllib.parse import parse_qs, urlparse
            return self.send(200, self.prom(parse_qs(urlparse(self.path).query)["query"][0]))
        if "/pods" in self.path:
            items = [{"metadata": {"name": n, "labels": o["metadata"]["labels"]}, "status": {"phase": "Running"}} for n, o in objs["pods"].items()]
            return self.send(200, {"items": items})
        self.send(404, {})

    def do_POST(self):
        kind = "pods" if self.path.endswith("/pods") else "secrets"
        o = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        name = o["metadata"]["name"]
        objs[kind][name] = o
        with open(os.path.join(OUT, f"{kind}-{name}.json"), "w") as f:
            json.dump(o, f)
        self.send(201, o)

    def do_DELETE(self):
        kind = "pods" if "/pods/" in self.path else "secrets"
        name = self.path.rsplit("/", 1)[1]
        found = objs[kind].pop(name, None)
        with open(os.path.join(OUT, "deleted.log"), "a") as f:
            f.write(f"{kind}/{name}\n")
        self.send(200 if found else 404, {})


ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
