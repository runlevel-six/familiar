// SPDX-License-Identifier: Apache-2.0
// The conversation composer (openConvo in app.js): a build's own page offers
// no Build tab and no Start build button, and a build started since the page
// loaded is recognised as one. And retrying a failed build (retryBuild).
//
//   node controlplane/internal/api/app/composer_test.mjs controlplane/internal/api/app/app.js

import fs from "node:fs";
const src = fs.readFileSync(process.argv[2], "utf8");
const start = src.indexOf("async function openConvo(id)");
const end = src.indexOf("// The conversation's live events.");
if (start < 0 || end < start) { console.log("FAIL openConvo not found"); process.exit(1); }
const fn = src.slice(start, end);

const node = () => ({ hidden: false, classList: { toggle() {} }, replaceChildren() {}, focus() { focused++; } });
let focused = 0, phone = false;
const els = {}; const $ = (id) => (els[id] ||= node());
const tabs = node();
const server = { builds: ["b1"], loads: 0 };
const ctx = {
  $, server, document: { querySelector: (q) => (q === "#composer .ctabs" ? tabs : null) },
  location: { hash: "" }, history: { replaceState() {} }, localStorage: { getItem: () => null },
  api: async (m, path) => ({ assignment: { ID: decodeURIComponent(path.split("/").pop()), Objective: "x" }, events: [] }),
  kindOf: () => ({ word: "Conversation" }), setNav() {}, crumbs() {}, firstLine: (s) => s, refreshWork: async () => {},
  renderHeader() {}, renderContext() {}, connectStream() {}, setMode() {}, applyCtx() {}, markSeen() {}, touch: () => phone,
};
const run = new Function(...Object.keys(ctx),
  "let stream = null, streamRetry = 0, current = null, state = {}, proposedHere = 0, workKey = '', docs = [], draftEl = null, buildInfo = null, depInfo = null, workTab = '', recapSince = 0, recapEl = null, recapReplies = 0, forgeSeen = null, asksEl = null, asksKey = '';\n" +
  "let buildIds = new Map();\n" +
  "const loadBuildIds = async () => { server.loads++; buildIds = new Map(server.builds.map((b) => [b, {}])); };\n" + fn +
  "\nreturn { openConvo };");
const { openConvo } = run(...Object.values(ctx));
const ok = (c, m) => { if (!c) { console.log("FAIL", m); process.exitCode = 1; } else console.log("ok  ", m); };

await openConvo("b1");
ok(tabs.hidden === true, "a build's own page hides the Build tab and Start build");
await openConvo("c1");
ok(tabs.hidden === false, "a conversation keeps them");
server.builds.push("b2"); const before = server.loads;
await openConvo("b2");
ok(server.loads === before + 1 && tabs.hidden === true, "a build started since the page loaded is recognised");
await openConvo("b1");
ok(server.loads === before + 1, "a known build needs no reload of the list");
let f0 = focused; await openConvo("c1");
ok(focused === f0 + 1, "on a computer the message box is ready to type in");
phone = true; f0 = focused; await openConvo("c1");
ok(focused === f0, "on a phone it isn't: the keyboard would cover the conversation");

// What waits for the owner is decided in the conversation, below what
// arrives after it, and isn't redrawn under an edit.
{
  const a0 = src.indexOf("function addNode(n)"), a1 = src.indexOf("async function loadAsks()");
  const mk = (cls) => ({ cls, kids: [], parentNode: null, append(...x) { for (const k of x) { k.parentNode = this; this.kids.push(k); } },
    insertBefore(x, b) { x.parentNode = this; this.kids.splice(this.kids.indexOf(b), 0, x); },
    remove() { this.parentNode.kids.splice(this.parentNode.kids.indexOf(this), 1); this.parentNode = null; } });
  const log = mk("log");
  const m = new Function("$", "el", "buildProposalCard", "stepCard", "scrollDown", src.slice(a0, a1) + "\nreturn { addNode, renderAsks };")(
    () => log, (t, c) => mk(c), (p) => mk("build " + p.id), (p) => mk("step " + p.id), () => {});
  m.addNode(mk("m1")); m.renderAsks([], [{ id: "t1", kind: "tag" }]); m.addNode(mk("m2"));
  ok(log.kids.map((k) => k.cls).join() === "m1,m2,asks" && log.kids[2].kids.some((k) => k.cls === "step t1"), "a proposed release tag is decided in the conversation, under the newest message");
  const same = log.kids[2]; m.renderAsks([], [{ id: "t1", kind: "tag" }]);
  ok(log.kids[2] === same, "the same proposals aren't redrawn");
  m.renderAsks([], []); ok(log.kids.length === 2, "decided: the card goes");
}

// Retrying a build: offered for failed and cancelled builds (not revert
// builds); the server copies the old build's spec (and keeps its thread).
const r0 = src.indexOf("const canRetry"), r1 = src.indexOf("function retryCard(b)");
if (r0 < 0 || r1 < r0) { console.log("FAIL retryBuild not found"); process.exit(1); }
const posted = [];
const retry = new Function("api", "say", "loadBuildIds", src.slice(r0, r1) + "\nreturn { canRetry, retryBuild };")(
  async (m, path, body) => { posted.push([m, path, body]); return {}; }, () => {}, async () => {});
const A = (State, ID = "build-1") => ({ ID, State });
ok(retry.canRetry(A("failed")) && retry.canRetry(A("cancelled")), "failed and cancelled builds can be retried");
ok(!retry.canRetry(A("running")) && !retry.canRetry(A("completed")) && !retry.canRetry(A("blocked")), "running, done and waiting builds can't");
ok(!retry.canRetry(A("failed", "revert-1")), "a revert build is not retried here");
const old = { ID: "build-1", State: "failed", Project: "app", ContextClass: "public", Objective: "Add X.", BudgetUSD: 5, Model: "m-1" };
const id = await retry.retryBuild(old);
const [m, path, body] = posted[0];
ok(m === "POST" && path === "/api/assignments/build-1/retry" && id !== "build-1" && id.startsWith("build-"), "retried through the old build");
ok(JSON.stringify(body) === JSON.stringify({ id }), "only the new id is sent: the server copies the rest");

// The end action is named for what it ends: a build is cancelled.
const e0 = src.indexOf("const endLabel"), e1 = src.indexOf("async function loadBuildIds");
const ends = e0 >= 0 && e1 > e0 && new Function(src.slice(e0, e1) + "\nreturn { endLabel, endConfirm };")();
ok(ends && ends.endLabel("c-1", false) === "End this conversation" && ends.endLabel("build-1", true) === "Cancel this build" &&
  ends.endLabel("revert-1", true) === "Cancel this revert build", "the end action names a build's cancel");
ok(ends && ends.endConfirm("build-1", true).startsWith("Cancel this build?") && ends.endConfirm("c-1", false).startsWith("End this conversation?"), "and asks to confirm in the same words");

// Spend shown is what was really spent: a call in progress is held at its
// reserved maximum until it settles.
const sl = src.split("\n").find((l) => l.startsWith("const settled = "));
const settled = sl && new Function(sl + "\nreturn settled;")();
ok(settled && settled(1.01, 0.48).toFixed(2) === "0.53" && settled(0.53, undefined) === 0.53 && settled(0.1, 0.2) === 0, "spend shown leaves out what is held");

// Raising the limit while the work runs: the dialog suggests about double,
// never past $100, and won't take less than now.
const o0 = src.indexOf("function openRaise(budget)"), o1 = src.indexOf("// A failed or cancelled build can be retried");
const dlg = { dataset: {}, showModal() { this.open = true; } }, fields = { "raise-dialog": dlg, "raise-note": {}, "raise-usd": { select() {} } };
const openRaise = new Function("$", "money", "current", src.slice(o0, o1) + "\nreturn openRaise;")((id) => fields[id], (x) => "$" + x.toFixed(2), { ID: "build-9" });
openRaise(7.5);
ok(dlg.open && dlg.dataset.id === "build-9" && fields["raise-usd"].value === "15" && fields["raise-usd"].min === "7.51", "raise suggests double, above now");
openRaise(80);
ok(fields["raise-usd"].value === "100", "raise never suggests past $100");
if (process.exitCode) console.log("composer_test: FAILED");

// A build whose push failed offers its work as a git bundle to download.
const k0 = src.indexOf("function bundleLink("), k1 = src.indexOf("function renderEntry(");
if (k0 < 0 || k1 < k0) { console.log("FAIL bundleLink not found"); process.exit(1); }
const mk = (tag, cls, text) => ({ tag, className: cls, textContent: text, kids: [], append(...k) { this.kids.push(...k); } });
const { bundleLink } = new Function("el", src.slice(k0, k1) + "\nreturn { bundleLink };")(mk);
const card = bundleLink("build-x1", "sha256:ab");
const link = card.kids[0];
ok(link.tag === "a" && link.href === "/api/assignments/build-x1/artifacts/sha256%3Aab" && link.download === "build-x1.bundle", "the bundle link downloads the build's artifact");
ok(card.kids[1].textContent.includes("git fetch build-x1.bundle"), "and says how to use it");

// Asking for changes: offered on a completed build whose pull request is
// open; it posts the request to the build it changes.
const q0 = src.indexOf("const canAskChanges"), q1 = src.indexOf("// A failed or cancelled build can be retried");
if (q0 < 0 || q1 < q0) { console.log("FAIL changes code not found"); process.exit(1); }
const asked = [];
const ch = new Function("api", "loadBuildIds", src.slice(q0, q1) + "\nreturn { canAskChanges, askChanges };")(
  async (m, path, body) => { asked.push([m, path, body]); return {}; }, async () => {});
ok(ch.canAskChanges({ State: "completed" }, { pr_url: "https://x/pull/1" }), "a completed build with a pull request can be changed");
ok(!ch.canAskChanges({ State: "completed" }, { pr_url: "" }) && !ch.canAskChanges({ State: "verifying" }, { pr_url: "https://x/pull/1" })
  && !ch.canAskChanges({ State: "completed" }, { pr_url: "https://x/pull/1", no_pr: true }), "not without one, not before it ends, not a no-PR build");
const cid = await ch.askChanges("build-1", "Make lint pass.", 4);
const [cm, cpath, cbody] = asked[0];
ok(cm === "POST" && cpath === "/api/assignments/build-1/changes" && cbody.id === cid && cid.startsWith("build-") && cbody.changes === "Make lint pass." && cbody.budget_usd === 4, "the request goes to the build it changes");

// Forge events (ADR-0021 §2) render as a card: the event, the PR link (https
// only), the failed checks as text.
const g0 = src.indexOf("const FORGE_EVENTS"), g1 = src.indexOf("function renderEntry(");
if (g0 < 0 || g1 < g0) { console.log("FAIL forgeCard not found"); process.exit(1); }
const mk2 = (tag, cls, text) => ({ tag, className: cls, textContent: text, kids: [], append(...k) { this.kids.push(...k); } });
const { forgeCard } = new Function("el", src.slice(g0, g1) + "\nreturn { forgeCard };")(mk2);
const fc = forgeCard({ forge: "checks_failed", pr: "https://github.com/o/r/pull/3", build: "build-1", commit: "abc", failed: [{ name: "<b>Lint</b>", conclusion: "failure" }] });
ok(fc.className.includes("bad") && fc.kids[0].kids[0].textContent === "Pull request checks failed" && fc.kids[0].kids[1].href === "https://github.com/o/r/pull/3", "a failed-checks event shows what failed and links the PR");
ok(fc.kids[1].kids[0].textContent === "<b>Lint</b> — failure", "check names stay text");
const fj = forgeCard({ forge: "merged", pr: "javascript:alert(1)", build: "b" });
ok(fj.kids[0].kids.length === 1 && !fj.className.includes("bad"), "a non-https PR link isn't linked");

// Threads (ADR-0021 §1, §4–§5): where a conversation's build is, in words;
// and a proposed next step: changes start a follow-up with the owner's text,
// an owner action is marked done.
const t0 = src.indexOf("// A next step GIDEON proposed in a conversation"), t1 = src.indexOf("function reviewCard(");
if (t0 < 0 || t1 < t0) { console.log("FAIL stepCard not found"); process.exit(1); }
const sent = [];
const mk3 = (tag, cls, text) => ({ tag, className: cls, textContent: text, kids: [], value: "", append(...k) { this.kids.push(...k); }, prepend(...k) { this.kids.unshift(...k); } });
const btns = [];
const hidden = src.slice(src.indexOf("const HIDDEN_CHARS"), src.indexOf("const hiddenCount")) + src.slice(src.indexOf("const hiddenCount"), src.indexOf("\n", src.indexOf("const hiddenCount")) + 1);
const T = new Function("el", "reviewCard", "actions", "api", "say", "when", "nsDate", "STATE_WORDS", hidden + src.slice(t0, t1) + "\nreturn { stepCard, threadStage };")(
  mk3, (k, title) => { const c = mk3("section", "rcard"); c.kind = k; c.title = title; return c; },
  (...pairs) => { btns.push(...pairs); return mk3("div", "ractions"); },
  async (m, path, body) => { sent.push([m, path, body]); return { build: "build-z" }; }, () => {}, () => "now", (x) => x, { running: "thinking" });
ok(T.threadStage({ state: "running" }).word === "thinking" && T.threadStage({ state: "completed", pr_url: "https://x/pull/1", head_verdict: "failed" }).tone === "bad"
  && T.threadStage({ state: "completed", pr_url: "https://x/pull/1", merged: true, base_verdict: "passed" }).word === "merged · checks passed", "a build's stage reads plainly");
// The build page and the Builds list use the same words (2026-12-18: a merged
// pull request still read "pull request open" there).
ok(src.includes("prStage(buildInfo)") && src.includes("prStage(b).word"), "the build page and list say where the pull request is");
const cc = T.stepCard({ id: "tp-1", kind: "changes", build: "build-1", title: "Make Lint pass", body: "Fix G602.", why: "Lint failed", created_ns: 1 });
const area = cc.kids.find((k) => k.tag === "textarea"); area.value = "Fix G602; keep behaviour.";
await btns.find(([l]) => l === "Start the changes")[1]();
ok(cc.kind === "Changes" && sent[0][1] === "/api/thread-proposals/tp-1/decide" && sent[0][2].decision === "approve" && sent[0][2].body === "Fix G602; keep behaviour.", "approving changes sends the owner's edited text");
btns.length = 0;
const oc = T.stepCard({ id: "tp-2", kind: "owner_action", title: "Pin lint", body: "version: v2.15.0", created_ns: 1 });
await btns.find(([l]) => l === "I've done it")[1]();
ok(oc.kind === "Your action" && oc.kids.some((k) => k.tag === "pre" && k.textContent === "version: v2.15.0") && sent[1][2].decision === "done", "an owner action shows the exact change and is marked done");
btns.length = 0;
const tc = T.stepCard({ id: "tp-3", kind: "tag", build: "build-1", title: "Release v1.2.0", body: "v1.2.0", commit: "f".repeat(40), created_ns: 1 });
await btns.find(([l]) => l === "Create the tag")[1]();
ok(tc.kind === "Release tag" && JSON.stringify(tc.kids).includes("Creates the tag v1.2.0 on commit ffffffffffff") && sent[2][2].decision === "approve", "a release tag card names the exact tag and commit");

// Resuming a failed conversation (2026-12-18): offered for a failed
// conversation only, never a build or scheduled work.
const z0 = src.indexOf("const canResume"), z1 = src.indexOf("// A failed or cancelled build can be retried");
const { canResume } = new Function(src.slice(z0, z1) + "\nreturn { canResume };")();
ok(canResume({ State: "cancelled", Reason: "expired: no owner action for 30 days", Responsibility: "conversation" }, false)
  && !canResume({ State: "cancelled", Reason: "cancelled by owner", Responsibility: "conversation" }, false),
  "an expired conversation can be resumed, one the owner ended can't (ADR-0022)");
const h0 = src.indexOf("const hm = "), h1 = src.indexOf("function openMoreTime");
const { hm } = new Function(src.slice(h0, h1) + "\nreturn { hm };")();
ok(hm(540) === "9h" && hm(130) === "2h 10m" && hm(45) === "45m", "work time reads as hours and minutes");
// ADR-0023 §1: Home's groups and one-line reasons.
const hw0 = src.indexOf("function whyLine(a)"), hw1 = src.indexOf("function homeRow(a");
const firstSent = (x) => (x || "").split(". ")[0];
const home = new Function("firstSentence", src.slice(hw0, hw1) + "\nreturn { whyLine, homeGroups };")(firstSent);
{
  const as = [
    { ID: "c1", Wait: "your_turn", State: "blocked" },
    { ID: "b1", Wait: "familiar", State: "blocked", Reason: "familiar: it couldn't start: status 422. Reply here to try again." },
    { ID: "b2", Wait: "needs_you", State: "suspended", Reason: "work time: it has worked 9h" },
    { ID: "b3", Wait: "working", State: "running" },
    { ID: "b4", Wait: "done", State: "completed", UpdatedNS: 5 },
    { ID: "b5", Wait: "done", State: "completed", UpdatedNS: 50 },
    { ID: "b6", Wait: "waiting", State: "deferred" },
    { ID: "b7", Wait: "done", State: "completed", UpdatedNS: 1 }, // a PR from before the watcher
    { ID: "b8", Wait: "done", State: "completed", UpdatedNS: 1 }, // its PR merged through a follow-up
  ];
  const builds = new Map([["b4", { pr_url: "x", head_verdict: "passed", merged: false }], ["b5", { pr_url: "y", merged: true }],
    ["b7", { pr_url: "z", merged: false }], ["b8", { pr_url: "w", head_verdict: "failed", merged: false }], ["b9", { pr_url: "w", head_verdict: "passed", merged: true }]]);
  const g = home.homeGroups(as, builds, 10);
  ok(g.needs.map((a) => a.ID).join() === "b1,b2" && g.working.map((a) => a.ID).join() === "b3" && g.turn.map((a) => a.ID).join() === "c1"
    && g.waiting.map((a) => a.ID).join() === "b4,b6" && g.done.map((a) => a.ID).join() === "b5,b7,b8" && g.fresh === 1,
    "Home groups: needs you, working, waiting (a watched, unmerged PR waits; not pre-watcher or merged by a follow-up), your turn, completed newest first (new since last here counted)");
  ok(home.whyLine(as[1]).why === "Problem in Familiar: it couldn't start: status 422" && home.whyLine(as[2]).act === "give it more time"
    && home.whyLine(as[6]).why === "Waiting for room on the node", "each Home row says why it's there and what it needs");
}
ok(!src.includes('"#waiting"') && src.includes('waiting: ["Home", pageHome]'), "Waiting for you is Home's first group; old links land on Home");
ok(src.includes('$("ctx-toggle").onclick') && src.includes('$("ctx-dot").hidden = !(off && ctxNeedsYou)'), "the side column's toggle is in the header, with a dot when hidden work needs you");
// ADR-0023 §2–§3: tool steps fold, the recap's lines, one card per change.
{
  const s0 = src.indexOf("function stepsWord("), s1 = src.indexOf("// ---------- since you were last here");
  const { stepsWord } = new Function(src.slice(s0, s1) + "\nreturn { stepsWord };")();
  ok(stepsWord(["read_file", "read_file", "run_command", "run_command"]) === "2 steps: read_file, run_command", "tool steps fold into one counted row");
  const f0 = src.indexOf("const FORGE_EVENTS"), f1 = src.indexOf("function forgeCard(");
  const r0 = src.indexOf("// recapLine:"), r1 = src.indexOf("function noteForRecap(");
  const { recapLine } = new Function(src.slice(f0, f1) + src.slice(r0, r1) + "\nreturn { recapLine };")();
  ok(recapLine({ kind: "evidence", content: { forge: "released", tag: "v0.16.0" } }) === "Release published · v0.16.0"
    && recapLine({ kind: "evidence", content: { proposal: "tp-1" } }) === null && recapLine({ kind: "tool_call", content: {} }) === null
    && /stopped part-way/.test(recapLine({ kind: "evidence", content: { resume: true } })), "the recap lists what changed, from the records");
  const c0 = src.indexOf("function threadChanges("), c1 = src.indexOf("function reviewCard(");
  const STATE_WORDS = { running: "thinking", failed: "failed" };
  const { threadChanges } = new Function("firstSentence", "STATE_WORDS", src.slice(c0, c1) + "\nreturn { threadChanges };")((x) => x, STATE_WORDS);
  // The blind test's thread: a PR merged through its follow-up; a failed
  // build and its retry; the release, deployed.
  const bs = [
    { assignment: "b1", objective: "Done checkbox", state: "completed", pr_url: "https://x/1", merged: true, base_verdict: "passed" },
    { assignment: "b2", objective: "Board icon image", state: "completed", pr_url: "https://x/2", head_verdict: "failed", merged: false },
    { assignment: "b3", objective: "Go bump", state: "failed" },
    { assignment: "b4", objective: "Go bump", state: "completed", retry_of: "b3", pr_url: "https://x/3", merged: true, base_verdict: "passed" },
    { assignment: "b5", objective: "Changes", state: "completed", follows: "b2", pr_url: "https://x/2", merged: true, base_verdict: "passed" },
    { assignment: "b6", objective: "Release", state: "completed", pr_url: "https://x/4", merged: true, base_verdict: "passed" },
    { assignment: "b7", objective: "Deploy", state: "completed", pr_url: "https://g/2", merged: true },
  ];
  const ch = threadChanges(bs, new Map([["b7", new Set(["merged", "deployed"])]]));
  ok(ch.length === 5 && ch[1].builds.map((b) => b.assignment).join() === "b2,b5" && ch[1].merged.has("https://x/2")
    && ch[2].builds.map((b) => b.assignment).join() === "b3,b4" && ch[4].stage.word === "deployed · healthy" && ch.every((c) => c.stage.done),
    "one card per change: follow-ups and retries join it, merged-through-a-follow-up counts, a finished change folds");
  ok(!threadChanges([{ assignment: "x", objective: "o", state: "running" }], new Map())[0].stage.done, "work in progress stays open");
  const e0 = src.indexOf("function endedWords("), e1 = src.indexOf("// threadChanges groups");
  const { endedWords } = new Function("STATE_WORDS", src.slice(e0, e1) + "\nreturn { endedWords };")({ failed: "failed" });
  ok(endedWords("cancelled", "ended by the owner", true).word === "Ended by you" && endedWords("cancelled", "cancelled by owner", true).ok
    && endedWords("cancelled", "cancelled by owner", false).word === "Cancelled" && /Closed after 30 days/.test(endedWords("cancelled", "expired: no owner action for 30 days", true).word),
    "a conversation the owner ended reads as ended, not cancelled; a build stays cancelled");
  ok(src.includes('"/api/watched-rollouts"') && src.includes('"Deploys you merged"'), "the Deployments page lists the deploys the owner merged, which Familiar watched");
  ok(src.includes('$("rail-btn").onclick = toggleRail') && src.includes('localStorage.getItem("familiar.rail") === "on"') && src.includes('ev.key !== "["'),
    "the navigation collapses to a rail, remembered per device, with [ as its key (ADR-0023 §4)");
  ok(src.includes('$("bb-more").onclick') && src.includes('if (small()) {') && src.includes('$("bb-count").hidden = !n'),
    "small screens: a bottom bar with the Needs you count; the navigation and side column open as sheets (ADR-0023 §5)");
  const k0 = src.indexOf("function keyBytes("), k1 = src.indexOf("async function pushSub(");
  const { keyBytes } = new Function("atob", src.slice(k0, k1) + "\nreturn { keyBytes };")((x) => Buffer.from(x, "base64").toString("binary"));
  const kb = keyBytes("BAAB_-8");
  ok(kb.length === 5 && kb[0] === 4 && kb[3] === 0xff && kb[4] === 0xef, "the push key decodes from base64url (ADR-0023 §6)");
  ok(src.includes('"/api/push/subscribe"') && src.includes('userVisibleOnly: true') && src.includes('add GIDEON to your Home Screen first'),
    "notifications: turned on per device; on an iPhone, only from the Home Screen app");
  const rg0 = src.indexOf("const REL_OUT"), rg1 = src.indexOf("async function pageEntity(");
  const { relGroups } = new Function("el", src.slice(rg0, rg1) + "\nreturn { relGroups };")(() => ({}));
  const gs = relGroups("workload/shop/Deployment/web", [
    { from: "workload/shop/Deployment/web", rel: "reaches", to: "workload/db/StatefulSet/pg", status: "observed", evidence: "ciliumnetworkpolicy/shop/x port 5432/TCP" },
    { from: "service/shop/web", rel: "selects", to: "workload/shop/Deployment/web", status: "inferred" },
    { from: "workload/shop/Deployment/web", rel: "in", to: "namespace/shop", status: "observed" }]);
  ok(gs.get("May reach")[0].other === "workload/db/StatefulSet/pg" && gs.get("Gets traffic from service")[0].inferred && gs.get("In namespace").length === 1,
    "an entity's connections read from its own side, both ways (ADR-0024 §3)");
  const ol0 = src.indexOf("const HUB_DEGREE"), ol1 = src.indexOf("const svg = (tag");
  const { overviewLayers } = new Function(src.slice(ol0, ol1) + "\nreturn { overviewLayers };")();
  const ov = overviewLayers([{ id: "a" }, { id: "b" }, { id: "c" }, { id: "lonely" }], [{ from: "a", to: "b" }, { from: "b", to: "c" }, { from: "c", to: "b" }]);
  const hubEdges = ["x1", "x2", "x3", "x4", "x5", "x6", "x7", "x8"].map((x) => ({ from: x, to: "hub" }));
  const hv = overviewLayers([{ id: "hub" }, ...hubEdges.map((e) => ({ id: e.from }))], hubEdges);
  ok(hv.hubs.has("hub") && hv.layer.get("hub") === hv.shared && hv.shared > hv.layer.get("x1"), "a hub namespace takes the Shared column, out of the layering");
  ok(ov.layer.get("a") === 0 && ov.layer.get("b") >= 1 && ov.layer.get("c") >= 2 && ov.loose.map((n) => n.id).join() === "lonely",
    "the overview's columns follow who may reach whom; a cycle stops; unconnected namespaces sit apart (ADR-0024 §3)");
  ok(src.includes("if (familiar) page.append(familiarSection(familiar))") && src.includes('"Familiar project: " + f.project'),
    "an entity's page shows the Familiar project that runs it, and Familiar's recent work there (ADR-0024 §2)");
  const it0 = src.indexOf("function impactText("), it1 = src.indexOf("function touches(");
  const { impactText } = new Function(src.slice(it0, it1) + "\nreturn { impactText };")();
  const lines = impactText({ app: "shop", namespaces: ["shop"], counts: { workload: 2, pvc: 1, service: 1 }, workloads: ["shop/web", "shop/backup"], volumes: ["shop/data"], dependents: [], reaches: ["kube-system", "traefik"] });
  ok(lines[0] === "Namespace shop: 2 workloads, 1 volume, 1 service (web, backup)." && /No network policy lets anything outside it reach in\. That isn't proof/.test(lines[1]) && lines[2] === "It may reach: kube-system, traefik.",
    "a deploy card says what deploying it touches, from the inventory (ADR-0024 §4)");
  ok(src.includes('$("page-ctx").onclick') && src.includes('applyCtx(localStorage.getItem("familiar.ctx") === "off"); // pages keep'),
    "pages, not only conversations, can hide the side column, and keep the choice (owner, 2026-12-19)");
  {
    const r0 = src.indexOf("function routeEdges("), r1 = src.indexOf("const svg = (tag");
    const { routeEdges } = new Function(src.slice(r0, r1) + "\nreturn { routeEdges };")();
    // The owner's example: an app over its repo in one column; a long arrow
    // across columns whose rows are full; a backward arrow.
    const at = new Map([["app", { c: 0, r: 0 }], ["repo", { c: 0, r: 1 }], ["ing", { c: 1, r: 0 }], ["svc", { c: 2, r: 0 }], ["wl", { c: 3, r: 0 }], ["out", { c: 4, r: 0 }]]);
    const g = { W: 100, H: 40, GX: 40, GY: 10, PAD: 10, TOP: 20 };
    const res = routeEdges([{ from: "app", to: "repo" }, { from: "app", to: "wl" }, { from: "out", to: "wl" }, { from: "ing", to: "svc" }], at, 5, g);
    const byTo = Object.fromEntries(res.paths.map((p) => [p.e.from + ">" + p.e.to, p.d]));
    // Within a column: out of the right side and back, never through the box.
    ok(byTo["app>repo"].startsWith("M110 40 C140 40") && byTo["app>repo"].endsWith("110 90"), "an arrow within a column bows out to the side");
    // Across columns 1 and 2 (row 0 taken): it uses a new row below, so its
    // straight runs sit at row 1's middle, clear of the boxes.
    ok(/L250 90/.test(byTo["app>wl"]) && /L390 90/.test(byTo["app>wl"]) && res.rows === 2, "a long arrow takes a lane of its own in each column it crosses");
    ok(byTo["out>wl"].startsWith("M570 40") && byTo["out>wl"].endsWith("530 40"), "a backward arrow leaves from the left and arrives on the right");
  }
  ok(src.includes('if (standalone()) {\n    $("back-btn").hidden = false;') && src.includes("history.back()"),
    "the installed app gets a Back button; a browser tab keeps its own (owner, 2026-12-19)");
  {
    const html = fs.readFileSync(process.argv[2].replace(/app\.js$/, "index.html"), "utf8");
    ok(/id="new-budget-usd"[^>]*value="7"/.test(html), "a new conversation starts with a $7 spend limit (owner, 2026-12-20: $5 was too low for a full cycle)");
    ok(/id="raise-usd"[^>]*step="any"/.test(html), "the spend limit takes any amount above the current one, such as 10 (owner, 2026-12-20: step 0.5 from a minimum of 5.01 refused 10)");
  }
  ok(src.includes('"tile" + (go ? "" : " stat")'), "the Site page's counts aren't links, except unclassified namespaces");
  const d0 = src.indexOf("const DECIDED"), d1 = src.indexOf("function renderEntry(e)");
  const made = [];
  const elx = (tag, cls, text) => { const n = { tag, cls, text, kids: [], append(...k) { this.kids.push(...k); } }; made.push(n); return n; };
  const { decisionCard } = new Function("el", src.slice(d0, d1) + "\nreturn { decisionCard };")(elx);
  const dc = decisionCard({ proposal: "tp-1", outcome: "approved", title: "Release v0.16.0", result: "v0.16.0@438e507fc202" });
  ok(dc.kids[0].text === "You approved: Release v0.16.0" && dc.kids[1].text === "v0.16.0@438e507fc202", "a decision on a proposed step reads as one, not as JSON");
}
ok(src.includes('if (c.resume)') && src.includes('"Where the last run stopped"'), "a resume note shows as Familiar's note (ADR-0022 §4)");
ok(src.includes('s.reason.startsWith(FAULT)') && src.includes('FAULT = "familiar: "'), "work waiting for a fault in Familiar says so (ADR-0022 §3)");
ok(src.includes('"/worktime"') && src.includes('s.reason.startsWith(WORK_TIME)'), "a build out of work time offers more time");
ok(canResume({ State: "failed", Responsibility: "conversation" }, false), "a failed conversation can be resumed");
ok(!canResume({ State: "failed", Responsibility: "conversation" }, true) && !canResume({ State: "failed", Responsibility: "deps" }, false)
  && !canResume({ State: "blocked", Responsibility: "conversation" }, false), "not a build, not scheduled work, not a live conversation");
ok(src.includes('c.append(el("pre", "mono", reveal(p.body)))') && src.includes('reviewCard(changes ? "Changes" : (p.kind === "tag" ? "Release tag" : "Your action"), reveal(p.title)')
  && src.includes('el("strong", "", "Why: "), reveal(r.why)'), "GIDEON's next steps and access reasons show hidden characters as markers (red-team 2026-12-20)");
{
  const bidi = T.stepCard({ id: "tp-9", kind: "owner_action", title: "Pin\u202E lint", body: "run x\u200B", why: "y", created_ns: 1 });
  ok(bidi.title === "Pin⟦U+202E⟧ lint" && bidi.kids.some((k) => k.className === "cutnote" && /2 invisible/.test(k.textContent))
    && bidi.kids.some((k) => k.textContent === "run x⟦U+200B⟧"), "a next step's hidden characters are marked and counted");
}
ok(src.includes('rank[p.conversation_class] > rank[repo.context_class]') && src.includes('": approving releases the text below into it"'),
  "a build proposed in a higher-class conversation says approving releases its text (red-team 2026-12-20)");

// The model picker (ADR-0026): a class's current version, newer ones to try,
// an older one only where the work already uses it.
{
  const m0 = src.indexOf("function modelOptions("), m1 = src.indexOf("function fillModels(");
  const { modelOptions } = new Function(src.slice(m0, m1) + "\nreturn { modelOptions };")();
  const c = (active) => [{ class: "opus", active, versions: [{ id: "o-1", label: "Opus 1" }, { id: "o-2", label: "Opus 2" }] }];
  const t = (...a) => modelOptions(...a).map((o) => o.text).join("|");
  ok(t(c("o-1"), [], "") === "Opus 1|Opus 2 (newer, to try)", "a newer version is offered to try, after the current one");
  ok(t(c("o-2"), [], "") === "Opus 2", "an older one isn't offered to new work");
  ok(t(c("o-2"), [], "o-1") === "Opus 2|Opus 1 (earlier)", "but work that uses it still shows it");
  ok(t([], ["m-1"], "") === "m-1", "without classes, the plain list");
}
