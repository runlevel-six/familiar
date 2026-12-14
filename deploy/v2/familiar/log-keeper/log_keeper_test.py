# SPDX-License-Identifier: Apache-2.0
"""Tests for log-keeper.py (stdlib only).

Run: python3 -I deploy/v2/familiar/log-keeper/log_keeper_test.py
Not shipped: the kustomization's configMapGenerator lists only log-keeper.py.
"""

import contextlib
import importlib.util
import io
import json
import os
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("log_keeper", os.path.join(HERE, "log-keeper.py"))
lk = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lk)

L1 = b'2026-12-01T23:59:59.5Z {"msg":"tool_call","id":"a"}'
L2 = b'2026-12-02T00:00:01.123456789Z {"msg":"tool_call","id":"b"}'
L3 = b'2026-12-02T00:00:02Z {"msg":"tool_call","id":"c"}'


class Fake:
    """Stands in for the API: pod lists and log streams."""

    def __init__(self, pods=None, logs=None):
        self.pods, self.logs, self.calls = pods or {}, logs or {}, []

    def __call__(self, path, query=None, timeout=30):
        self.calls.append((path, query))
        if path.endswith("/log"):
            body = b"\n".join(self.logs.get(path, [])) + b"\n"
        else:
            ns = path.split("/")[4]
            body = json.dumps({"items": self.pods.get(ns, [])}).encode()
        return contextlib.closing(io.BytesIO(body))


def pod(name, container="srv", state="running", cid="containerd://1"):
    return {"metadata": {"name": name}, "spec": {"containers": [{"name": container}]},
            "status": {"containerStatuses": [{"name": container, "containerID": cid, "state": {state: {}}}]}}


class KeeperTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        lk.ARCHIVE = self.tmp.name
        lk.TARGETS = "familiar-tools"
        lk.following.clear()
        lk.done.clear()
        lk.stats.update(lines={}, out_of_scope={}, errors=0)

    def tearDown(self):
        self.tmp.cleanup()

    def read(self, day, name="p1_srv.log"):
        with open(os.path.join(self.tmp.name, "familiar-tools", day, name), "rb") as f:
            return f.read().splitlines()

    def test_lines_kept_unchanged_split_by_day(self):
        lk.api = Fake(logs={"/api/v1/namespaces/familiar-tools/pods/p1/log": [L1, L2, b"not a log line", L3]})
        lk.follow("familiar-tools", "p1", "srv")
        self.assertEqual(self.read("2026-12-01"), [L1])
        self.assertEqual(self.read("2026-12-02"), [L2, L3])
        self.assertEqual(lk.stats["errors"], 0)

    def test_resume_skips_what_was_kept(self):
        path = "/api/v1/namespaces/familiar-tools/pods/p1/log"
        lk.api = Fake(logs={path: [L1, L2]})
        lk.follow("familiar-tools", "p1", "srv")
        lk.api = Fake(logs={path: [L1, L2, L3]})  # sinceTime has whole seconds: overlap
        lk.follow("familiar-tools", "p1", "srv")
        self.assertEqual(lk.api.calls[0][1]["sinceTime"], "2026-12-02T00:00:01Z")
        self.assertEqual(self.read("2026-12-01"), [L1])
        self.assertEqual(self.read("2026-12-02"), [L2, L3])

    def test_ts_key_orders_fractions(self):
        self.assertLess(lk.ts_key("2026-12-02T00:00:01.5Z"), lk.ts_key("2026-12-02T00:00:01.123456789Z")[:2] + ("600000000",))
        self.assertLess(lk.ts_key("2026-12-02T00:00:01Z"), lk.ts_key("2026-12-02T00:00:01.000000001Z"))
        self.assertIsNone(lk.ts_key("../../etc"))

    def test_poll_follows_started_containers_once(self):
        fake = Fake(pods={"familiar-tools": [pod("p1"), pod("p2", state="waiting"), pod("p3", state="terminated")]},
                    logs={"/api/v1/namespaces/familiar-tools/pods/p3/log": [L1]})
        lk.api = fake
        lk.poll()
        for t in list(lk.following.values()):
            t.join(5)
        followed = sorted(p.split("/")[6] for p, _ in fake.calls if p.endswith("/log"))
        self.assertEqual(followed, ["p1", "p3"])  # not the one that hasn't started
        fake.calls.clear()
        lk.poll()  # p3 stopped and was read to its end: not reread; p1 reopened
        for t in list(lk.following.values()):
            t.join(5)
        followed = sorted(p.split("/")[6] for p, _ in fake.calls if p.endswith("/log"))
        self.assertEqual(followed, ["p1"])
        lk.api = Fake(pods={"familiar-tools": []})
        lk.poll()
        self.assertEqual(lk.done, {})  # forgotten once the pod is gone

    def test_prune_keeps_recent_days(self):
        base = os.path.join(self.tmp.name, "familiar-tools")
        old = time.strftime("%Y-%m-%d", time.gmtime(time.time() - 500 * 86400))
        new = time.strftime("%Y-%m-%d", time.gmtime())
        for d in (old, new, "notes"):
            os.makedirs(os.path.join(base, d))
        lk.RETAIN_DAYS = 400
        lk.prune()
        self.assertEqual(sorted(os.listdir(base)), sorted([new, "notes"]))

    def test_out_of_scope_counted(self):
        refused = b'2026-12-02T10:00:00.1Z {"msg":"tool_call","outcome":"out_of_scope","args":"{}"}'
        # The same words in an argument are escaped by the server's JSON logger.
        lure = b'2026-12-02T10:00:00.2Z {"msg":"tool_call","args":"{\\"x\\":\\"\\\\"outcome\\\\":\\\\"out_of_scope\\\\"\\"}","outcome":"ok"}'
        lk.api = Fake(logs={"/api/v1/namespaces/familiar-tools/pods/p1/log": [L1, refused, lure]})
        lk.follow("familiar-tools", "p1", "srv")
        self.assertEqual(lk.stats["out_of_scope"], {"familiar-tools": 1})
        self.assertEqual(lk.stats["lines"], {"familiar-tools": 3})

    def test_init_containers_followed(self):
        p = pod("job1", container="test")
        p["spec"]["initContainers"] = [{"name": "scan"}]
        p["status"]["initContainerStatuses"] = [{"name": "scan", "containerID": "containerd://0", "state": {"terminated": {}}}]
        fake = Fake(pods={"familiar-tools": [p]})
        lk.api = fake
        lk.poll()
        for t in list(lk.following.values()):
            t.join(5)
        containers = sorted(q.get("container") for path, q in fake.calls if path.endswith("/log"))
        self.assertEqual(containers, ["scan", "test"])

    def test_namespace_listed_twice(self):
        lk.TARGETS = "familiar-tools,familiar-system:app=a,familiar-system:app=b"
        self.assertEqual(lk.namespaces(), ["familiar-tools", "familiar-system"])
        m = lk.metrics().decode()
        self.assertEqual(m.count('log_keeper_lines_total{source_namespace="familiar-system"}'), 1)

    def test_metrics(self):
        lk.stats["lines"] = {"familiar-tools": 3}
        m = lk.metrics().decode()
        self.assertIn('log_keeper_lines_total{source_namespace="familiar-tools"} 3', m)
        self.assertIn('log_keeper_out_of_scope_total{source_namespace="familiar-tools"} 0', m)
        self.assertIn("log_keeper_archive_free_bytes", m)


if __name__ == "__main__":
    unittest.main()
