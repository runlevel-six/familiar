# SPDX-License-Identifier: Apache-2.0
"""Tests for argus.py's formatting and state (stdlib only; no Matrix).

Run: python3 -I deploy/v2/familiar/argus/argus_test.py
Not shipped: the kustomization's configMapGenerator lists only argus.py.
"""

import asyncio
import datetime
import importlib.util
import os
import signal
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("argus", os.path.join(HERE, "argus.py"))
argus = importlib.util.module_from_spec(spec)
spec.loader.exec_module(argus)

AT = datetime.datetime(2026, 12, 3, 19, 17, tzinfo=datetime.timezone.utc)
HOSTILE = '<a href="https://evil.example">click</a> @room @jase:example.org <img src=x onerror=alert(1)>'


def entry(i, advisory=True, **kw):
    e = {"item_id": i, "source": "advisories.example.org", "published": 1764800000,
         "title": f"Item {i}", "url": f"https://advisories.example.org/{i}",
         "summary": f"Summary {i}.", "advisory": advisory}
    e.update(kw)
    return e


class Compose(unittest.TestCase):
    def test_order_and_sections(self):
        body, htm = argus.compose([entry(3, False), entry(2), entry(1)], AT)
        self.assertTrue(body.startswith("ARGUS: 2 advisories, 1 other item (feeds read 19:17 UTC)"))
        self.assertLess(body.index("Item 1"), body.index("Item 2"))
        self.assertLess(body.index("Advisories"), body.index("Also read"))
        self.assertLess(body.index("Item 2"), body.index("Item 3"))
        self.assertIn("https://advisories.example.org/1", body)
        self.assertNotIn("https://advisories.example.org/3", body)  # other items: title only

    def test_singular(self):
        body, _ = argus.compose([entry(1)], AT)
        self.assertTrue(body.startswith("ARGUS: 1 advisory, 0 other items"))

    def test_hostile_text_is_escaped(self):
        _, htm = argus.compose([entry(1, title=HOSTILE, summary=HOSTILE, source=HOSTILE, url=HOSTILE)], AT)
        for bad in ["<a ", "<img", "<code><a"]:
            self.assertNotIn(bad, htm)
        self.assertIn("&lt;img", htm)
        body, htm = argus.compose([entry(1, title='<a href="https://evil.example/x">C</a> evil.example/y www.evil.example', url="")], AT)
        self.assertNotIn("evil", body + htm)

    def test_flagged(self):
        body, _ = argus.compose([entry(1, addressed_to_automation=True), entry(2, False, addressed_to_automation=True)], AT)
        self.assertIn("2 items addressed automated readers", body)
        self.assertEqual(body.count("⚠ "), 2)  # both items (the header says "marked ⚠")

    def test_size_cap(self):
        big = [entry(i, summary="x" * 1500) for i in range(1, 60)]
        body, _ = argus.compose(big, AT)
        self.assertLess(len(body), argus.MAX_MESSAGE + 2000)
        self.assertIn("more not shown", body)

    def test_mentions_suppressed(self):
        c = argus.message_content("b", "<p>b</p>")
        self.assertEqual(c["m.mentions"], {})
        self.assertEqual(c["msgtype"], "m.text")


class State(unittest.TestCase):
    def test_new_entries(self):
        got = argus.new_entries([entry(5), entry(7), {"item_id": "8"}, "junk", entry(3)], 4)
        self.assertEqual([e["item_id"] for e in got], [5, 7])

    def test_state_roundtrip(self):
        with tempfile.TemporaryDirectory() as d:
            argus.DATA = d
            self.assertIsNone(argus.load_state())
            argus.save_state({"last_item_id": 42})
            self.assertEqual(argus.load_state(), {"last_item_id": 42})


class Resilience(unittest.TestCase):
    """2026-12-07: ARGUS started before MAS, its token check failed, and the
    process stayed alive but unconnected for 41 hours."""

    def setUp(self):
        argus.stats.update(errors=0, connected=0, alive=0.0, last_check=0.0)

    def run_wait(self, results):
        calls, delays = iter(results), []

        def check():
            r = next(calls)
            if isinstance(r, Exception):
                raise r
            return r

        async def sleep(d):
            delays.append(d)

        who = asyncio.run(argus.wait_for_homeserver(check, sleep))
        return who, delays

    def test_backoff(self):
        self.assertEqual([argus.backoff(i) for i in range(8)], [5, 10, 20, 40, 80, 160, 300, 300])
        self.assertEqual(argus.backoff(10_000), 300)

    def test_retries_until_accepted(self):
        ok = {"user_id": argus.USER_ID, "device_id": argus.DEVICE_ID}
        who, delays = self.run_wait([argus.TokenCheckFailed("HTTP 401 M_UNKNOWN_TOKEN"), OSError("refused"), ok])
        self.assertEqual(who, ok)
        self.assertEqual(delays, [5, 10])
        self.assertEqual(argus.stats["errors"], 2)
        self.assertEqual(argus.stats["connected"], 0)  # connect() sets it, not the check

    def test_wrong_account_is_fatal(self):
        with self.assertRaises(RuntimeError):
            self.run_wait([{"user_id": "@someone:example.org", "device_id": argus.DEVICE_ID}])

    def test_probes(self):
        now = 10_000.0
        self.assertFalse(argus.alive(now))
        argus.stats["alive"] = now - 10
        self.assertTrue(argus.alive(now))  # alive while unconnected...
        self.assertFalse(argus.ready(now))  # ...but not ready
        argus.stats.update(connected=1, last_check=now - 10)
        self.assertTrue(argus.ready(now))
        self.assertFalse(argus.alive(now + 4 * argus.HEARTBEAT))

    def test_main_exits_when_run_fails(self):
        exits = []
        saved = (argus.run, argus._exit, argus.serve_metrics, signal.getsignal(signal.SIGTERM))

        async def boom():
            raise RuntimeError("Unable to introspect the access token")

        argus.run, argus._exit, argus.serve_metrics = boom, exits.append, lambda: None
        try:
            with self.assertLogs("argus", "ERROR"):
                argus.main()
        finally:
            argus.run, argus._exit, argus.serve_metrics = saved[:3]
            signal.signal(signal.SIGTERM, saved[3])
        self.assertEqual(exits, [1])


if __name__ == "__main__":
    unittest.main()
