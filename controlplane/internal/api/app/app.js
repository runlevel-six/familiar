// SPDX-License-Identifier: Apache-2.0
// The owner's front door (M1.4, ADR-0007): one conversation view over the
// control plane's owner API. Live updates come over Server-Sent Events (the
// browser resumes with Last-Event-ID). Everything from models, tools, the
// web or documents is drawn with textContent or md.js (DOM only, no markup,
// links not clickable): nothing becomes HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; };
let csrf = "", models = [], current = null, stream = null, state = {}, draftEl = null, docs = [], atBottom = true;

function say(t) { $("status").textContent = t; if (t) setTimeout(() => { if ($("status").textContent === t) $("status").textContent = ""; }, 6000); }

async function api(method, path, body) {
  const opts = { method, credentials: "same-origin", headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.headers["X-CSRF-Token"] = csrf;
    opts.body = JSON.stringify(body);
  }
  const r = await fetch(path, opts);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || ("HTTP " + r.status));
  return data;
}

const ENDED = new Set(["completed", "failed", "cancelled"]);
const STATE_WORDS = { blocked: "your turn", running: "thinking", admitted: "starting", queued: "starting", deferred: "waiting for capacity",
  suspended: "paused", awaiting_approval: "needs approval", verifying: "checking", completed: "done", failed: "failed", cancelled: "ended" };
const firstLine = (s) => (s || "").split("\n")[0].slice(0, 120);

// ---------- conversation list ----------

async function loadConvos() {
  const { assignments } = await api("GET", "/api/assignments");
  const showEnded = $("show-ended").checked;
  const ul = $("convos"); ul.replaceChildren();
  for (const a of assignments) {
    if (ENDED.has(a.State) && !showEnded && (!current || a.ID !== current.ID)) continue;
    const li = el("li");
    if (current && a.ID === current.ID) li.className = "on";
    const mark = a.Origin.startsWith("release:") ? "🔎 " : (a.Origin.startsWith("responsibility:") ? "⏱ " : "");
    li.append(el("span", "t", mark + (firstLine(a.Objective) || a.ID)));
    const s = el("span", "s", a.Project + " · ");
    const b = el("span", "badge" + (a.State === "blocked" ? " waiting" : ""), STATE_WORDS[a.State] || a.State);
    s.append(b);
    li.append(s);
    li.onclick = () => openConvo(a.ID);
    ul.append(li);
  }
}

async function loadWaiting() {
  const [{ releases }, { approvals }, { knowledge }, { endorsements }, { proposals }] = await Promise.all([
    api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending"), api("GET", "/api/knowledge?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=proposed"), api("GET", "/api/build-proposals?status=pending")]);
  const { deployments } = await api("GET", "/api/deployments?status=proposed");
  const { skills } = await api("GET", "/api/skills?status=proposed");
  const parts = [];
  if (skills.length) parts.push(skills.length + " skill" + (skills.length > 1 ? "s" : "") + " to review");
  if (deployments.length) parts.push(deployments.length + " deployment" + (deployments.length > 1 ? "s" : "") + " to approve");
  if (proposals.length) parts.push(proposals.length + " build" + (proposals.length > 1 ? "s" : "") + " to approve");
  if (releases.length) parts.push(releases.length + " research brief" + (releases.length > 1 ? "s" : "") + " to release");
  if (approvals && approvals.length) parts.push(approvals.length + " approval" + (approvals.length > 1 ? "s" : ""));
  if (knowledge.length) parts.push(knowledge.length + " note" + (knowledge.length > 1 ? "s" : "") + " to confirm");
  if (endorsements.length) parts.push(endorsements.length + " classification" + (endorsements.length > 1 ? "s" : "") + " to confirm");
  $("waiting").hidden = !parts.length;
  $("waiting").textContent = "Waiting for you: " + parts.join(", ") + " · review ›";
  $("waiting").dataset.count = String(releases.length + (approvals || []).length + knowledge.length + endorsements.length + proposals.length + deployments.length + skills.length);
}

// ---------- one conversation ----------

function scrollDown() { if (atBottom) $("log").scrollTop = $("log").scrollHeight; }

function addNode(n) { $("log").append(n); scrollDown(); }

function renderEntry(e) {
  const c = e.content || {};
  switch (e.kind) {
    case "user": {
      const m = el("div", "msg user"); m.append(el("span", "who", "You"), document.createTextNode(c.text || "")); addNode(m); break;
    }
    case "assistant": {
      if (draftEl) { draftEl.remove(); draftEl = null; }
      const m = el("div", "msg assistant"); m.append(el("span", "who", "GIDEON · " + e.class), mdRender(c.text || "")); addNode(m); break;
    }
    case "tool_call": {
      const d = el("details"); const args = c.args || {};
      const short = args.query || args.url || args.title || args.brief || "";
      d.append(el("summary", "", "▸ " + (c.tool || "tool") + (short ? ": " + String(short).slice(0, 140) : "")), el("pre", "", JSON.stringify(args, null, 2)));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "tool_result": {
      const d = el("details"); d.append(el("summary", "", "  result of " + (c.tool || "tool") + " (untrusted)"), el("pre", "", String(c.text || JSON.stringify(c)).slice(0, 20000)));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "evidence": {
      const card = el("div", "card"); card.append(el("strong", "", "Research results (released by you; public sources)"), mdRender(c.text || JSON.stringify(c))); addNode(card); break;
    }
    case "summary": {
      const d = el("details"); d.append(el("summary", "", "Earlier conversation summarized"), mdRender(c.text || ""));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "document": {
      docs.push({ title: c.title, kind: c.kind, digest: c.digest, size: c.size, class: e.class });
      const card = el("div", "card doc"); card.append(el("strong", "", "📄 " + c.title), el("span", "muted small", "  " + c.kind + " · click to read or download"));
      const d = docs[docs.length - 1]; card.onclick = () => openDoc(d);
      addNode(card); renderDocs(); break;
    }
  }
}

function renderDraft(d) {
  if (!d.text && !d.tool) { if (draftEl) { draftEl.remove(); draftEl = null; } return; }
  if (!draftEl) { draftEl = el("div", "msg assistant draft"); addNode(draftEl); }
  draftEl.replaceChildren(el("span", "who", "GIDEON · writing" + (d.tool ? " · using " + d.tool : "") + "…"), mdRender(d.text || ""));
  scrollDown();
}

function renderState(s) {
  state = s;
  current.Model = s.model;
  $("title").textContent = firstLine(current.Objective) || current.ID;
  $("facts").textContent = s.project + " · " + (s.class === "internal-private" ? "private" : s.class) + " · " + (STATE_WORDS[s.state] || s.state) +
    " · $" + s.spent_usd.toFixed(3) + " of $" + s.budget_usd.toFixed(2);
  const ended = ENDED.has(s.state);
  $("composer").hidden = ended;
  $("end-btn").hidden = ended;
  const parked = s.state === "suspended" && s.reason.startsWith("budget: ");
  $("parked").hidden = !parked;
  $("parked-reason").textContent = parked ? "Paused: " + s.reason.slice(8) + "." : "";
  $("model-pick").value = s.model || (models[0] || "");
}

async function openConvo(id) {
  if (stream) { stream.close(); stream = null; }
  const { assignment } = await api("GET", "/api/assignments/" + encodeURIComponent(id));
  current = assignment; docs = []; draftEl = null;
  location.hash = "c=" + encodeURIComponent(id);
  $("empty").hidden = true; $("bar").hidden = false; $("log").hidden = false;
  $("log").replaceChildren();
  stream = new EventSource("/api/assignments/" + encodeURIComponent(id) + "/events");
  stream.addEventListener("entry", (ev) => renderEntry(JSON.parse(ev.data)));
  stream.addEventListener("state", (ev) => { renderState(JSON.parse(ev.data)); loadConvos().catch(() => {}); });
  stream.addEventListener("draft", (ev) => renderDraft(JSON.parse(ev.data)));
  stream.onerror = () => say("reconnecting…");
  renderDocs();
  loadConvos().catch(() => {});
  if (!$("side").hidden) loadSide().catch((e) => say(e.message));
  $("text").focus();
}

// ---------- side panel ----------

function renderDocs() {
  const ul = $("docs"); ul.replaceChildren();
  if (!docs.length) { ul.append(el("li", "muted", "none in this conversation")); return; }
  for (const d of docs) {
    const li = el("li"); const b = el("button", "", "Read"); b.type = "button"; b.onclick = () => openDoc(d);
    li.append(el("span", "k", d.kind + " · " + d.class), el("span", "b", d.title), b); ul.append(li);
  }
}

async function openDoc(d) {
  const url = "/api/assignments/" + encodeURIComponent(current.ID) + "/artifacts/" + encodeURIComponent(d.digest);
  const r = await fetch(url, { credentials: "same-origin" });
  if (!r.ok) { say("could not load the document"); return; }
  const text = await r.text();
  $("doc-title").textContent = d.title;
  $("doc-meta").textContent = d.kind + " · " + d.class + " · " + text.length + " characters";
  $("doc-download").href = url;
  $("doc-body").replaceChildren(mdRender(text));
  $("doc-dialog").showModal();
}

// when: a short local time ("13 Dec 12:22"), with the full time on hover.
function when(iso) {
  const d = new Date(iso);
  return isNaN(d) ? "" : d.toLocaleString(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}
const firstSentence = (t) => { const m = (t || "").match(/^.{0,180}?[.;](\s|$)/s); return m ? m[0].trim() : (t || "").slice(0, 180) + ((t || "").length > 180 ? "…" : ""); };

// ---------- waiting for you: a wide review of everything that needs the owner ----------

const CLASS_WORDS = { "internal-private": "private: stays in private work", "internal-shareable": "shareable", public: "public" };

function reviewCard(kind, title, meta) {
  const c = el("section", "rcard"); const h = el("div", "rhead");
  h.append(el("span", "rkind", kind)); if (title) h.append(el("strong", "", title)); if (meta) h.append(el("span", "muted small", meta));
  c.append(h); return c;
}
function actions(...pairs) {
  const row = el("div", "ractions");
  for (const [label, fn, cls] of pairs) { const b = el("button", cls || "", label); b.type = "button"; b.onclick = async () => { b.disabled = true; try { await fn(); } catch (e) { say(e.message); } await refreshAll(); if ($("review-dialog").open) openReview(); }; row.append(b); }
  return row;
}

async function openReview() {
  const body = $("review-body");
  if (!$("review-dialog").open) { body.replaceChildren(el("p", "muted", "loading…")); $("review-dialog").showModal(); }
  const [{ releases }, { approvals }, { knowledge }, { endorsements }, { endorsements: accepted }, { proposals }, { repos }] = await Promise.all([
    api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending"), api("GET", "/api/knowledge?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=proposed"), api("GET", "/api/inventory/endorsements?status=accepted"),
    api("GET", "/api/build-proposals?status=pending"), api("GET", "/api/repos")]);
  const { deployments } = await api("GET", "/api/deployments?status=proposed");
  const { skills } = await api("GET", "/api/skills?status=proposed");
  body.replaceChildren();
  if (!releases.length && !(approvals || []).length && !knowledge.length && !endorsements.length && !proposals.length && !deployments.length && !skills.length) body.append(el("p", "muted", "Nothing is waiting for you."));

  if (skills.length) {
    body.append(el("h3", "", "Skills to review"));
    const ex = el("div", "rexplain");
    ex.append(el("p", "", "GIDEON noticed work that recurs and wrote down how to do it. Approved, this exact version is available to every later conversation and run in the project, without asking you each time."),
      el("p", "", "A skill is guidance, not permission: it can only narrow what a task may do (to the actions listed), never add to it. You can revoke a version at any time; work using it then stops taking new actions."));
    body.append(ex);
  }
  for (const k of skills) {
    const c = reviewCard(k.kind, k.name + " v" + k.version, k.project + " · proposed " + when(new Date(k.created_ns / 1e6).toISOString()));
    c.append(el("p", "", k.summary));
    const t = el("div", "rtext"); t.append(mdRender(k.content)); c.append(t);
    c.append(el("p", "rwhy", "May use: " + (k.capabilities.length ? k.capabilities.join(", ") : "anything its task allows (no narrowing)")));
    if (k.tests) { const d = el("details"); d.append(el("summary", "", "How to judge it"), el("p", "", k.tests)); c.append(d); }
    c.append(el("p", "muted small", "Approval covers exactly this text: " + k.digest.slice(0, 19) + "…"));
    c.append(actions(["Approve this version", () => api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/decide", { approve: true, digest: k.digest }), "primary"],
      ["Reject", () => api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/decide", { approve: false })]));
    body.append(c);
  }

  if (deployments.length) {
    body.append(el("h3", "", "Deployments to approve"));
    const ex = el("div", "rexplain");
    ex.append(el("p", "", "A change GIDEON built has passed its independent check. Approving lets Familiar merge exactly this pull request and update the running app to it: nothing more, and only if nothing has changed since you looked."),
      el("p", "", "If the app isn't healthy afterwards, Familiar puts the previous version back on its own, stops deploying to this app until you resume, and opens a pull request undoing the change for you to review."));
    body.append(ex);
  }
  for (const d of deployments) {
    const c = reviewCard("Deployment", d.repo + " → " + d.app, "verified " + when(new Date(d.created_ns / 1e6).toISOString()) + " · expires " + when(new Date(d.expires_ns / 1e6).toISOString()));
    const facts = el("ul", "dfacts");
    const pr = el("a", "", "pull request #" + d.pr_number); pr.href = d.pr_url; pr.target = "_blank"; pr.rel = "noopener";
    const li = el("li"); li.append("Merges ", pr, " into " + d.base_branch + " (now at " + d.base_head.slice(0, 7) + "), only at the checked commit " + d.head.slice(0, 7) + ".");
    facts.append(li, el("li", "", "Updates the app " + d.app + " to the merged commit (nothing is deleted)."),
      el("li", "", "Counts as done only after " + Math.round(d.observe_ns / 6e10) + " minutes healthy at that commit."));
    c.append(facts);
    const det = el("details"); det.open = d.diff.length < 4000;
    det.append(el("summary", "", "The exact change (" + d.diff.split("\n").filter((l) => /^[+-][^+-]/.test(l)).length + " lines)"), el("pre", "diff", d.diff || "(no diff available)"));
    c.append(det, el("p", "muted small", "Approval covers exactly this: " + d.fingerprint.slice(0, 19) + "…"));
    c.append(actions(["Approve and deploy", () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: true, fingerprint: d.fingerprint }), "primary"],
      ["Reject", () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: false, fingerprint: d.fingerprint })]));
    body.append(c);
  }

  if (proposals.length) {
    body.append(el("h3", "", "Builds to approve"));
    const ex = el("div", "rexplain");
    ex.append(el("p", "", "GIDEON suggests a code change it could make for you. If you approve, a builder works on it alone in a sandbox, an independent check runs the commands below on its result, and if they pass you get a pull request to review. Nothing is merged without you."),
      el("p", "", "Edit anything before approving. For a public repository the objective and success criteria appear in the public pull request, so check they hold nothing private. Rejecting is safe: nothing runs."));
    body.append(ex);
  }
  for (const p of proposals) {
    const repo = repos.find((r) => r.id === p.repo);
    const pub = repo && repo.context_class === "public";
    const c = reviewCard("Build", p.repo + (pub ? " (public)" : ""), "suggested " + when(new Date(p.created_ns / 1e6).toISOString()) + " in " + p.conversation);
    c.classList.add("bp");
    const obj = el("textarea"); obj.rows = 4; obj.value = p.objective;
    const crit = el("textarea"); crit.rows = 5; crit.value = p.criteria;
    const cmds = el("textarea", "cmds"); cmds.rows = Math.max(2, p.verify.length); cmds.value = p.verify.join("\n");
    const budget = el("input"); budget.type = "number"; budget.step = "0.5"; budget.min = "0.5"; budget.value = "3"; budget.className = "narrow";
    c.append(el("label", "", "What to change (the first sentence titles the pull request)"), obj, el("label", "", "Success criteria"), crit,
      el("label", "", "Checks the independent verifier runs, one per line, in order"), cmds);
    const lab = el("label", "rbudget", "Spend limit (USD) "); lab.append(budget);
    const acts = actions(["Approve and build", async () => {
      const out = await api("POST", "/api/build-proposals/" + p.id + "/decide", { approve: true, objective: obj.value, criteria: crit.value,
        verify: cmds.value.split("\n").map((x) => x.trim()).filter(Boolean), budget_usd: parseFloat(budget.value) });
      say("build started: " + out.build);
    }, "primary"], ["Reject", () => api("POST", "/api/build-proposals/" + p.id + "/decide", { approve: false })]);
    acts.prepend(lab); c.append(acts); body.append(c);
  }

  if (releases.length) {
    body.append(el("h3", "", "Research to release"));
    const ex = el("div", "rexplain");
    ex.append(el("p", "", "GIDEON wants to look something up on the public internet. Work on your private site can't search the web, so GIDEON wrote down what it wants to know."),
      el("p", "", "If you release it, a separate search helper sends this exact text to a public search engine and reads public web pages. Only its findings come back to GIDEON."),
      el("p", "", "Before releasing, check the text holds nothing you wouldn't type into a public search engine yourself: names, internal hostnames, private details. Rejecting is safe: GIDEON carries on without it."));
    body.append(ex);
  }
  for (const r of releases) {
    const c = reviewCard("Research request", "", "asked " + when(r.Created) + " during " + r.Origin.replace(/^assignment:/, ""));
    const brief = el("div", "rtext"); brief.append(mdRender(layoutBrief(r.Brief))); c.append(brief);
    const budget = el("input"); budget.type = "number"; budget.step = "0.05"; budget.min = "0.05"; budget.value = "0.50"; budget.className = "narrow";
    const lab = el("label", "rbudget", "Spend limit (USD) "); lab.title = "the most this lookup may spend"; lab.append(budget);
    const acts = actions(["Release", () => decideRelease(r, true, parseFloat(budget.value)), "primary"], ["Reject", () => decideRelease(r, false, 0)]);
    acts.prepend(lab); c.append(acts); body.append(c);
  }

  if ((approvals || []).length) body.append(el("h3", "", "Approvals"));
  for (const a of approvals || []) {
    const c = reviewCard("Approval", a.Assignment, "");
    c.append(el("div", "rtext", a.Summary));
    c.append(actions(["Approve", () => api("POST", "/api/approvals/" + a.ID + "/decide", { approve: true, fingerprint: a.Fingerprint }), "primary"],
      ["Reject", () => api("POST", "/api/approvals/" + a.ID + "/decide", { approve: false, fingerprint: a.Fingerprint })]));
    body.append(c);
  }

  if (knowledge.length) body.append(el("h3", "", "Notes to confirm"),
    el("p", "muted small", "Project notes GIDEON proposed. Confirmed, they're in every later conversation of the project."));
  for (const k of knowledge) {
    const c = reviewCard(k.Kind + " · " + k.Project, k.Title, "proposed " + when(k.Created) + " · " + (CLASS_WORDS[k.Class] || k.Class));
    const t = el("div", "rtext"); t.append(mdRender(k.Body)); c.append(t);
    if (k.Rationale) c.append(el("p", "rwhy", "Why: " + k.Rationale));
    c.append(actions(["Confirm", () => api("POST", "/api/knowledge/" + k.ID + "/decide", { action: "accept" }), "primary"],
      ["Reject", () => api("POST", "/api/knowledge/" + k.ID + "/decide", { action: "reject" })]));
    body.append(c);
  }

  if (endorsements.length) {
    body.append(el("h3", "", "Classifications to confirm"));
    const confirmed = {}; for (const x of accepted) confirmed[x.subject + "\u0000" + x.key] = x.value;
    const factsOf = (subject) => ({ criticality: confirmed[subject + "\u0000criticality"], management: confirmed[subject + "\u0000management"],
      protected: confirmed[subject + "\u0000protected"] });
    const before = (x) => outcome(factsOf(x.subject)), after = (x) => outcome({ ...factsOf(x.subject), [x.key]: x.value });
    const changes = (x) => before(x) !== after(x);
    const nChange = endorsements.filter(changes).length, nSame = endorsements.length - nChange;
    const ex = el("div", "rexplain");
    ex.append(el("p", "", "GIDEON suggests how carefully the weekly right-sizing review should treat each namespace. A classification only changes how the review flags its proposals: it applies nothing and grants GIDEON nothing."));
    const scale = el("ul", "rscale");
    scale.append(el("li", "", "Criticality, how much harm a mistake there would do: low, medium, high, protected, or excluded (never touch)."),
      el("li", "", "Management, who looks after it: managed (Familiar may propose changes), observe-only (watch and report), or unmanaged (leave alone)."));
    ex.append(scale);
    ex.append(el("p", "rsummary", nChange
      ? nChange + " of these " + endorsements.length + " would change what the review does (marked below); " + (nSame ? nSame + " would only record your judgement." : "")
      : "None of these " + endorsements.length + " would change what the review does today: anything not yet classified is already flagged for your individual review, which is what they suggest."));
    if (nSame) ex.append(el("p", "", "Recording your judgement still matters later: when you decide what GIDEON may change with less review, these classifications are where that line is drawn. There's no rush: they can wait, and confirming one value closes the other suggestions for the same setting."));
    body.append(ex);
    const bySubject = new Map();
    for (const x of [...endorsements].sort((a, b) => a.subject.localeCompare(b.subject) || a.key.localeCompare(b.key) || b.created.localeCompare(a.created))) {
      if (!bySubject.has(x.subject)) bySubject.set(x.subject, []); bySubject.get(x.subject).push(x);
    }
    const order = [...bySubject].sort((a, b) => Number(b[1].some(changes)) - Number(a[1].some(changes)));
    for (const [subject, xs] of order) {
      const c = el("section", "rcard ns");
      const h = el("div", "rhead"); const name = subject.replace(/^namespace\//, "");
      h.append(el("span", "rkind", subject.startsWith("namespace/") ? "namespace" : subject.split("/")[0]), el("strong", "", name));
      c.append(h);
      const facts = el("p", "rfacts muted small", "…"); c.append(facts);
      namespaceFacts(subject).then((t) => { facts.textContent = t; }).catch(() => { facts.textContent = ""; });
      for (const x of xs) {
        const now = confirmed[subject + "\u0000" + x.key];
        const row = el("div", "prop");
        const left = el("div", "pleft");
        left.append(el("div", "pkv", SETTING_WORDS[x.key] || x.key), el("div", "pval", x.value),
          el("div", changes(x) ? "pbadge change" : "pbadge same", changes(x) ? "Changes the review" : "No change today"),
          el("div", "muted small", "suggested " + when(x.created)));
        const mid = el("div", "pmid");
        mid.append(el("p", "psuggest", "Suggestion: set " + name + "'s " + (SETTING_WORDS[x.key] || x.key).toLowerCase() + " to " + x.value +
          (now ? " (now " + now + ")." : " (not set today).")));
        mid.append(el("div", "plabel", "Why GIDEON suggests it"), el("p", "pwhy", x.rationale));
        mid.append(el("div", "plabel", "What confirming changes"), el("p", "peffect", effectText(before(x), after(x))));
        if (x.assignment) { const link = el("a", "plink", "Open the review run that suggested it"); link.href = "#c=" + encodeURIComponent(x.assignment);
          link.onclick = (ev) => { ev.preventDefault(); $("review-dialog").close(); openConvo(x.assignment); }; mid.append(link); }
        const right = actions(["Confirm", () => api("POST", "/api/inventory/endorsements/" + x.id + "/decide", { accept: true }), "primary"],
          ["Reject", () => api("POST", "/api/inventory/endorsements/" + x.id + "/decide", { accept: false })]);
        right.classList.add("pright");
        row.append(left, mid, right); c.append(row);
      }
      body.append(c);
    }
  }
}

// What a namespace's classifications do in the right-sizing review, all
// settings together (as the control plane's criticality() combines them):
// excluded or unmanaged → never proposed; high, protected, observe-only,
// protected=true or no criticality yet → each change flagged for review;
// otherwise proposed normally.
function outcome(f) {
  if (f.criticality === "excluded" || f.management === "unmanaged") return "never";
  if (f.protected === "true" || f.management === "observe-only" || !f.criticality || f.criticality === "high" || f.criticality === "protected") return "flagged";
  return "routine";
}
const SETTING_WORDS = { criticality: "Criticality", management: "Management", protected: "Protected" };
const EFFECT_WORDS = {
  routine: "the review proposes changes here normally (each still needs your approval)",
  flagged: "every change the review proposes here is flagged for your individual review",
  never: "the review never proposes changes here",
};
function effectText(from, to) {
  if (from === to) return "No change today: " + EFFECT_WORDS[to] + " already. Confirming records your judgement.";
  return "If confirmed, " + EFFECT_WORDS[to] + ". Today " + EFFECT_WORDS[from] + ".";
}

// What the inventory observed in a namespace, so a suggestion can be judged
// against the facts.
async function namespaceFacts(subject) {
  if (!subject.startsWith("namespace/")) return "";
  const ns = subject.slice("namespace/".length);
  const [{ entities }, rels] = await Promise.all([api("GET", "/api/inventory?kind=workload&namespace=" + encodeURIComponent(ns)),
    api("GET", "/api/inventory/relations?id=" + encodeURIComponent(subject)).catch(() => ({ relations: [] }))]);
  const live = entities.filter((e) => !e.stale);
  const names = live.map((e) => e.name + (e.attrs && e.attrs.workload_kind === "StaticPod" ? " (static pod)" : ""));
  const apps = (rels.relations || []).filter((r) => r.rel === "deploys" && r.to === subject && r.from.startsWith("argoapp/")).map((r) => r.from.split("/").pop());
  let t = live.length ? live.length + " workload" + (live.length > 1 ? "s" : "") + ": " + names.slice(0, 8).join(", ") + (names.length > 8 ? ", …" : "") : "no workloads observed";
  t += apps.length ? " · deployed by Argo CD app " + apps.join(", ") : " · no Argo CD app deploys it";
  return "In the inventory: " + t + ".";
}

async function loadSide() {
  // What waits for the owner is reviewed in its own wide view; the panel
  // only says how much and opens it.
  const n = $("waiting").dataset.count || "0";
  $("review-open").textContent = n === "0" ? "Nothing waiting" : "Review " + n + " waiting ›";
  $("review-open").disabled = n === "0";
  await loadResponsibilities();
  const sl = $("skills"); sl.replaceChildren();
  const { skills } = await api("GET", "/api/skills?status=approved");
  if (!skills.length) sl.append(el("li", "muted", "none yet: GIDEON proposes them, you approve each version"));
  for (const k of skills) {
    const li = el("li");
    li.append(el("span", "k", k.kind + " · " + k.project + " · v" + k.version), el("strong", "", k.name), el("span", "b", k.summary));
    const b = el("button", "", "Revoke"); b.type = "button";
    b.onclick = async () => { if (!confirm("Revoke " + k.name + " v" + k.version + "? Work using it stops taking new actions.")) return;
      try { await api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/revoke", {}); } catch (e) { say(e.message); } refreshAll(); };
    li.append(b); sl.append(li);
  }
  const nl = $("notes"); nl.replaceChildren();
  if (!current) { nl.append(el("li", "muted", "open a conversation")); return; }
  const { knowledge } = await api("GET", "/api/knowledge?project=" + encodeURIComponent(current.Project));
  const live = knowledge.filter((k) => k.Status === "proposed" || k.Status === "accepted");
  if (!live.length) nl.append(el("li", "muted", "none yet"));
  for (const k of live) {
    const by = k.Source.startsWith("owner:") ? "you" : (k.Source.startsWith("import:") ? "site profile" : "GIDEON");
    const li = el("li");
    li.append(el("span", "k", k.Kind + " · " + (k.Status === "proposed" ? "to confirm" : "confirmed") + " · " + by + " · " + k.Class + (k.Supersedes ? " · replaces an earlier note" : "")),
      el("strong", "", k.Title), el("span", "b", k.Body + (k.Rationale ? "\nWhy: " + k.Rationale : "")));
    const acts = k.Status === "proposed" ? [["Confirm", "accept"], ["Reject", "reject"]] : (k.Source.startsWith("import:") ? [] : [["Retract", "retract"]]);
    for (const [label, action] of acts) {
      const b = el("button", "", label); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/knowledge/" + k.ID + "/decide", { action }); } catch (e) { say(e.message); } refreshAll(); };
      li.append(b);
    }
    nl.append(li);
  }
}

// Responsibilities come from the policy (owner-reviewed); here they are
// shown with their recent runs, and the owner may start one now.
async function loadResponsibilities() {
  const { responsibilities } = await api("GET", "/api/responsibilities");
  const ul = $("resps"); ul.replaceChildren();
  if (!responsibilities.length) ul.append(el("li", "muted", "none (responsibilities are defined in the policy)"));
  for (const r of responsibilities) {
    const li = el("li");
    const when = r.suspended ? "suspended" : "every " + r.every + (r.offset ? " at +" + r.offset : "") + " · next " + new Date(r.next_run).toLocaleString();
    li.append(el("span", "k", r.id + " · " + r.project + " · " + r.context_class + " · " + when + " · $" + r.budget_usd), el("span", "b", firstLine(r.objective)));
    for (const run of r.runs) {
      const a = el("button", "quiet", new Date(run.created).toLocaleString() + " · " + (STATE_WORDS[run.state] || run.state) + " · $" + run.spent_usd.toFixed(2));
      a.type = "button"; a.onclick = () => openConvo(run.id);
      li.append(a);
    }
    if (!r.suspended) {
      const b = el("button", "", "Run now"); b.type = "button";
      b.onclick = async () => {
        try { const { id } = await api("POST", "/api/responsibilities/" + encodeURIComponent(r.id) + "/run", {}); say("started " + id); } catch (e) { say(e.message); }
        refreshAll();
      };
      li.append(b);
    }
    ul.append(li);
  }
}

// ---------- site (M2.2–M2.4): what Familiar observed, and what it proposes ----------

const mib = (b) => (b == null ? "–" : Math.round(b / 1048576) + " Mi");

async function openSite() {
  const body = $("site-body"); body.replaceChildren(el("p", "muted", "loading…"));
  $("site-dialog").showModal();
  try {
    const [{ collections }, { days }, rep, drift] = await Promise.all([api("GET", "/api/inventory/collections"),
      api("GET", "/api/resources/collections"), api("GET", "/api/resources/rightsizing?action=increase,decrease"), api("GET", "/api/inventory/drift")]);
    body.replaceChildren();
    const c = collections[0];
    body.append(el("h3", "", "Inventory"), el("p", "", c ? (c.entities + " entities, " + c.relations + " relations, " + c.unknown.length +
      " unknown · " + (c.complete ? "complete" : "partial: " + c.kinds.length + " kinds read") + " · " + new Date(c.started).toLocaleString() +
      " · " + c.source) : "no collection yet (scripts/v3-inventory-collect.py)"));
    body.append(el("p", "", "Classifications: " + drift.unclassified_namespaces.length + " namespaces unclassified" +
      (drift.unclassified_namespaces.length ? " (" + drift.unclassified_namespaces.slice(0, 12).join(", ") + (drift.unclassified_namespaces.length > 12 ? ", …" : "") + ")" : "") +
      " · " + drift.endorsed_but_missing.length + " endorsed but missing · " + drift.endorsed_but_stale.length + " endorsed but stale"));
    const complete = days.filter((d) => d.status === "complete" && d.kind === "workload").length;
    body.append(el("h3", "", "Resource history"), el("p", "", complete + " days collected" + (days.length ? " · newest " + days[0].day : "")));
    body.append(el("h3", "", "Right-sizing (" + rep.from + " to " + rep.to + ")"),
      el("p", "", Object.entries(rep.summary.actions || {}).map(([k, v]) => v + " " + k).join(", ") + " · requests freed " +
        mib(rep.summary.requests_freed_bytes) + ", added " + mib(rep.summary.requests_added_bytes) + " · " + rep.summary.note),
      el("p", "", "Physical: " + (rep.summary.physical_check || "no cluster aggregates yet")));
    if (rep.proposals.length) {
      const t = el("table"); const head = el("tr");
      for (const h of ["workload", "container", "action", "request now", "next step", "target", "p99 / max", "coverage", "why"]) head.append(el("th", "", h));
      t.append(head);
      for (const p of rep.proposals) {
        const tr = el("tr");
        tr.append(el("td", "", p.workload.replace(/^workload\//, "")), el("td", "", p.container), el("td", "", p.action + (p.owner_review ? " (review)" : "")),
          el("td", "n", mib(p.current_bytes)), el("td", "n", mib(p.proposed_bytes)), el("td", "n", mib(p.target_bytes)),
          el("td", "n", mib(p.stats.p99) + " / " + mib(p.stats.max)), el("td", "n", Math.round(p.stats.coverage * 100) + "%"), el("td", "", p.reasons.join("; ")));
        t.append(tr);
      }
      body.append(t);
    }
    const pt = await api("GET", "/api/resources/patches");
    body.append(el("h3", "", "Patches (" + pt.patches.length + ", rendered from the report; nothing applies them)"));
    for (const p of pt.patches) {
      const d = el("details"); const s = el("summary", "", p.workload.replace(/^workload\//, "") + " · " + p.container + ": " +
        (p.current || "unset") + " → " + p.request + (p.app ? " · app " + p.app : ""));
      d.append(s);
      for (const n of p.notes || []) d.append(el("p", "muted", n));
      d.append(el("pre", "", p.yaml));
      body.append(d);
    }
    if (pt.skipped.length) body.append(el("p", "muted", "Not rendered: " + pt.skipped.join("; ")));
  } catch (e) { body.replaceChildren(el("p", "", e.message)); }
}

// ---------- builds (M3): code changes, verified, as pull requests ----------

const BUILD_WORDS = { queued: ["starting", ""], admitted: ["starting", ""], deferred: ["waiting for capacity", ""], running: ["building", ""],
  verifying: ["being checked", ""], blocked: ["needs you", "you"], suspended: ["paused: budget", "you"], completed: ["done", "ok"], failed: ["failed", "bad"],
  cancelled: ["cancelled", ""] };

// Why a build stopped, in words for whoever reads the list.
function buildReason(b) {
  const r = b.reason || "";
  if (r === "worker: needs_owner" || r.startsWith("builder finished without")) return "GIDEON stopped without a change to check: open it to read why";
  if (r.startsWith("worker: cannot_complete")) return "GIDEON couldn't continue" + (r.match(/\((.+)\)/) ? " (" + r.match(/\((.+)\)/)[1] + ")" : "") + ": open it for details";
  if (r.startsWith("verification failed; corrections exhausted")) return "the check still failed after every correction: open it for the output";
  if (r.startsWith("budget")) return "the spend limit was reached: open it to raise the limit";
  if (r.startsWith("deadline")) return "it ran out of time";
  return r;
}

async function openBuilds() {
  const body = $("builds-body"); body.replaceChildren(el("p", "muted", "loading…"));
  if (!$("builds-dialog").open) $("builds-dialog").showModal();
  try {
    const [{ builds }, { repos }] = await Promise.all([api("GET", "/api/builds"), api("GET", "/api/repos")]);
    body.replaceChildren();
    const d = el("details"); d.open = !builds.length;
    d.append(el("summary", "", "Start a build"));
    if (!repos.length) d.append(el("p", "muted", "No repositories are set up for builds (they're listed in the policy)."));
    else {
      const f = el("form", "bform");
      const repo = el("select"); for (const r of repos) repo.append(el("option", "", r.id));
      const obj = el("textarea"); obj.rows = 4; obj.required = true; obj.placeholder = "What should change, and why. Start with one sentence that could title the pull request.";
      const crit = el("textarea"); crit.rows = 4; crit.required = true; crit.placeholder = "1. Checkable success criteria, one per line";
      const cmds = el("textarea", "cmds"); cmds.rows = 3;
      const budget = el("input"); budget.type = "number"; budget.min = "0.5"; budget.max = "100"; budget.step = "0.5"; budget.value = "3";
      const note = el("p", "muted small");
      const fill = () => { const r = repos.find((x) => x.id === repo.value); cmds.value = (r.default_verify || []).join("\n");
        note.textContent = r.upstream.replace(/^github:/, "GitHub ") + ", from " + r.default_branch + (r.context_class === "public" ? ". Public: the objective and criteria appear in the pull request." : "."); };
      repo.onchange = fill; fill();
      const go = el("button", "primary", "Start build"); go.type = "submit";
      const row = el("div", "row2"); const lb = el("label", "", "Spend limit (USD) "); lb.append(budget); row.append(lb, go);
      f.append(el("label", "", "Repository"), repo, note, el("label", "", "What to change"), obj, el("label", "", "Success criteria"), crit,
        el("label", "", "Checks the independent verifier runs, one per line, in order"), cmds, row);
      f.onsubmit = async (ev) => {
        ev.preventDefault(); go.disabled = true;
        const r = repos.find((x) => x.id === repo.value);
        const id = "build-" + Date.now().toString(36);
        try {
          await api("POST", "/api/assignments", { id, project: r.project, context_class: r.context_class, objective: obj.value, deadline_hours: 6,
            budget_usd: parseFloat(budget.value), build: { repo: r.id, criteria: crit.value, verify: cmds.value.split("\n").map((x) => x.trim()).filter(Boolean) } });
          say("build started: " + id); openBuilds();
        } catch (e) { say(e.message); go.disabled = false; }
      };
      d.append(f);
    }
    body.append(d);
    const dep = await api("GET", "/api/deployments");
    for (const x of dep.suspensions) {
      const box = el("div", "suspended");
      box.append(el("strong", "", "Deployments paused" + (x.scope === "*" ? " everywhere" : " for " + x.scope) + ": "), x.reason + " ");
      const b = el("button", "", "Resume"); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/deploy-suspensions/" + encodeURIComponent(x.scope) + "/resume", {}); say("resumed"); } catch (e) { say(e.message); } openBuilds(); };
      box.append(b); body.append(box);
    }
    if (dep.deployments.length) {
      const DEP_WORDS = { proposed: "waiting for you", approved: "approved", merging: "merging", syncing: "updating the app", observing: "watching health",
        succeeded: "deployed", rolling_back: "rolling back", rolled_back: "rolled back", failed: "failed", rejected: "rejected", expired: "expired" };
      const t = el("table"); const head = el("tr");
      for (const h of ["deployment", "app", "status", "detail"]) head.append(el("th", "", h));
      t.append(head);
      for (const d of dep.deployments.slice(0, 10)) {
        const tr = el("tr");
        const a = el("a", "", d.repo + " #" + d.pr_number); a.href = d.pr_url; a.target = "_blank"; a.rel = "noopener";
        const td = el("td"); td.append(a);
        const tone = d.status === "succeeded" ? "ok" : (["failed", "rolled_back"].includes(d.status) ? "bad" : (d.status === "proposed" ? "you" : ""));
        tr.append(td, el("td", "", d.app), el("td", "st " + tone, DEP_WORDS[d.status] || d.status), el("td", "muted small", d.detail));
        t.append(tr);
      }
      body.append(el("h3", "", "Deployments"), t);
    }
    const { evidence } = await api("GET", "/api/promotion-evidence");
    if (evidence.length) {
      body.append(el("h3", "", "Track record"), el("p", "muted small", "What Familiar's own records show for each deployable repository. Letting a repository deploy without asking you each time (standing authority) is your decision, made in the policy; any failure takes it back to asking."));
      const t2 = el("table"); const h2 = el("tr");
      for (const h of ["repository", "deployed", "rolled back", "failed", "refused (state moved)", "builds", "correction rounds", "last failure"]) h2.append(el("th", "", h));
      t2.append(h2);
      for (const x of evidence) {
        const tr = el("tr"); const dd = x.deployments || {};
        tr.append(el("td", "", x.repo), el("td", "n", String(dd.succeeded || 0)), el("td", "n", String(dd.rolled_back || 0)), el("td", "n", String(dd.failed || 0)),
          el("td", "n", String(x.precondition_refusals)), el("td", "n", String(x.builds)), el("td", "n", String(x.correction_rounds)),
          el("td", "", x.last_failure_ns ? when(new Date(x.last_failure_ns / 1e6).toISOString()) : "never"));
        t2.append(tr);
      }
      body.append(t2);
    }
    if (!builds.length) { body.append(el("p", "muted", "No builds yet.")); return; }
    const t = el("table"); const head = el("tr");
    for (const h of ["started", "change", "repository", "status", "result", "spent", ""]) head.append(el("th", "", h));
    t.append(head);
    for (const b of builds) {
      const tr = el("tr");
      const [word, tone] = BUILD_WORDS[b.state] || [b.state, ""];
      const st = el("td", "st " + tone, word);
      const res = el("td");
      if (b.pr_url) { const a = el("a", "", "pull request ›"); a.href = b.pr_url; a.target = "_blank"; a.rel = "noopener"; res.append(a); }
      else if (b.verification === "passed") res.append(el("span", "", b.no_pr ? "checked; no pull request asked" : "checked; opening pull request"));
      else if (b.verification === "failed") res.append(el("span", "", "check failed: GIDEON corrects it"));
      else if (b.candidate) res.append(el("span", "muted", "candidate " + b.candidate.slice(0, 7)));
      if (["blocked", "failed", "suspended"].includes(b.state) && b.reason) res.append(el("div", "muted small", buildReason(b)));
      const open = el("button", "quiet", "Open"); open.type = "button";
      open.onclick = () => { $("builds-dialog").close(); openConvo(b.assignment); };
      const ot = el("td"); ot.append(open);
      tr.append(el("td", "", when(new Date(b.created_ns / 1e6).toISOString())), el("td", "obj", firstSentence(b.objective)), el("td", "", b.repo), st, res,
        el("td", "n", "$" + b.spent_usd.toFixed(2) + " / " + b.budget_usd), ot);
      t.append(tr);
    }
    body.append(t);
  } catch (e) { body.replaceChildren(el("p", "", e.message)); }
}

async function decideRelease(r, approve, budget) {
  try {
    const body = { approve, brief_sha256: r.BriefSHA256 };
    if (approve) Object.assign(body, { budget_usd: budget, deadline_hours: 2 });
    await api("POST", "/api/releases/" + r.ID + "/decide", body);
    say(approve ? "released: the research runs and its findings come back to the conversation" : "rejected");
  } catch (e) { say(e.message); }
  refreshAll();
}

async function refreshAll() {
  try { await Promise.all([loadConvos(), loadWaiting(), $("side").hidden ? null : loadSide()]); } catch (e) { say(e.message); }
}

// ---------- actions ----------

async function send(text) {
  if (!text.trim() || !current) return;
  try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/messages", { text }); $("text").value = ""; }
  catch (e) { say(e.message); }
}

async function startConversation() {
  const text = $("new-text").value.trim(); if (!text) return;
  const cls = $("new-class").value;
  const id = "c-" + new Date().toISOString().replace(/[^0-9]/g, "").slice(0, 14);
  const shareable = cls !== "internal-private";
  try {
    await api("POST", "/api/assignments", {
      id, project: $("new-project").value, responsibility: "conversation", context_class: cls, objective: firstLine(text),
      deadline_hours: 168, budget_usd: parseFloat($("new-budget-usd").value), model: $("new-model").value,
      // The scope only narrows: each action still needs the policy's grant.
      scope: shareable ? { actions: ["model.invoke", "research.search", "research.fetch"], resources: ["model:*", "search:*", "web:*"] }
        : { actions: ["model.invoke", "inventory.read", "history.read", "ops.read"], resources: ["model:*", "inventory:*", "history:*", "tool:*"] },
    });
    await api("POST", "/api/assignments/" + id + "/messages", { text });
    $("new-text").value = "";
    await openConvo(id);
  } catch (e) { say(e.message); }
}

async function start() {
  csrf = (await api("GET", "/api/csrf")).token;
  const [{ projects }, m] = await Promise.all([api("GET", "/api/projects"), api("GET", "/api/models")]);
  models = m.models;
  for (const p of projects) $("new-project").append(el("option", "", p));
  for (const x of models) { $("new-model").append(el("option", "", x)); $("model-pick").append(el("option", "", x)); }
  $("log").addEventListener("scroll", () => { const l = $("log"); atBottom = l.scrollTop + l.clientHeight >= l.scrollHeight - 80; });
  $("new-btn").onclick = () => $("new-dialog").showModal();
  $("new-cancel").onclick = () => $("new-dialog").close();
  $("new-form").onsubmit = (ev) => { if (ev.submitter && ev.submitter.value === "start") startConversation(); };
  $("composer").onsubmit = (ev) => { ev.preventDefault(); send($("text").value); };
  $("text").addEventListener("keydown", (ev) => { if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); send($("text").value); } });
  $("side-btn").onclick = () => { $("side").hidden = !$("side").hidden; if (!$("side").hidden) loadSide().catch((e) => say(e.message)); };
  $("waiting").onclick = () => openReview().catch((e) => say(e.message));
  $("review-open").onclick = () => openReview().catch((e) => say(e.message));
  $("review-close").onclick = () => $("review-dialog").close();
  $("waiting").onkeydown = (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); $("waiting").onclick(); } };
  $("end-btn").onclick = async () => {
    if (!current || !confirm("End this conversation? Its notes and documents stay.")) return;
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/cancel", {}); } catch (e) { say(e.message); }
  };
  $("raise-btn").onclick = async () => {
    try {
      const out = await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/budget", { budget_usd: parseFloat($("new-budget").value) });
      say(out.resumed ? "budget raised; continuing" : "budget raised");
    } catch (e) { say(e.message); }
  };
  $("model-pick").onchange = async () => {
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/model", { model: $("model-pick").value }); say("the next turn uses " + $("model-pick").value); }
    catch (e) { say(e.message); }
  };
  $("show-ended").onchange = () => loadConvos();
  $("doc-close").onclick = () => $("doc-dialog").close();
  $("site-btn").onclick = () => openSite();
  $("builds-btn").onclick = () => openBuilds();
  $("builds-close").onclick = () => $("builds-dialog").close();
  $("site-close").onclick = () => $("site-dialog").close();
  $("note-form").onsubmit = async (ev) => {
    ev.preventDefault();
    if (!current) { say("open a conversation first: notes belong to its project"); return; }
    try {
      await api("POST", "/api/knowledge", { project: current.Project, class: $("note-class").value, kind: $("note-kind").value,
        title: $("note-title").value, body: $("note-body").value, rationale: $("note-why").value });
      $("note-title").value = ""; $("note-body").value = ""; $("note-why").value = ""; loadSide();
    } catch (e) { say(e.message); }
  };
  await refreshAll();
  const m2 = location.hash.match(/^#c=(.+)$/);
  if (m2) openConvo(decodeURIComponent(m2[1])).catch((e) => say(e.message));
  setInterval(refreshAll, 10000);
}
start().catch((e) => say(e.message));
