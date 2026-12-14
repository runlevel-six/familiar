# SPDX-License-Identifier: Apache-2.0
"""Tests for the memory_pending plugin (stdlib only; Hermes stubbed).

Run: python3 -I deploy/v2/familiar/hermes/memory_pending_test.py
Not shipped: the kustomization's configMapGenerator lists only the plugin's files.
"""

import importlib.util
import json
import os
import sys
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location(
    "memory_pending", os.path.join(HERE, "plugins", "memory_pending", "__init__.py"))
mp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mp)

NOW = 1796760000.0
# The shape of a real staged batch (27842540, 2026-12-08).
BATCH = {
    "id": "27842540", "subsystem": "memory", "action": "batch", "origin": "assistant_tool",
    "summary": "apply 2 op(s) to memory: - patch span 'osd.1 = sdc, a renewed' -> ...",
    "created_at": NOW - 18 * 3600,
    "payload": {"action": "batch", "target": "memory", "operations": [
        {"action": "patch", "old_text": "osd.1 = sdc, a renewed", "content": "osd.1 = sdb, a renewed",
         "matched_entry": "Ceph: 3 OSDs x 14TB ..."},
        {"action": "remove", "old_text": "2026-12-03: Ceph upgrade done.", "matched_entry": "..."}]},
}
SINGLE = {"id": "aa11", "summary": "add to memory", "created_at": NOW - 360,
          "payload": {"action": "add", "target": "user", "content": "Prefers short replies."}}


class Describe(unittest.TestCase):
    def test_batch(self):
        got = mp.describe([BATCH], NOW)
        self.assertEqual(got["count"], 1)
        item = got["pending"][0]
        self.assertEqual(item["id"], "27842540")
        self.assertEqual(item["age_hours"], 18.0)
        self.assertEqual(item["target"], "memory")
        self.assertEqual(item["operations"], [
            {"action": "patch", "old_text": "osd.1 = sdc, a renewed", "content": "osd.1 = sdb, a renewed"},
            {"action": "remove", "old_text": "2026-12-03: Ceph upgrade done."}])
        self.assertNotIn("matched_entry", json.dumps(got))

    def test_single_and_order_kept(self):
        got = mp.describe([BATCH, SINGLE], NOW)
        self.assertEqual([p["id"] for p in got["pending"]], ["27842540", "aa11"])
        self.assertEqual(got["pending"][1]["operations"], [{"action": "add", "content": "Prefers short replies."}])
        self.assertEqual(got["pending"][1]["age_hours"], 0.1)

    def test_empty_and_malformed(self):
        self.assertEqual(mp.describe([], NOW)["count"], 0)
        got = mp.describe([{"id": "x", "payload": "junk"}, {"id": "y", "payload": {"action": "batch", "operations": "no"}}], NOW)
        self.assertEqual([p["operations"] for p in got["pending"]], [[], []])
        self.assertIsNone(got["pending"][0]["staged_at"])

    def test_long_text_clipped(self):
        rec = dict(SINGLE, payload={"action": "add", "target": "memory", "content": "x" * 2000})
        content = mp.describe([rec], NOW)["pending"][0]["operations"][0]["content"]
        self.assertTrue(content.endswith("[1400 more characters]"))


class Hermes(unittest.TestCase):
    def test_register(self):
        calls = []
        ctx = types.SimpleNamespace(register_tool=lambda **kw: calls.append(kw))
        mp.register(ctx)
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["name"], "memory_pending")
        self.assertEqual(calls[0]["schema"]["parameters"]["properties"], {})

    def stub(self, fn):
        tools = types.ModuleType("tools")
        wa = types.ModuleType("tools.write_approval")
        wa.list_pending = fn
        tools.write_approval = wa
        saved = {k: sys.modules.get(k) for k in ("tools", "tools.write_approval")}
        sys.modules.update({"tools": tools, "tools.write_approval": wa})
        self.addCleanup(lambda: [sys.modules.pop(k, None) if v is None else sys.modules.__setitem__(k, v)
                                 for k, v in saved.items()])

    def test_handle_reads_memory_subsystem_only(self):
        asked = []
        self.stub(lambda sub: asked.append(sub) or [SINGLE])
        got = json.loads(mp.handle({}))
        self.assertEqual(asked, ["memory"])
        self.assertEqual(got["count"], 1)

    def test_handle_reports_errors(self):
        def boom(_):
            raise OSError("permission denied")
        self.stub(boom)
        self.assertIn("could not read the pending queue", json.loads(mp.handle({}))["error"])

    def test_read_only(self):
        src = open(os.path.join(HERE, "plugins", "memory_pending", "__init__.py")).read()
        for word in ("discard_pending", "stage_write", "apply_memory_pending", "open(", "unlink", "write_text"):
            self.assertNotIn(word, src)


if __name__ == "__main__":
    unittest.main()
