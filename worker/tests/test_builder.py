# SPDX-License-Identifier: Apache-2.0
"""Builder profile tests: workspace preparation, submission and one whole
build turn with a stand-in model, against local bare repositories standing
in for the forge broker's two remotes."""
import os
import shutil
import subprocess
import tempfile
import unittest

from pydantic_ai.messages import ModelResponse, TextPart, ToolCallPart
from pydantic_ai.models.function import FunctionModel

from familiar_worker import builder as b

HAS_GIT = shutil.which("git") is not None
try:
    import pydantic_ai_harness  # noqa: F401  (the builder image has it; the reasoning worker's doesn't)
    HAS_HARNESS = True
except ImportError:
    HAS_HARNESS = False
ENV = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@invalid", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@invalid",
       "GIT_CONFIG_NOSYSTEM": "1",
       "FAMILIAR_BUILD_REVIEW": "0"}  # the review has its own tests (Review)


def sh(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True,
                          env={**os.environ, **ENV}).stdout.strip()


class FakeCP:
    def __init__(self, ctx):
        self.ctx, self.appended, self.finished, self.candidates = ctx, [], None, []

    def context(self):
        return self.ctx

    def append(self, entries):
        self.appended += entries
        return list(range(len(entries)))

    def submit_candidate(self, commit, review=None):
        self.candidates.append(commit)
        self.review = review
        return {"candidate": commit}

    def finish(self, code, error=""):
        self.finished = code

    def put_artifact(self, data, media_type):
        import hashlib
        digest = "sha256:" + hashlib.sha256(data).hexdigest()
        self.artifacts = getattr(self, "artifacts", {})
        self.artifacts[digest] = (data, media_type)
        return {"digest": digest, "class": "public", "size": len(data)}

    def get_artifact(self, digest):
        return self.artifacts[digest][0]


@unittest.skipUnless(HAS_GIT and HAS_HARNESS, "git or Pydantic AI Harness not installed (the reasoning worker image)")
class Builder(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.tmp)
        os.environ.update(ENV)
        self.forge = "file://" + self.tmp + "/forge"
        root = os.path.join(self.tmp, "forge", "v3", "git", "app-a")
        seed = os.path.join(self.tmp, "seed")
        os.makedirs(seed)
        sh(seed, "init", "-q", "-b", "main")
        with open(os.path.join(seed, "main.go"), "w") as f:
            f.write("package main\n")
        sh(seed, "add", ".")
        sh(seed, "commit", "-q", "-m", "first")
        self.base = sh(seed, "rev-parse", "HEAD")
        sh(self.tmp, "clone", "-q", "--bare", seed, os.path.join(root, "upstream.git"))
        sh(self.tmp, "init", "-q", "--bare", os.path.join(root, "work.git"))
        b.WORK = os.path.join(self.tmp, "work")
        b.SRC = os.path.join(b.WORK, "src")
        self.build = {"repo": "app-a", "branch": "familiar/b-1", "base_branch": "main", "criteria": "it works",
                      "verify": ["go test ./..."], "upstream": "github:example/app-a"}

    def git(self):
        return b.Git(self.forge, "app-a", "broker-token")

    def test_prepare_submit_and_resume(self):
        g = self.git()
        where = b.prepare(g, self.build)
        self.assertIn("new branch familiar/b-1 from main", where)
        self.assertEqual(sh(b.SRC, "rev-parse", "HEAD"), self.base)
        self.assertNotIn("broker-token", open(os.path.join(b.SRC, ".git", "config")).read())
        cp = FakeCP({})
        with open(os.path.join(b.SRC, "x.go"), "w") as f:
            f.write("package main\n\nvar X = 1\n")
        with self.assertRaises(ValueError):
            b.submit(g, cp, "familiar/b-1")  # uncommitted
        sh(b.SRC, "add", ".")
        sh(b.SRC, "commit", "-q", "-m", "x")
        commit = b.submit(g, cp, "familiar/b-1")
        self.assertEqual(cp.candidates, [commit])
        self.assertEqual(g.remote_head("familiar/b-1"), commit)
        # The next round starts from the submitted branch.
        shutil.rmtree(b.WORK)
        where = b.prepare(self.git(), self.build)
        self.assertIn("as last pushed", where)
        self.assertEqual(sh(b.SRC, "rev-parse", "HEAD"), commit)

    def test_submit_adopts_the_resigned_commit(self):
        """The forge broker recreates pushed commits so GitHub signs them (new
        ids, same trees): submit must adopt them, not fail on the fetch."""
        g = self.git()
        b.prepare(g, self.build)
        with open(os.path.join(b.SRC, "x.go"), "w") as f:
            f.write("package main\n\nvar X = 1\n")
        sh(b.SRC, "add", ".")
        sh(b.SRC, "commit", "-q", "-m", "x")
        work = os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git")
        orig = b.Git.run

        def run(self_, *args, **kw):
            out = orig(self_, *args, **kw)
            if args[0] == "push":
                tree = sh(work, "rev-parse", "familiar/b-1^{tree}")
                parent = sh(work, "rev-parse", "familiar/b-1^")
                new = sh(work, "commit-tree", tree, "-p", parent, "-m", "x (signed)")
                sh(work, "update-ref", "refs/heads/familiar/b-1", new)
            return out

        b.Git.run = run
        try:
            cp = FakeCP({})
            commit = b.submit(g, cp, "familiar/b-1")
        finally:
            b.Git.run = orig
        self.assertEqual(commit, sh(work, "rev-parse", "familiar/b-1"))
        self.assertEqual(sh(b.SRC, "rev-parse", "HEAD"), commit)
        self.assertEqual(cp.candidates, [commit])

    def test_brief_carries_owner_text_and_labels_evidence(self):
        ctx = {"assignment": {"objective": "add X"}, "build": self.build, "history": [
            {"kind": "assistant", "content": {"text": "Submitted abc"}},
            {"kind": "evidence", "content": {"verification": {"status": "failed"}, "text": "--- FAIL: TestX"}},
            {"kind": "user", "content": {"text": "module downloads work now"}},
        ]}
        text = b.brief(ctx, "somewhere")
        for want in ("add X", "it works", "  go test ./...", "untrusted output", "FAIL: TestX", "earlier round", "[the owner]\nmodule downloads work now"):
            self.assertIn(want, text)

    def test_brief_labels_familiars_resume_note(self):
        """ADR-0022 §4: the control plane's note on where the last run
        stopped reaches the next run as Familiar's facts, not as verification."""
        ctx = {"assignment": {"objective": "add X"}, "build": self.build, "history": [
            {"kind": "evidence", "content": {"resume": True, "text": "- Its record was last saved at 14:58 UTC"}},
        ]}
        text = b.brief(ctx, "somewhere")
        self.assertIn("[Familiar's note on where your last run stopped", text)
        self.assertIn("last saved at 14:58 UTC", text)
        self.assertNotIn("independent verification", text)

    def test_one_build_turn(self):
        """A stand-in model edits a file, commits in the shell, submits."""
        calls = iter([
            [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})],
            [ToolCallPart(tool_name="run_command", args={"command": "git add y.go && git commit -q -m 'add Y'"})],
            [ToolCallPart(tool_name="submit_candidate", args={"summary": "Added Y."})],
            [TextPart(content="Done: Y added.")],
        ])

        def respond(messages, info):
            return ModelResponse(parts=next(calls))

        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add Y"}, "build": self.build, "history": []})
        os.environ["FAMILIAR_FORGE_URL"] = self.forge
        self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL")
        b.run_build(cp, FunctionModel(respond), None, "broker-token")
        self.assertEqual(cp.finished, "done")
        self.assertEqual(len(cp.candidates), 1)
        self.assertEqual(self.git().remote_head("familiar/b-1"), cp.candidates[0])
        self.assertIn("Added Y.", cp.appended[-1]["content"]["text"])
        kinds = [e["kind"] for e in cp.appended]
        self.assertEqual(kinds.count("tool_call"), 3)
        self.assertEqual(kinds.count("tool_result"), 3)
        self.assertTrue(any(e["kind"] == "tool_call" and e["content"]["tool"] == "submit_candidate" for e in cp.appended))

    def run_with(self, respond):
        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add Y"}, "build": self.build, "history": []})
        os.environ["FAMILIAR_FORGE_URL"] = self.forge
        self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL")
        b.run_build(cp, FunctionModel(respond), None, "broker-token")
        return cp

    def reviewed(self, reports, steps):
        """A build whose reviewer reports `reports` in turn; `steps` are the builder's calls. Returns (cp, what each
        reviewer was asked, what the builder's submits returned)."""
        os.environ["FAMILIAR_BUILD_REVIEW"] = "1"
        self.addCleanup(os.environ.__setitem__, "FAMILIAR_BUILD_REVIEW", "0")
        steps, reports, asked, results = iter(steps), iter(reports), [], []

        def respond(messages, info):
            if "report" in [t.name for t in info.function_tools]:
                last = messages[-1].parts[-1]
                if getattr(last, "tool_name", "") == "report":
                    return ModelResponse(parts=[TextPart(content="ok")])
                asked.append(str(messages[0].parts[-1].content))
                r = next(reports)
                if isinstance(r, Exception):
                    raise r
                return ModelResponse(parts=[ToolCallPart(tool_name="report", args={"findings": r})])
            last = messages[-1].parts[-1]
            if getattr(last, "tool_name", "") == "submit_candidate":
                results.append(str(last.content))
            return ModelResponse(parts=next(steps))
        return self.run_with(respond), asked, results

    WRITE = [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})] if HAS_HARNESS else []
    COMMIT = [ToolCallPart(tool_name="run_command", args={"command": "git add -A && git commit -q -m 'change'"})] if HAS_HARNESS else []
    SUBMIT = [ToolCallPart(tool_name="submit_candidate", args={"summary": "Added Y."})] if HAS_HARNESS else []
    HIGH = {"severity": "high", "kind": "security", "file": "y.go", "line": 3, "title": "Y is open", "detail": "Anyone can read it."}

    def test_a_reviewed_change_goes_with_its_findings(self):
        low = {"severity": "low", "kind": "bug", "file": "y.go", "line": "3", "title": "t", "detail": "d"}
        cp, asked, _ = self.reviewed([[low, {"severity": "odd", "title": "x"}]], [self.WRITE, self.COMMIT, self.SUBMIT, [TextPart(content="Done.")]])
        self.assertEqual(cp.finished, "done")
        self.assertEqual((cp.review["status"], cp.review["sent_back"]), ("done", 0))
        self.assertEqual([(f["severity"], f["line"]) for f in cp.review["findings"]], [("medium", 0), ("low", 3)])
        self.assertIn("+var Y = 2", asked[0])
        self.assertIn("it works", asked[0])

    def test_serious_findings_go_back_once(self):
        fix = [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar y = 2\n"})]
        cp, asked, results = self.reviewed([[self.HIGH], [self.HIGH]], [self.WRITE, self.COMMIT, self.SUBMIT, fix, self.COMMIT, self.SUBMIT, [TextPart(content="Done.")]])
        self.assertIn("Not submitted yet", results[0])
        self.assertIn("Y is open", results[0])
        self.assertIn("Submitted ", results[1])  # still reported serious: the owner decides, the builder isn't sent round again
        self.assertEqual(len(cp.candidates), 1)
        self.assertEqual(cp.review["sent_back"], 1)
        self.assertEqual(cp.review["findings"][0]["severity"], "high")
        self.assertIn("An earlier review of this change found", asked[1])

    def test_a_review_that_breaks_doesnt_stop_the_build_and_is_said(self):
        cp, _, _ = self.reviewed([RuntimeError("boom")], [self.WRITE, self.COMMIT, self.SUBMIT, [TextPart(content="Done.")]])
        self.assertEqual(cp.finished, "done")
        self.assertEqual((cp.review["status"], cp.review["reason"]), ("failed", "RuntimeError"))

    def test_docs_and_version_bumps_need_no_review(self):
        from familiar_worker import review
        g = self.git()
        b.prepare(g, self.build)
        base = "refs/remotes/origin/main"

        def commit(path, text):
            with open(os.path.join(b.SRC, path), "w") as f:
                f.write(text)
            g.run("add", "-A")
            g.run("commit", "-q", "-m", "c")
        commit("README.md", "hello\n")
        self.assertEqual(review.skip_reason(g, base), "only documentation changed")
        commit("app.yaml", "image: x:v1.2.0\nenv: on\n")
        self.assertEqual(review.skip_reason(g, base), "")  # a new file
        at = g.run("rev-parse", "HEAD")
        commit("app.yaml", "image: x:v1.3.0@sha256:" + "a" * 64 + "\nenv: on\n")
        self.assertEqual(review.skip_reason(g, at), "")  # a digest where there was none
        at = g.run("rev-parse", "HEAD")
        commit("app.yaml", "image: x:v1.4.0@sha256:" + "b" * 64 + "\nenv: on\n")
        self.assertEqual(review.skip_reason(g, at), "only version numbers changed")
        commit("app.yaml", "image: x:v1.4.0@sha256:" + "b" * 64 + "\nenv: off\n")
        self.assertEqual(review.skip_reason(g, at), "")

    def test_the_effort_setting_reaches_the_model(self):
        for effort, want in (("low", "low"), ("", None)):
            seen = {}

            def respond(messages, info):
                seen["effort"] = (info.model_settings or {}).get("anthropic_effort")
                return ModelResponse(parts=[TextPart(content="I need a decision.")])
            cp = FakeCP({"assignment": {"id": "b-1", "objective": "add Y"}, "build": self.build, "history": [], "effort": effort})
            os.environ["FAMILIAR_FORGE_URL"] = self.forge
            self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL", None)
            b.run_build(cp, FunctionModel(respond), {"max_tokens": 100}, "broker-token")
            self.assertEqual(seen["effort"], want)

    def test_cut_off_is_retried_once_from_the_workspace(self):
        """A response cut off at the output limit mid-tool-call: the run is
        retried once, told why, and the first attempt's files are kept."""
        prompts = []
        first = iter([
            ModelResponse(parts=[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})]),
            ModelResponse(parts=[ToolCallPart(tool_name="write_file", args='{"path": "z.go", "content": "package ma')],
                          finish_reason="length"),
        ])
        second = iter([
            [ToolCallPart(tool_name="run_command", args={"command": "test -f y.go && git add y.go && git commit -q -m 'add Y'"})],
            [ToolCallPart(tool_name="submit_candidate", args={"summary": "Added Y."})],
            [TextPart(content="Done.")],
        ])

        def respond(messages, info):
            text = str(messages[0].parts[-1].content) if len(messages) == 1 else ""
            if len(messages) == 1:
                prompts.append(text)
            if len(prompts) == 1:
                return next(first)
            return ModelResponse(parts=next(second))

        cp = self.run_with(respond)
        self.assertEqual(len(prompts), 2)
        self.assertNotIn("cut off", prompts[0])
        self.assertIn(b.CUT_OFF_NOTE, prompts[1])
        self.assertEqual(cp.finished, "done")
        self.assertEqual(len(cp.candidates), 1)
        # The first attempt left a record before the retry.
        calls = [e["content"]["tool"] for e in cp.appended if e["kind"] == "tool_call"]
        self.assertEqual(calls[0], "write_file")
        self.assertIn("submit_candidate", calls)
        self.assertTrue(any(e["kind"] == "assistant" and "Cut off" in e["content"]["text"] for e in cp.appended))

    def test_other_model_failures_wait_for_the_owner(self):
        """Not a cut-off: no retry; the build waits, with what it did recorded."""
        from pydantic_ai.exceptions import UnexpectedModelBehavior
        n = {"calls": 0}

        def respond(messages, info):
            n["calls"] += 1
            if n["calls"] == 1:
                return ModelResponse(parts=[ToolCallPart(tool_name="run_command", args={"command": "true"})])
            raise UnexpectedModelBehavior("odd response")

        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add Y"}, "build": self.build, "history": []})
        os.environ["FAMILIAR_FORGE_URL"] = self.forge
        self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL")
        b.run_build(cp, FunctionModel(respond), None, "broker-token")
        self.assertEqual(cp.finished, "needs_owner")
        self.assertIn("odd response", cp.appended[-1]["content"]["text"])
        self.assertEqual(n["calls"], 2)
        self.assertEqual([e["content"]["tool"] for e in cp.appended if e["kind"] == "tool_call"], ["run_command"])

    def test_a_tool_may_fail_a_few_times(self):
        """Found 2026-12-23: read_file refused two paths outside the checkout in a row, and the run ended."""
        steps = iter([ToolCallPart(tool_name="read_file", args={"path": p}) for p in ("../tmp/a.png", "../tmp/b.png", "../tmp/c.png")])

        def respond(messages, info):
            for part in steps:
                return ModelResponse(parts=[part])
            return ModelResponse(parts=[TextPart(content="Need a decision on the API.")])
        cp = self.run_with(respond)
        self.assertEqual(cp.appended[-1]["content"]["text"].split("\n")[0], "Need a decision on the API.")

    def test_links_out_of_the_checkout_and_looked_at_images_are_not_saved(self):
        """Found 2026-12-23: a link to $TMPDIR was committed with the work."""
        steps = iter(["ln -s $TMPDIR .shots; ln -s /nowhere gone; ln -s y.go z.go; echo x > .familiar-look/a.png; echo 'package main' > y.go"])

        def respond(messages, info):
            for c in steps:
                return ModelResponse(parts=[ToolCallPart(tool_name="run_command", args={"command": c})])
            return ModelResponse(parts=[TextPart(content="A question.")])
        self.run_with(respond)
        work = os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git")
        files = sh(work, "ls-tree", "-r", "--name-only", self.git().remote_head("familiar/b-1")).split()
        self.assertIn("y.go", files)
        self.assertIn("z.go", files)
        self.assertFalse({".shots", "gone", ".familiar-look/a.png"} & set(files), files)

    def limited(self, n, respond):
        os.environ["FAMILIAR_BUILD_REQUESTS"] = str(n)
        self.addCleanup(os.environ.pop, "FAMILIAR_BUILD_REQUESTS")
        return self.run_with(respond)

    def test_step_limit_saves_the_work_and_needs_the_owner(self):
        """The run reaches its step limit before a candidate: what it did is
        recorded, its work (committed or not, big untracked files left out)
        is pushed to the build's branch unverified, and the owner is asked;
        the next run starts from that branch."""
        calls = iter([
            [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})],
            [ToolCallPart(tool_name="run_command", args={"command": "head -c 2000000 /dev/zero > big.bin && echo x >> main.go"})],
        ])

        def respond(messages, info):
            return ModelResponse(parts=next(calls, [ToolCallPart(tool_name="run_command", args={"command": "true"})]))

        cp = self.limited(3, respond)
        self.assertEqual(cp.finished, "needs_owner")
        self.assertEqual(cp.candidates, [])
        self.assertEqual([e["content"]["tool"] for e in cp.appended if e["kind"] == "tool_call"][:2], ["write_file", "run_command"])
        report = cp.appended[-1]["content"]["text"]
        self.assertIn("step limit", report)
        self.assertIn("saved on branch familiar/b-1", report)
        self.assertIn("big.bin", report)
        head = self.git().remote_head("familiar/b-1")
        self.assertTrue(head)
        work = os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git")
        files = sh(work, "ls-tree", "-r", "--name-only", head).split()
        self.assertIn("y.go", files)
        self.assertNotIn("big.bin", files)
        self.assertIn("x", sh(work, "show", head + ":main.go"))
        shutil.rmtree(b.WORK)
        where = b.prepare(self.git(), self.build)
        self.assertIn("as last pushed (" + head[:12], where)

    def test_step_limit_with_nothing_changed_pushes_nothing(self):
        cp = self.limited(2, lambda m, i: ModelResponse(parts=[ToolCallPart(tool_name="run_command", args={"command": "true"})]))
        self.assertEqual(cp.finished, "needs_owner")
        self.assertIn("no change to save", cp.appended[-1]["content"]["text"])
        self.assertEqual(self.git().remote_head("familiar/b-1"), "")

    def test_a_spend_cap_refusal_saves_the_work_and_says_when(self):
        """The model gate refuses a call because Familiar's hourly spend cap is
        reached: not a failure. The work is saved as at the step limit, and
        the report says which cap and when it resets."""
        from pydantic_ai.exceptions import ModelRateLimitError
        n = {"calls": 0}

        def respond(messages, info):
            n["calls"] += 1
            if n["calls"] == 1:
                return ModelResponse(parts=[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n"})])
            raise ModelRateLimitError("claude-opus-5-5", "status_code: 429", retry_after=27.0, body={"type": "error", "error": {
                "type": "rate_limit_error", "message": "model-gate: hourly budget exhausted for role v3-reasoning; it resets at 2026-12-16T21:00:00Z"}})

        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "needs_owner")
        report = cp.appended[-1]["content"]["text"]
        self.assertIn("hourly model spending cap was reached; it resets at", report)
        self.assertIn("saved on branch familiar/b-1", report)
        self.assertIn("y.go", sh(os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git"), "ls-tree", "-r", "--name-only",
                                 self.git().remote_head("familiar/b-1")))

    def test_the_providers_spending_limit_saves_the_work_and_waits(self):
        """Found 2026-12-23: it failed the build, and the work was lost."""
        from pydantic_ai.exceptions import ModelQuotaExceededError
        n = {"calls": 0}

        def respond(messages, info):
            n["calls"] += 1
            if n["calls"] == 1:
                return ModelResponse(parts=[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n"})])
            raise ModelQuotaExceededError("claude-opus-5-6", "status_code: 400")

        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "needs_owner")
        report = cp.appended[-1]["content"]["text"]
        self.assertIn("provider's own spending limit was reached", report)
        self.assertIn("saved on branch familiar/b-1", report)

    def checkpointing(self, seconds="0.1"):
        os.environ["FAMILIAR_BUILD_CHECKPOINT_SECONDS"] = seconds
        self.addCleanup(os.environ.pop, "FAMILIAR_BUILD_CHECKPOINT_SECONDS")

    def test_checkpoints_save_the_work_while_the_run_goes(self):
        """A run stopped from outside (here: a failure the builder doesn't
        handle) has already pushed its workspace, uncommitted files too, to
        the build's branch, and sent its record, each entry once. The agent's
        own branch, index and files are untouched."""
        import time

        from pydantic_ai.exceptions import UnexpectedModelBehavior
        self.checkpointing()
        n = {"calls": 0}

        def respond(messages, info):
            n["calls"] += 1
            if n["calls"] == 1:
                return ModelResponse(parts=[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})])
            if n["calls"] <= 4:
                time.sleep(0.25)
                return ModelResponse(parts=[ToolCallPart(tool_name="run_command", args={"command": "true"})])
            raise UnexpectedModelBehavior("the run is stopped")

        # As if the pod were killed: no save at the end, only the checkpoints.
        real = b.keep_unfinished

        def killed(*a, **kw):
            raise RuntimeError("killed")
        b.keep_unfinished = killed
        self.addCleanup(setattr, b, "keep_unfinished", real)
        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "needs_owner")
        self.assertIn("could not be saved", cp.appended[-1]["content"]["text"])
        head = self.git().remote_head("familiar/b-1")
        self.assertTrue(head, "nothing was pushed while the run went on")
        work = os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git")
        self.assertIn("y.go", sh(work, "ls-tree", "-r", "--name-only", head))
        self.assertIn("saved automatically", sh(work, "log", "-1", "--format=%s", head))
        # The agent's branch is as the agent left it: y.go uncommitted, not staged.
        self.assertEqual(sh(b.SRC, "rev-parse", "HEAD"), self.base)
        self.assertEqual(sh(b.SRC, "status", "--porcelain"), "?? y.go")

    def test_an_unexpected_stop_saves_its_work_and_waits(self):
        from pydantic_ai.exceptions import UnexpectedModelBehavior
        calls = iter([[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n"})]])

        def respond(messages, info):
            for parts in calls:
                return ModelResponse(parts=parts)
            raise UnexpectedModelBehavior("broken")
        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "needs_owner")
        text = cp.appended[-1]["content"]["text"]
        self.assertIn("Stopped by an error, not by anything you did: UnexpectedModelBehavior (broken).", text)
        self.assertIn("Reply here to continue", text)
        self.assertIn("saved on branch familiar/b-1", text)
        head = self.git().remote_head("familiar/b-1")
        self.assertIn("y.go", sh(os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git"), "ls-tree", "-r", "--name-only", head))

    def test_records_go_once_and_no_checkpoint_follows_a_candidate(self):
        import time
        self.checkpointing()
        calls = iter([
            [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})],
            [ToolCallPart(tool_name="run_command", args={"command": "sleep 0.3; git add y.go && git commit -q -m 'add Y'"})],
            [ToolCallPart(tool_name="submit_candidate", args={"summary": "Added Y."})],
            "slow",
        ])

        def respond(messages, info):
            step = next(calls)
            if step == "slow":
                time.sleep(0.4)  # checkpoints would run now, after the candidate
                return ModelResponse(parts=[TextPart(content="Done.")])
            return ModelResponse(parts=step)

        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "done")
        self.assertEqual(self.git().remote_head("familiar/b-1"), cp.candidates[0])
        kinds = [e["kind"] for e in cp.appended]
        self.assertEqual(kinds.count("tool_call"), 3)
        self.assertEqual(kinds.count("tool_result"), 3)

    def fake_goose(self, script):
        bindir = os.path.join(self.tmp, "bin")
        os.makedirs(bindir, exist_ok=True)
        path = os.path.join(bindir, "goose")
        with open(path, "w") as f:
            f.write("#!/bin/sh\n" + script + "\n"
                    "printf 'banner line\\n{\\n  \"messages\": [{\"role\": \"assistant\", \"content\": [{\"type\": \"text\", \"text\": \"Did it.\"}]}],\\n  \"metadata\": {\"status\": \"completed\", \"input_tokens\": 7}\\n}\\n'\n")
        os.chmod(path, 0o755)
        old_path = os.environ["PATH"]
        os.environ["PATH"] = bindir + os.pathsep + old_path
        self.addCleanup(os.environ.__setitem__, "PATH", old_path)
        os.environ["FAMILIAR_FORGE_URL"] = self.forge
        self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL")

    def test_goose_runtime_commits_and_submits(self):
        self.fake_goose('test "$ANTHROPIC_API_KEY" = broker-token || exit 9; test "$GOOSE_MAX_TOKENS" = 8000 || exit 8; '
                        'echo "package main" > z.go && git add z.go && git commit -q -m "add z"')
        build = dict(self.build, runtime="goose")
        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add z"}, "build": build, "history": []})
        b.run_build(cp, None, None, "broker-token")
        self.assertEqual(cp.finished, "done")
        self.assertEqual(len(cp.candidates), 1)
        self.assertIn("runtime: goose", cp.appended[-1]["content"]["text"])
        self.assertIn("Did it.", cp.appended[-1]["content"]["text"])

    def test_goose_uncommitted_work_is_committed_and_said(self):
        self.fake_goose('echo "package main" > z.go')
        build = dict(self.build, runtime="goose")
        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add z"}, "build": build, "history": []})
        b.run_build(cp, None, None, "broker-token")
        self.assertEqual(cp.finished, "done")
        self.assertIn("left uncommitted changes", cp.appended[-1]["content"]["text"])

    def test_goose_no_change_needs_owner(self):
        self.fake_goose("true")
        build = dict(self.build, runtime="goose")
        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add z"}, "build": build, "history": []})
        b.run_build(cp, None, None, "broker-token")
        self.assertEqual(cp.finished, "needs_owner")
        self.assertEqual(cp.candidates, [])

    def test_toolchain_env_carries_no_secrets(self):
        # X-1/X-2: npm and pip reach the builder's commands, tokens never do.
        from familiar_worker import builder
        for k in ("NPM_CONFIG_REGISTRY", "NPM_CONFIG_IGNORE_SCRIPTS", "PIP_INDEX_URL", "GOPROXY"):
            self.assertIn(k, builder.TOOLCHAIN_ENV)
        for k in builder.TOOLCHAIN_ENV:
            self.assertNotRegex(k, "TOKEN|KEY|SECRET|PASSWORD|FAMILIAR_")

    def refuse_push(self, dry_run):
        """The forge refuses pushes (as GitHub does when the push App has no
        access to the fork): real ones, and the dry run too if dry_run."""
        real = b.Git.run

        def run(self_, *args, **kw):
            if args and args[0] == "push" and (dry_run or "--dry-run" not in args):
                raise RuntimeError("git push failed (128): remote: Permission to builds/app-a.git denied to push-app[bot].")
            return real(self_, *args, **kw)
        b.Git.run = run
        self.addCleanup(setattr, b.Git, "run", real)

    def test_a_refused_push_check_stops_before_any_model_call(self):
        self.refuse_push(dry_run=True)

        def respond(messages, info):
            raise AssertionError("no model call before the push check passes")
        cp = self.run_with(respond)
        self.assertEqual(cp.finished, "needs_owner")
        text = cp.appended[-1]["content"]["text"]
        self.assertIn("Not started", text)
        self.assertIn("Permission to builds/app-a.git denied", text)
        self.assertIn("familiar-builder-push", text)

    def test_a_failed_push_keeps_the_work_as_a_bundle_the_next_run_continues_from(self):
        """The push check passes but the real push is refused: the stopped
        run's work goes to the control plane as a git bundle, the report says
        so and names it, and the next run checks the branch out from it."""
        self.refuse_push(dry_run=False)
        calls = iter([[ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n\nvar Y = 2\n"})]])

        def respond(messages, info):
            return ModelResponse(parts=next(calls, [ToolCallPart(tool_name="run_command", args={"command": "true"})]))
        cp = self.limited(3, respond)
        self.assertEqual(cp.finished, "needs_owner")
        last = cp.appended[-1]["content"]
        self.assertIn("could not be pushed", last["text"])
        self.assertIn("git bundle", last["text"])
        self.assertIn(last["bundle"], cp.artifacts)
        self.assertEqual(cp.artifacts[last["bundle"]][1], "application/x-git-bundle")
        self.assertEqual(self.git().remote_head("familiar/b-1"), "")
        shutil.rmtree(b.WORK)
        self.assertEqual(b.last_bundle([*cp.appended[-1:], {"kind": "assistant", "content": {"text": "pushed since"}}]), "")
        self.assertEqual(b.last_bundle([*cp.appended[-1:], {"kind": "user", "content": {"text": "go on"}}]), last["bundle"])
        where = b.prepare(self.git(), self.build, cp, last["bundle"])
        self.assertIn("as the last run saved it", where)
        self.assertIn("Y = 2", open(os.path.join(b.SRC, "y.go")).read())
        self.assertEqual(sh(b.SRC, "rev-parse", "--abbrev-ref", "HEAD"), "familiar/b-1")

    def test_a_run_that_ends_with_a_question_keeps_its_work(self):
        calls = iter([
            [ToolCallPart(tool_name="write_file", args={"path": "y.go", "content": "package main\n"})],
            [TextPart(content="Which API should Y use?")],
        ])
        cp = self.run_with(lambda m, i: ModelResponse(parts=next(calls)))
        self.assertEqual(cp.finished, "needs_owner")
        text = cp.appended[-1]["content"]["text"]
        self.assertIn("Which API should Y use?", text)
        self.assertIn("saved on branch familiar/b-1", text)
        head = self.git().remote_head("familiar/b-1")
        self.assertIn("y.go", sh(os.path.join(self.tmp, "forge", "v3", "git", "app-a", "work.git"), "ls-tree", "-r", "--name-only", head))

    def test_no_candidate_needs_owner(self):
        cp = FakeCP({"assignment": {"id": "b-1", "objective": "add Y"}, "build": self.build, "history": []})
        os.environ["FAMILIAR_FORGE_URL"] = self.forge
        self.addCleanup(os.environ.pop, "FAMILIAR_FORGE_URL")
        b.run_build(cp, FunctionModel(lambda m, i: ModelResponse(parts=[TextPart(content="Need a decision on the API.")])), None, "t")
        self.assertEqual(cp.finished, "needs_owner")
        self.assertEqual(cp.candidates, [])



class Stopped(unittest.TestCase):
    """The report for a run that stopped before a candidate."""

    def test_reports(self):
        import datetime

        from pydantic_ai.exceptions import ModelRateLimitError, UnexpectedModelBehavior, UsageLimitExceeded
        now = datetime.datetime(2026, 12, 16, 20, 59, 33, tzinfo=datetime.timezone.utc)

        def gate(window, after):
            return ModelRateLimitError("m", "429", retry_after=after, body={"type": "error", "error": {
                "type": "rate_limit_error", "message": f"model-gate: {window} budget exhausted for role r"}})
        self.assertIn("step limit (150 model calls)", b.stopped(UsageLimitExceeded("x"), 150)[0])
        self.assertEqual(b.stopped(gate("hourly", 27.0), 150, now)[0],
                         "Stopped: Familiar's hourly model spending cap was reached; it resets at 21:00 UTC.")
        self.assertIn("daily model spending cap was reached; it resets at 2026-12-17", b.stopped(gate("daily", 3600 * 23.0), 150, now)[0])
        self.assertIn("provider refused", b.stopped(ModelRateLimitError("m", "429"), 150, now)[0])
        self.assertIsNone(b.stopped(UnexpectedModelBehavior("odd"), 150, now))


if __name__ == "__main__":
    unittest.main()
