# SPDX-License-Identifier: Apache-2.0
"""Worker unit tests: python -m unittest discover -s tests (from worker/)."""
import json
import os
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from pydantic_ai.messages import ModelRequest, ModelResponse

from familiar_worker import main as w
from familiar_worker.protocol import ControlPlane, Fenced, ProtocolError


def U(t):
    return {"kind": "user", "content": {"text": t}}


def A(t):
    return {"kind": "assistant", "content": {"text": t}}


class ToMessages(unittest.TestCase):
    def test_pending_owner_messages_are_the_prompt(self):
        msgs, prompt = w.to_messages("obj", [U("hi"), A("hello"), U("q1"), U("q2")])
        self.assertEqual(prompt, "q1\n\nq2")
        self.assertEqual([type(m) for m in msgs], [ModelRequest, ModelResponse])

    def test_objective_starts_an_empty_conversation(self):
        msgs, prompt = w.to_messages("design the cache", [])
        self.assertEqual(msgs, [])
        self.assertIn("design the cache", prompt)

    def test_bounded_keeps_newest_and_says_so(self):
        hist = []
        for i in range(50):
            hist += [U(f"u{i} " + "x" * 100), A(f"a{i} " + "y" * 100)]
        hist.append(U("latest"))
        msgs, prompt = w.to_messages("obj", hist, max_chars=1000)
        self.assertEqual(prompt, "latest")
        self.assertIn("earlier turns omitted", msgs[0].parts[0].content)
        self.assertIn("a49", msgs[-1].parts[0].content)  # newest kept
        self.assertLess(sum(len(str(p.content)) for m in msgs for p in m.parts), 1400)

    def test_alternation_after_bounding(self):
        msgs, _ = w.to_messages("obj", [A("orphan answer"), U("q")])
        self.assertIsInstance(msgs[0], ModelRequest)

    def test_unknown_kinds_are_not_turns(self):
        msgs, prompt = w.to_messages("obj", [U("a"), {"kind": "tool_call", "content": {"x": 1}}, A("b"), U("c")])
        self.assertEqual(len(msgs), 2)
        self.assertEqual(prompt, "c")


class FakeCP:
    """A control plane worker API good enough to drive a turn."""

    def __init__(self, history, fence_after=None):
        self.history, self.appended, self.finished, self.calls = list(history), [], None, []
        self.fence_after = fence_after
        cp = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def _send(self, code, body):
                b = json.dumps(body).encode()
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                self.wfile.write(b)

            def do_GET(self):
                cp.calls.append(("GET", self.path, self.headers.get("Authorization")))
                if cp.fence_after == "context":
                    return self._send(401, {"error": "execution no longer live"})
                hist = [dict(e, seq=i + 1, cls="internal-private") for i, e in enumerate(cp.history)]
                after = int(self.path.split("after=")[1])
                page = hist[after:after + 2]
                self._send(200, {"assignment": {"id": "a1", "objective": "obj", "class": "internal-private", "template": "tmpl-reasoning",
                                                "attempt": 1}, "history": page, "artifacts": [],
                                 "next_after": after + len(page), "more": after + len(page) < len(hist)})

            def do_POST(self):
                n = int(self.headers.get("Content-Length", 0))
                body = json.loads(self.rfile.read(n) or b"{}")
                cp.calls.append(("POST", self.path, self.headers.get("Authorization")))
                if cp.fence_after == "append" and self.path == "/w/history":
                    return self._send(409, {"error": "execution no longer live"})
                if self.path == "/w/history":
                    cp.appended += body["entries"]
                    return self._send(201, {"seqs": [99]})
                if self.path == "/w/finish":
                    cp.finished = body["code"]
                    return self._send(200, {"state": "blocked"})
                if self.path == "/w/heartbeat":
                    return self._send(200, {"ok": True})
                self._send(500, {})

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.srv.server_address[1]}"

    def close(self):
        self.srv.shutdown()


class Turn(unittest.TestCase):
    def test_a_turn_reads_pages_appends_and_waits_for_the_owner(self):
        f = FakeCP([U("hello"), A("hi"), U("what about the cache?")])
        self.addCleanup(f.close)
        cp = ControlPlane(f.url, "worker-token")
        w.run_turn(cp, w.stand_in_model(10))
        self.assertEqual(len([c for c in f.calls if c[0] == "GET"]), 2)  # two pages
        self.assertTrue(all(c[2] == "Bearer worker-token" for c in f.calls))
        self.assertEqual(len(f.appended), 1)
        self.assertEqual(f.appended[0]["kind"], "assistant")
        self.assertNotIn("class", f.appended[0])  # the control plane labels it
        self.assertEqual(f.finished, "needs_owner")

    def test_fenced_stops_without_writing(self):
        for where in ("context", "append"):
            f = FakeCP([U("q")], fence_after=where)
            self.addCleanup(f.close)
            with self.assertRaises(Fenced):
                w.run_turn(ControlPlane(f.url, "t"), w.stand_in_model(10))
            self.assertIsNone(f.finished)

    def test_other_errors_are_protocol_errors(self):
        f = FakeCP([U("q")])
        self.addCleanup(f.close)
        with self.assertRaises(ProtocolError):
            ControlPlane(f.url, "t")._call("POST", "/w/unknown", {})


class NoPhoneHome(unittest.TestCase):
    def test_version_check_and_banner_are_off(self):
        from pydantic_ai import _version_check
        self.assertFalse(_version_check.version_check_enabled())
        self.assertEqual(os.environ.get("PYDANTIC_AI_NO_BANNER"), "1")


class Measure(unittest.TestCase):
    def test_measure_runs_offline(self):
        os.environ.update(FAMILIAR_MEASURE_TURNS="20", FAMILIAR_MEASURE_TOOL_BYTES="100000")
        w.measure()


if __name__ == "__main__":
    unittest.main()
