// SPDX-License-Identifier: Apache-2.0
// The owner's front door (M1.4, ADR-0007): a workspace over the control
// plane's owner API. Navigation on the left, the work in the middle (a
// conversation with its build or deployment panel, or a page), and the work's
// context on the right. Live updates come over Server-Sent Events (the browser
// resumes with Last-Event-ID). Everything from models, tools, the web,
// forges or documents is drawn with textContent or md.js (DOM only, no
// markup, links not clickable): nothing becomes HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; };
const SVGNS = "http://www.w3.org/2000/svg";

// ---------- icons (paths only, drawn with the DOM) ----------

const ICONS = {
  home: ["M3 11l9-8 9 8", "M5 9.5V20h5v-6h4v6h5V9.5"],
  chat: ["M4 5h16v11H9l-5 4z"],
  inbox: ["M4 4h16v16H4z", "M8 12l3 3 5-6"],
  search: ["M11 4a7 7 0 1 1 0 14a7 7 0 1 1 0-14z", "M16.5 16.5L21 21"],
  code: ["M8 7l-5 5 5 5", "M16 7l5 5-5 5", "M14 4l-4 16"],
  layers: ["M12 3l9 5-9 5-9-5z", "M3 13l9 5 9-5"],
  book: ["M4 4h6a3 3 0 0 1 3 3v13a2 2 0 0 0-2-2H4z", "M20 4h-5a2 2 0 0 0-2 2", "M20 4v14h-7"],
  clock: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M12 7v5l3 2"],
  server: ["M4 4h16v6H4z", "M4 14h16v6H4z", "M8 7h.01", "M8 17h.01"],
  folder: ["M3 6h6l2 2h10v11H3z"],
  chev: ["M7 10l5 5 5-5"],
  plus: ["M12 5v14", "M5 12h14"],
  star: ["M12 3l2.7 5.6 6.1.9-4.4 4.3 1 6.1L12 17l-5.4 2.9 1-6.1-4.4-4.3 6.1-.9z"],
  link: ["M10 14a4.5 4.5 0 0 0 6.4 0l3-3a4.5 4.5 0 0 0-6.4-6.4l-1 1", "M14 10a4.5 4.5 0 0 0-6.4 0l-3 3a4.5 4.5 0 0 0 6.4 6.4l1-1"],
  dots: ["M5 12h.01", "M12 12h.01", "M19 12h.01"],
  panel: ["M4 4h16v16H4z", "M15 4v16"],
  rail: ["M4 4h16v16H4z", "M9 4v16", "M14 10l-2 2 2 2"],
  back: ["M15 18l-6-6 6-6"],
  x: ["M6 6l12 12", "M18 6L6 18"],
  play: ["M7 4l13 8-13 8z"],
  cube: ["M12 3l8 4.5v9L12 21l-8-4.5v-9z", "M12 12l8-4.5", "M12 12v9", "M12 12L4 7.5"],
  send: ["M4 12l16-8-6 16-3-7z", "M11 13l9-9"],
  check: ["M5 12l5 5 9-10"],
  checkc: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M8 12l3 3 5-6"],
  xc: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M9 9l6 6", "M15 9l-6 6"],
  ring: ["M12 4a8 8 0 1 1 0 16a8 8 0 1 1 0-16z"],
  half: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M12 8v4l2.5 1.5"],
  shield: ["M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z"],
  alert: ["M12 3l10 18H2z", "M12 10v5", "M12 18v.01"],
  shieldc: ["M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z", "M8.5 12l2.5 2.5 4.5-5"],
  branch: ["M6 3v12", "M6 21a2 2 0 1 0 0-4a2 2 0 1 0 0 4z", "M18 9a2 2 0 1 0 0-4a2 2 0 1 0 0 4z", "M18 9c0 5-6 4-11.2 8.4"],
  copy: ["M9 9h11v11H9z", "M5 15H4V4h11v1"],
  undo: ["M9 14L4 9l5-5", "M4 9h10.5a5.5 5.5 0 0 1 0 11H11"],
  pulse: ["M3 12h4l3-7 4 14 3-7h4"],
  coin: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M14.5 9H11a1.5 1.5 0 0 0 0 3h2a1.5 1.5 0 0 1 0 3H9.5", "M12 7v2", "M12 15v2"],
  wrench: ["M14.5 5.5a4 4 0 0 0 4.9 5L12 18a2.1 2.1 0 0 1-3-3l7.5-7.4", "M14.5 5.5L17 3l1 3 3 1-2.5 2.5"],
  file: ["M6 3h9l4 4v14H6z", "M14 3v5h5"],
  flask: ["M9 3h6", "M10 3v6l-5 9a2 2 0 0 0 1.7 3h10.6a2 2 0 0 0 1.7-3l-5-9V3"],
  pin: ["M12 21s7-6.2 7-11a7 7 0 1 0-14 0c0 4.8 7 11 7 11z", "M12 8a2 2 0 1 1 0 4a2 2 0 1 1 0-4z"],
  target: ["M12 3a9 9 0 1 1 0 18a9 9 0 1 1 0-18z", "M12 8a4 4 0 1 1 0 8a4 4 0 1 1 0-8z"],
  ext: ["M14 4h6v6", "M20 4l-9 9", "M18 14v6H4V6h6"],
  bell: ["M6 16V11a6 6 0 0 1 12 0v5l2 2H4z", "M10 20a2 2 0 0 0 4 0"],
  person: ["M12 4a4 4 0 1 1 0 8a4 4 0 1 1 0-8z", "M4 20c1.5-4 5-5 8-5s6.5 1 8 5"],
};

function icon(name, cls) {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("class", "ic" + (cls ? " " + cls : ""));
  s.setAttribute("aria-hidden", "true");
  for (const d of ICONS[name] || []) { const p = document.createElementNS(SVGNS, "path"); p.setAttribute("d", d); s.append(p); }
  return s;
}

// The GIDEON mark: a hexagon with a hexagonal core.
function logo() {
  const s = document.createElementNS(SVGNS, "svg");
  s.setAttribute("viewBox", "0 0 32 32"); s.setAttribute("aria-hidden", "true");
  const shapes = [["M16 1.5l12.6 7.25v14.5L16 30.5 3.4 23.25V8.75z", "#2dd4bf"], ["M16 7.5l7.4 4.25v8.5L16 24.5l-7.4-4.25v-8.5z", "#0a1016"],
    ["M16 11.6l3.8 2.2v4.4L16 20.4l-3.8-2.2v-4.4z", "#5eead4"], ["M16 1.5v6M28.6 8.75l-5.2 3M3.4 8.75l5.2 3M16 30.5v-6M28.6 23.25l-5.2-3M3.4 23.25l5.2-3", null]];
  for (const [d, fill] of shapes) {
    const p = document.createElementNS(SVGNS, "path"); p.setAttribute("d", d);
    if (fill) p.setAttribute("fill", fill); else { p.setAttribute("stroke", "#0a1016"); p.setAttribute("stroke-width", "1.6"); p.setAttribute("fill", "none"); }
    s.append(p);
  }
  return s;
}

function hydrateIcons(root) {
  for (const n of root.querySelectorAll("[data-icon]")) { n.replaceWith(icon(n.dataset.icon)); }
  for (const n of root.querySelectorAll("[data-logo]")) { n.replaceChildren(logo()); }
}

const ibtn = (name, title, fn) => { const b = el("button", "icon"); b.type = "button"; b.title = title; b.setAttribute("aria-label", title); b.append(icon(name, "s")); b.onclick = fn; return b; };
const pill = (text, tone) => el("span", "pill " + (tone || ""), text);

// ---------- state ----------

let proposedHere = 0;
let csrf = "", models = [], modelClasses = [], projects = [], repos = [], current = null, buildInfo = null, depInfo = null, stream = null, state = {}, draftEl = null,
  docs = [], atBottom = true, health = null, waiting = { count: 0, parts: [] }, buildIds = new Map(), workTab = "", composeMode = "discuss",
  project = localStorage.getItem("familiar.project") || "", stars = new Set(JSON.parse(localStorage.getItem("familiar.stars") || "[]"));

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
const BUILD_WORDS = { queued: "starting", admitted: "starting", deferred: "waiting for capacity", running: "building", verifying: "being checked",
  blocked: "needs you", suspended: "paused: budget", completed: "done", failed: "failed", cancelled: "cancelled" };
const DEP_WORDS = { proposed: "waiting for you", approved: "approved", merging: "merging", syncing: "updating the app", observing: "watching health",
  succeeded: "deployed", rolling_back: "rolling back", rolled_back: "rolled back", failed: "failed", rejected: "rejected", expired: "expired" };
const CLASS_WORDS = { "internal-private": "private: stays in private work", "internal-shareable": "shareable", public: "public" };
const CLASS_SHORT = { "internal-private": "Private", "internal-shareable": "Shareable", public: "Public" };
const firstLine = (s) => clip((s || "").split("\n")[0], 120);
const firstSentence = (t) => { const m = (t || "").match(/^.{0,180}?[.;](\s|$)/s); return m ? m[0].trim() : (t || "").slice(0, 180) + ((t || "").length > 180 ? "…" : ""); };
const nsDate = (ns) => new Date(ns / 1e6);
function when(d) {
  const x = d instanceof Date ? d : new Date(d);
  return isNaN(x) ? "" : x.toLocaleString(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}
function ago(d) {
  const x = d instanceof Date ? d : new Date(d); const s = (Date.now() - x) / 1000;
  if (isNaN(s)) return "";
  if (s < 60) return "just now"; if (s < 3600) return Math.round(s / 60) + " min ago"; if (s < 86400) return Math.round(s / 3600) + " h ago";
  return when(x);
}
// clip cuts at a word boundary, so a shortened line never ends mid-word.
function clip(t, n) {
  t = t || ""; if (t.length <= n) return t;
  const cut = t.slice(0, n); const sp = cut.lastIndexOf(" ");
  return (sp > n * 0.6 ? cut.slice(0, sp) : cut).replace(/[\s,;:(]+$/, "") + "…";
}
const EVERY_WORDS = { "24h": "daily", "168h": "weekly", "1h": "hourly" };
// cadence says when a responsibility runs: on a schedule, on alerts, or not at all.
function cadence(r) {
  if (r.suspended) return "suspended";
  if (r.on_alert) return "when a " + (r.on_alert.severities || []).join(" or ") + " alert fires";
  return (EVERY_WORDS[r.every] || "every " + r.every) + (r.next_run ? " · next " + when(r.next_run) : "");
}
// headRow builds a table header; the named columns are numeric and align right like their cells.
function headRow(names, numeric) {
  const tr = el("tr"); for (const h of names) tr.append(el("th", (numeric || []).includes(h) ? "n" : "", h)); return tr;
}
const money = (x) => "$" + (x || 0).toFixed((x || 0) < 1 ? 3 : 2);
// What has really been spent: the server's figure counts a call in progress
// at its reserved maximum until the call ends (held_usd / HeldUSD).
const settled = (spent, held) => Math.max(0, (spent || 0) - (held || 0));
const inProject = (p) => !project || p === project;
// The site scope: general conversations, and notes every project sees.
const SITE = "_site";
const pname = (p) => p === SITE ? "General" : p;
const popt = (p, text) => { const o = el("option", "", text || pname(p)); o.value = p; return o; };

// What kind of work an assignment is, for its icon and words.
function kindOf(a) {
  if (buildIds.has(a.ID)) return { word: a.ID.startsWith("revert-") ? "Revert build" : "Build", icon: "code" };
  if (a.Origin.startsWith("release:")) return { word: "Research", icon: "search" };
  if (a.Origin.startsWith("responsibility:alert")) return { word: "Alert check", icon: "bell" };
  if (a.Origin.startsWith("responsibility:")) return { word: "Scheduled run", icon: "clock" };
  return { word: "Conversation", icon: "chat" };
}
function tone(stateName) {
  if (stateName === "blocked" || stateName === "suspended" || stateName === "awaiting_approval") return "";
  if (stateName === "completed") return "ok";
  if (stateName === "failed") return "bad";
  if (stateName === "cancelled") return "idle";
  return "";
}

// ---------- navigation, project, routing ----------

function setNav(route) {
  for (const a of document.querySelectorAll(".navlist a, #bottombar a")) a.classList.toggle("on", a.dataset.route === route);
}
function crumbs(...parts) {
  const c = $("crumbs"); c.replaceChildren();
  parts.forEach((p, i) => { if (i) c.append(" / "); c.append(i === parts.length - 1 ? el("b", "", p) : p); });
}

function renderProjects() {
  $("project-name").textContent = project ? pname(project) : "All projects";
  const ul = $("project-list"); ul.replaceChildren();
  for (const p of ["", ...projects]) {
    const li = el("li", p === project ? "on" : "", p ? pname(p) : "All projects");
    li.prepend(icon("folder", "s"));
    li.setAttribute("role", "option");
    li.onclick = () => { project = p; localStorage.setItem("familiar.project", p); ul.hidden = true; $("project-btn").setAttribute("aria-expanded", "false"); renderProjects(); route(); };
    ul.append(li);
  }
}

function route() {
  const h = decodeURIComponent(location.hash.slice(1) || "home");
  if (h.startsWith("c=")) { openConvo(h.slice(2)).catch((e) => say(e.message)); return; }
  if (h.startsWith("e=")) { entityId = h.slice(2); showPage("entity").catch((e) => say(e.message)); return; } // ADR-0024 §3
  showPage(h.split("?")[0]).catch((e) => say(e.message));
}

// "Waiting for you" is Home's first group now (ADR-0023 §1); old links land there.
const PAGES = { home: ["Home", pageHome], conversations: ["Conversations", pageConversations], waiting: ["Home", pageHome],
  research: ["Research", pageResearch], builds: ["Builds", pageBuilds], deployments: ["Deployments", pageDeployments],
  knowledge: ["Knowledge", pageKnowledge], scheduled: ["Scheduled work", pageScheduled], site: ["Site", pageSite], entity: ["Site", pageEntity] };

let shownPage = "";
async function showPage(name, quiet) {
  if (!PAGES[name]) name = "home";
  if (quiet && shownPage === name && !current) {
    // A background refresh: draw off-screen, then swap (no flicker).
    const fresh = el("div");
    try { await PAGES[name][1](fresh); $("page").replaceChildren(...fresh.childNodes); } catch { /* keep what is shown */ }
    renderSiteContext(); return;
  }
  if (name !== "home") homeSince = null; // the next visit to Home starts a new "since"
  if (current) markSeen(current.ID);
  shownPage = name;
  if (stream) { stream.close(); stream = null; }
  if (streamTimer) { clearTimeout(streamTimer); streamTimer = null; }
  current = null; buildInfo = null; depInfo = null; workKey = "";
  $("convo").hidden = true; $("page").hidden = false;
  applyCtx(localStorage.getItem("familiar.ctx") === "off"); // pages keep the owner's choice too (2026-12-19)
  setNav(name === "entity" ? "site" : name);
  crumbs("Workspace", PAGES[name][0]);
  const page = $("page"); page.replaceChildren(el("p", "muted", "loading…"));
  renderSiteContext();
  try { await PAGES[name][1](page); } catch (e) { page.replaceChildren(el("p", "", e.message)); }
}

// ---------- shared loaders ----------

const endLabel = (id, isBuild) => !isBuild ? "End this conversation" : id.startsWith("revert-") ? "Cancel this revert build" : "Cancel this build";
const endConfirm = (id, isBuild) => isBuild ? endLabel(id, true) + "? Work it saved on its branch stays, and it can be retried." : "End this conversation? Its notes and documents stay.";

async function loadBuildIds() {
  const { builds } = await api("GET", "/api/builds");
  buildIds = new Map(builds.map((b) => [b.assignment, b]));
  return builds;
}

async function loadWaiting() {
  const [{ releases }, { approvals }, { knowledge }, { endorsements }, { proposals }, { deployments }, { skills }, { proposals: steps }] = await Promise.all([
    api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending"), api("GET", "/api/knowledge?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=proposed"), api("GET", "/api/build-proposals?status=pending"),
    api("GET", "/api/deployments?status=proposed"), api("GET", "/api/skills?status=proposed"), api("GET", "/api/thread-proposals?status=pending")]);
  const parts = [];
  const add = (n, one, many, route) => { if (n) parts.push({ n, text: n + " " + (n > 1 ? many : one), route }); };
  await loadModels().catch(() => {});
  add(modelClasses.filter((c) => c.offer).length, "new model to decide on", "new models to decide on", "waiting");
  add(deployments.length, "deployment to approve", "deployments to approve", "waiting");
  add(proposals.length, "build to approve", "builds to approve", "waiting");
  add(steps.length, "next step to decide", "next steps to decide", "waiting");
  try { const { requests } = await api("GET", "/api/access-requests?status=pending"); add(requests.length, "request to see another project", "requests to see another project", "waiting"); } catch { /* the others still count */ }
  add(skills.length, "skill to review", "skills to review", "waiting");
  add(releases.length, "research brief to release", "research briefs to release", "waiting");
  add((approvals || []).length, "approval", "approvals", "waiting");
  add(knowledge.length, "note to confirm", "notes to confirm", "waiting");
  add(endorsements.length, "classification to confirm", "classifications to confirm", "waiting");
  waiting = { count: parts.reduce((s, p) => s + p.n, 0), parts, held: 0 };
  // Work stopped for the owner counts too (ADR-0023 §1).
  try { const { assignments } = await api("GET", "/api/assignments"); waiting.held = assignments.filter((a) => a.Wait === "needs_you" || a.Wait === "familiar").length; } catch { /* the cards still count */ }
  const n = waiting.count + waiting.held;
  $("nav-waiting").hidden = !n; $("nav-waiting").textContent = String(n);
  $("bb-count").hidden = !n; $("bb-count").textContent = String(n);
}

async function loadHealth() {
  try {
    health = await api("GET", "/api/site/health");
    const card = $("status-card");
    card.classList.toggle("warn", health.state !== "normal"); card.classList.remove("off");
    $("status-title").textContent = "GIDEON online";
    $("status-sub").textContent = "Self-hosted · site " + (health.state === "normal" ? "healthy" : health.state);
  } catch {
    $("status-card").classList.add("off");
    $("status-title").textContent = "GIDEON unreachable"; $("status-sub").textContent = "retrying";
  }
}

async function refreshAll() {
  try { await Promise.all([loadWaiting(), loadHealth(), loadBuildIds()]); } catch (e) { say(e.message); }
  if (current) { await refreshWork().catch(() => {}); renderContext(); }
  else if (["home", "deployments"].includes(currentPage())) showPage(currentPage(), true);
  else renderSiteContext();
}
const currentPage = () => { const h = location.hash.slice(1) || "home"; return h.startsWith("c=") ? "" : h; };

// ---------- conversation ----------

function scrollDown() { if (atBottom) $("log").scrollTop = $("log").scrollHeight; }
// addNode adds to the conversation. Tool steps in a row fold into one
// counted row, opened on click (ADR-0023 §3).
function addNode(n) {
  const log = $("log");
  // What waits for the owner stays below everything that arrives.
  const put = (x) => { if (asksEl && asksEl.parentNode === log) log.insertBefore(x, asksEl); else log.append(x); };
  if (n.classList && n.classList.contains("activity")) {
    let g = asksEl && asksEl.parentNode === log ? asksEl.previousElementSibling : log.lastElementChild;
    if (!g || !g.classList.contains("actgroup")) {
      g = el("details", "actgroup"); g.append(el("summary", "", ""), el("div", "acts")); put(g);
    }
    g.querySelector(".acts").append(n);
    const names = [...g.querySelectorAll(".acts > .activity summary")].map((s) => s.textContent.replace(/^result of /, "").split(/[ :(]/)[0]).filter(Boolean);
    g.firstChild.textContent = stepsWord(names);
  } else put(n);
  scrollDown();
}

// ---------- waiting for you, in the conversation (owner, 2026-12-23) ----------
// The builds and next steps (a release tag, changes, an action of yours)
// GIDEON proposed here, decided here: the same cards as Home's. Redrawn only
// when what waits changes, so an edit in progress isn't lost.
let asksEl = null, asksKey = "";
function renderAsks(builds, steps) {
  const key = JSON.stringify([builds.map((p) => p.id), steps.map((p) => p.id)]);
  if (key === asksKey && asksEl && asksEl.parentNode) return;
  asksKey = key;
  if (asksEl) { asksEl.remove(); asksEl = null; }
  if (!builds.length && !steps.length) return;
  asksEl = el("section", "asks"); asksEl.id = "asks";
  asksEl.append(el("strong", "", "Waiting for you"), ...builds.map(buildProposalCard), ...steps.map(stepCard));
  $("log").append(asksEl);
  scrollDown();
}
async function loadAsks() {
  const id = current && current.ID; if (!id) return;
  const [{ proposals: builds }, { proposals: steps }] = await Promise.all([api("GET", "/api/build-proposals?status=pending"), api("GET", "/api/thread-proposals?status=pending")]);
  if (!current || current.ID !== id) return; // moved on meanwhile
  renderAsks(builds.filter((p) => p.conversation === id), steps.filter((p) => p.conversation === id));
}
function showAsks() { $("shell").classList.remove("ctxsheet"); if (asksEl) asksEl.scrollIntoView({ block: "start", behavior: "smooth" }); else location.hash = "home"; }
const asksLink = (text) => { const b = el("button", "quiet small", text); b.type = "button"; b.onclick = showAsks; return b; };

// stepsWord: "3 steps: read_file, run_command" (calls and results counted once).
function stepsWord(names) {
  const uniq = [...new Set(names)];
  const n = Math.ceil(names.length / 2);
  return Math.max(n, 1) + " step" + (n > 1 ? "s" : "") + (uniq.length ? ": " + uniq.slice(0, 4).join(", ") + (uniq.length > 4 ? ", …" : "") : "");
}

// ---------- since you were last here (ADR-0023 §2) ----------
// The owner's last visit is kept by the control plane (POST …/seen), so the
// recap is the same on every device. It is assembled from the records as the
// history streams in, not written by the model.
let recapSince = 0, recapEl = null, recapReplies = 0;
// forgeSeen: the forge events of each build in this conversation, for the
// change cards (released and deployed exist only as events).
let forgeSeen = new Map(), ctxRedraw = null;
const markSeen = (id) => api("POST", "/api/assignments/" + encodeURIComponent(id) + "/seen", {}).catch(() => {});

// recapLine: what one new entry adds to the recap (null: nothing).
function recapLine(e) {
  const c = e.content || {};
  if (e.kind !== "evidence") return null;
  if (c.forge) return (FORGE_EVENTS[c.forge] || c.forge) + (c.tag ? " · " + c.tag : "") + (c.app ? " · " + c.app : "");
  if (c.resume) return "A run stopped part-way (see \u201cWhere the last run stopped\u201d)";
  if (c.verification) return "Independent check " + (c.verification.status === "passed" ? "passed" : "failed");
  if (c.alert) return "An alert arrived";
  return null;
}

function noteForRecap(e) {
  if (!recapSince || !e.created || !current) return;
  if (Date.parse(e.created) * 1e6 <= recapSince) return;
  if (e.kind === "user") return; // the owner's own words
  const line = recapLine(e);
  if (e.kind !== "assistant" && !line) return;
  if (!recapEl) {
    recapEl = el("div", "card recap");
    recapEl.append(el("strong", "", "Since you were last here"), el("span", "muted small", " · " + when(nsDate(recapSince))), el("ul", "small"), el("p", "small replies"));
    addNode(recapEl);
    recapWaiting(recapEl, current.ID);
  }
  if (e.kind === "assistant") recapReplies++;
  else recapEl.querySelector("ul").append(el("li", "", line));
  recapEl.querySelector(".replies").textContent = recapReplies ? "GIDEON replied " + recapReplies + (recapReplies > 1 ? " times" : " time") + ", below." : "";
}

// recapWaiting adds what waits on the owner in this conversation's thread.
function recapWaiting(card, id) {
  Promise.all([api("GET", "/api/thread-proposals?status=pending"), api("GET", "/api/build-proposals?status=pending"),
    api("GET", "/api/assignments/" + encodeURIComponent(id) + "/thread"), api("GET", "/api/access-requests?status=pending&conversation=" + encodeURIComponent(id))]).then(([{ proposals: steps }, { proposals: builds }, { builds: thread }, { requests }]) => {
    const w = [...steps.filter((p) => p.conversation === id).map((p) => p.title),
      ...requests.map((r) => "May GIDEON see " + pname(r.project) + " here?"),
      ...builds.filter((p) => p.conversation === id).map((p) => "Build proposal for " + p.repo),
      ...thread.filter((b) => b.state === "suspended" || b.state === "blocked").map((b) => "Build stopped for you: " + firstSentence(b.objective).slice(0, 60))];
    if (!w.length || recapEl !== card) return;
    const p = el("p", "small"); p.append(el("strong", "", "Waiting on you: "), w.join("; ")); card.append(p);
  }).catch(() => {});
}

function msgRow(who, time, body, extra) {
  const row = el("div", "msg " + extra);
  const av = el("div", "avatar" + (who === "GIDEON" ? " g" : ""));
  if (who === "GIDEON") av.append(logo()); else av.append(icon("person", "s"));
  const b = el("div", "mbody"); const head = el("div", "mhead"); head.append(el("strong", "", who), el("span", "", time));
  const bub = el("div", "bubble"); bub.append(body);
  b.append(head, bub); row.append(av, b);
  return { row, bub, b, head };
}

// A build whose push failed keeps its work as a git bundle (one of its
// artifacts): offered for download, with how to use it.
function bundleLink(id, digest) {
  const d = el("div", "card bundle");
  const a = el("a", "", "Download the unsaved work (git bundle)");
  a.href = "/api/assignments/" + encodeURIComponent(id) + "/artifacts/" + encodeURIComponent(digest);
  a.download = id + ".bundle";
  d.append(a, el("div", "muted small", "In a clone of the repository: git fetch " + id + ".bundle 'refs/heads/*:refs/remotes/bundle/*'"));
  return d;
}

// What Familiar saw on a pull request one of this conversation's builds
// opened (ADR-0021 §2). Check names come from the repository's CI: text only.
const FORGE_EVENTS = {
  pr_opened: "Pull request opened",
  checks_failed: "Pull request checks failed",
  checks_passed: "Pull request checks passed",
  merged: "Pull request merged",
  base_checks_failed: "Checks failed after the merge",
  base_checks_passed: "Checks passed after the merge",
  closed: "Pull request closed without merging",
  released: "Release published",
  release_failed: "Release run failed",
  release_not_seen: "No release run seen for the tag",
  deployed: "Deployed, and healthy",
  deploy_unhealthy: "Deployed, but not healthy",
  deploy_not_seen: "The deploy didn't arrive",
};

function forgeCard(c) {
  const bad = /failed|unhealthy|not_seen/.test(c.forge);
  const card = el("div", "card forge" + (bad ? " bad" : ""));
  const head = el("div", "");
  head.append(el("strong", "", FORGE_EVENTS[c.forge] || c.forge));
  if (c.pr && /^https:\/\//.test(c.pr)) { const a = el("a", "small", " " + c.pr.replace(/^https:\/\//, "")); a.href = c.pr; a.target = "_blank"; a.rel = "noopener"; head.append(a); }
  card.append(head);
  if (Array.isArray(c.failed) && c.failed.length) {
    const ul = el("ul", "small");
    for (const f of c.failed.slice(0, 10)) ul.append(el("li", "", String(f.name || "check") + " — " + String(f.conclusion || "failed")));
    card.append(ul);
  }
  const meta = el("div", "muted small", (c.app ? "App " + String(c.app) + (c.health ? " (" + String(c.health) + ")" : "") + " · " : "") + (c.tag ? "Tag " + String(c.tag) + " · " : "") + "Build " + (c.build || "") + (c.commit ? " · " + String(c.commit).slice(0, 12) : ""));
  card.append(meta);
  return card;
}

// decisionCard: the owner's decision on a next step GIDEON proposed.
const DECIDED = { approved: "You approved", done: "You marked done", rejected: "You rejected", removed: "You removed" };
function decisionCard(c) {
  const card = el("div", "card forge" + (c.outcome === "rejected" ? " bad" : ""));
  card.append(el("strong", "", (DECIDED[c.outcome] || "You decided") + ": " + String(c.title || "a proposed step")));
  if (c.result) card.append(el("div", "muted small", String(c.result)));
  return card;
}

function renderEntry(e) {
  const c = e.content || {};
  const t = e.created ? when(e.created) : "";
  switch (e.kind) {
    case "user": { addNode(msgRow("You", t, document.createTextNode(c.text || ""), "user").row); break; }
    case "assistant": {
      if (draftEl) { draftEl.remove(); draftEl = null; }
      const m = msgRow("GIDEON", t + (e.class ? " · " + (CLASS_SHORT[e.class] || e.class) : ""), mdRender(c.text || ""), "assistant");
      const tools = el("div", "mtools");
      tools.append(ibtn("copy", "Copy", () => navigator.clipboard.writeText(c.text || "").then(() => say("copied"))));
      m.head.append(tools);
      if (c.bundle && current) m.b.append(bundleLink(current.ID, c.bundle));
      addNode(m.row); break;
    }
    case "tool_call": {
      const d = el("details"); const args = c.args || {};
      const short = args.query || args.url || args.title || args.brief || "";
      const s = el("summary"); s.append(icon("wrench", "s"), (c.tool || "tool") + (short ? ": " + String(short).slice(0, 140) : ""));
      d.append(s, el("pre", "", JSON.stringify(args, null, 2)));
      const l = el("div", "activity"); l.append(d); addNode(l); break;
    }
    case "tool_result": {
      const d = el("details"); const s = el("summary"); s.append(icon("file", "s"), "result of " + (c.tool || "tool") + " (untrusted)");
      d.append(s, el("pre", "", String(c.text || JSON.stringify(c)).slice(0, 20000)));
      const l = el("div", "activity"); l.append(d); addNode(l); break;
    }
    case "evidence": {
      if (c.forge) {
        if (c.build) {
          if (!forgeSeen.has(c.build)) forgeSeen.set(c.build, new Set());
          forgeSeen.get(c.build).add(c.forge);
          clearTimeout(ctxRedraw); ctxRedraw = setTimeout(() => { if (current) renderContext(); }, 400); // the change cards
        }
        addNode(forgeCard(c)); break;
      }
      // The owner's decision on a step GIDEON proposed.
      if (c.proposal) { addNode(decisionCard(c)); break; }
      // ADR-0022 §4: Familiar's note on where the last run stopped.
      if (c.resume) { const n = el("div", "card evidence resume"); n.append(el("strong", "", "Where the last run stopped"), mdRender((c.text || "").replace(/^[^\n]*\n/, ""))); addNode(n); break; }
      const card = el("div", "card evidence"); card.append(el("strong", "", "Research results (released by you; public sources)"), mdRender(c.text || JSON.stringify(c))); addNode(card); break;
    }
    case "summary": {
      const d = el("details"); d.append(el("summary", "", "Earlier conversation summarized"), mdRender(c.text || ""));
      const l = el("div", "activity"); l.append(d); addNode(l); break;
    }
    case "document": {
      docs.push({ title: c.title, kind: c.kind, digest: c.digest, size: c.size, class: e.class });
      const d = docs[docs.length - 1];
      const card = el("div", "card doc"); card.append(icon("file"), el("strong", "", c.title), el("span", "muted small", c.kind + " · click to read or download"));
      card.onclick = () => openDoc(d);
      addNode(card); renderContext(); break;
    }
  }
}

function renderDraft(d) {
  if (!d.text && !d.tool) { if (draftEl) { draftEl.remove(); draftEl = null; } return; }
  if (!draftEl) { draftEl = msgRow("GIDEON", "", el("span"), "draft").row; addNode(draftEl); }
  const m = msgRow("GIDEON", "writing" + (d.tool ? " · using " + d.tool : "") + "…", mdRender(d.text || ""), "draft");
  draftEl.replaceChildren(...m.row.childNodes);
  scrollDown();
}

function statusChip() {
  const k = kindOf(current);
  let words = STATE_WORDS[state.state || current.State] || state.state || current.State, t = tone(state.state || current.State);
  if (buildInfo) {
    words = BUILD_WORDS[current.State] || words;
    if (buildInfo.pr_url && current.State === "completed") { const p = prStage(buildInfo); words = p.word; t = p.tone === "bad" ? "bad" : p.tone === "ok" ? "ok" : t; }
  }
  if (depInfo) { words = DEP_WORDS[depInfo.status] || depInfo.status; t = depInfo.status === "succeeded" ? "ok" : (["failed", "rolled_back", "rolling_back"].includes(depInfo.status) ? "bad" : ""); }
  return el("span", "chip status " + t, (depInfo ? "Deployment" : k.word) + " · " + words);
}

function renderHeader() {
  const k = kindOf(current);
  $("cicon").replaceChildren(icon(depInfo ? "layers" : k.icon, "l"));
  $("title").textContent = firstLine(current.Objective) || current.ID;
  const chips = $("chips"); chips.replaceChildren();
  const pc = el("span", "chip"); pc.append(icon("folder", "s"), pname(current.Project)); chips.append(pc);
  if (buildInfo) { const bc = el("span", "chip mono"); bc.append(icon("branch", "s"), buildInfo.branch); chips.append(bc); }
  chips.append(statusChip());
  $("star-btn").classList.toggle("on", stars.has(current.ID));
}

function renderState(s) {
  const changed = state.state !== s.state;
  state = s;
  current.Model = s.model; current.State = s.state; current.SpentUSD = s.spent_usd; current.HeldUSD = s.held_usd; current.BudgetUSD = s.budget_usd; current.Reason = s.reason;
  const ended = ENDED.has(s.state);
  $("composer").hidden = ended;
  $("end-btn").hidden = ended;
  // A conversation that ended with an error can be resumed (2026-12-18).
  const resumable = canResume(current, buildIds.has(current.ID));
  $("resumable").hidden = !resumable;
  $("resumable-reason").textContent = !resumable ? "" : (isExpired(s)
    ? "This conversation closed after " + s.reason.slice(EXPIRED.length).replace(/^no owner action for /, "") + " without your input. Its history, builds and proposals are kept; resume it to carry on here."
    : "This conversation stopped with an error (" + (s.reason || "unknown") + "). Its history, builds and proposals are kept; resume it to carry on here.");
  const parked = s.state === "suspended" && s.reason.startsWith("budget: ");
  $("parked").hidden = !parked;
  $("parked-reason").textContent = parked ? "Paused: " + s.reason.slice(8) + "." : "";
  // ADR-0022 §2: a build that has used its work time waits for more.
  const outOfTime = s.state === "suspended" && s.reason.startsWith(WORK_TIME);
  $("parked-time").hidden = !outOfTime;
  $("parked-time-reason").textContent = outOfTime ? "Paused: " + s.reason.slice(WORK_TIME.length) : "";
  // ADR-0022 §3: waiting because of a fault in Familiar, not in the work.
  const fault = s.state === "blocked" && s.reason.startsWith(FAULT);
  $("fault").hidden = !fault;
  $("fault-reason").textContent = fault ? "Waiting because of a problem in Familiar, not in this work: " + s.reason.slice(FAULT.length) : "";
  ctxNeedsYou = parked || outOfTime || fault; applyCtx($("shell").classList.contains("noctx"));
  fillModels($("model-pick"), s.model);
  if (changed && buildInfo) refreshWork().catch(() => {});
  renderHeader(); renderContext();
}

async function openConvo(id) {
  if (stream) { stream.close(); stream = null; }
  if (current && current.ID !== id) markSeen(current.ID); // leaving it: seen until now
  streamRetry = 0;
  const [{ assignment, events }] = await Promise.all([api("GET", "/api/assignments/" + encodeURIComponent(id)), buildIds.has(id) ? null : loadBuildIds()]);
  recapSince = assignment.SeenNS || 0; recapEl = null; recapReplies = 0; forgeSeen = new Map();
  markSeen(id);
  current = assignment; current.events = events || []; state = {}; proposedHere = 0; workKey = ""; docs = []; draftEl = null; buildInfo = null; depInfo = null; workTab = "";
  if (location.hash !== "#c=" + encodeURIComponent(id)) history.replaceState(null, "", "#c=" + encodeURIComponent(id));
  $("page").hidden = true; $("convo").hidden = false; $("more-menu").hidden = true;
  applyCtx(localStorage.getItem("familiar.ctx") === "off");
  const k = kindOf(current);
  setNav(k.word.includes("Build") ? "builds" : (k.word === "Research" ? "research" : (k.word === "Conversation" ? "conversations" : "scheduled")));
  const short = firstLine(current.Objective) || id;
  crumbs("Workspace", k.word.includes("Build") ? "Builds" : (k.word === "Research" ? "Research" : "Conversations"), short.length > 64 ? short.slice(0, 62).replace(/\s+\S*$/, "") + "…" : short);
  $("log").replaceChildren(); asksEl = null; asksKey = "";
  await refreshWork();
  renderHeader(); renderContext();
  connectStream(id, 0);
  setMode("discuss");
  // A build's own page only discusses it: starting another build from there
  // read like a control for this one.
  document.querySelector("#composer .ctabs").hidden = buildIds.has(id);
  // On a phone the keyboard would cover the conversation (owner, 2026-12-23).
  if (!touch()) $("text").focus();
}

// The conversation's live events. A browser gives up on an EventSource for
// good when a reconnect gets an error response (the control plane restarting
// behind the ingress, found 2026-12-16: a sent message and its reply never
// appeared until a reload), so a closed stream is reopened here with backoff,
// resuming after the last entry shown. A timer left from another conversation
// does nothing.
let streamSeq = 0, streamRetry = 0, streamTimer = null;
function connectStream(id, after) {
  if (streamTimer) { clearTimeout(streamTimer); streamTimer = null; }
  if (stream) stream.close();
  streamSeq = after;
  const s = new EventSource("/api/assignments/" + encodeURIComponent(id) + "/events" + (after ? "?after=" + after : ""));
  stream = s;
  s.addEventListener("entry", (ev) => {
    const e = JSON.parse(ev.data);
    if (e.seq && e.seq <= streamSeq) return;
    if (e.seq) streamSeq = e.seq;
    noteForRecap(e);
    renderEntry(e);
  });
  s.addEventListener("state", (ev) => renderState(JSON.parse(ev.data)));
  s.addEventListener("draft", (ev) => renderDraft(JSON.parse(ev.data)));
  s.onopen = () => { if (streamRetry) say("reconnected"); streamRetry = 0; };
  s.onerror = () => {
    if (stream !== s) return;
    if (s.readyState !== EventSource.CLOSED) { say("reconnecting…"); return; }
    const wait = Math.min(30000, 1000 * 2 ** streamRetry++);
    say("live updates lost; retrying in " + Math.round(wait / 1000) + " s");
    streamTimer = setTimeout(() => { if (stream === s && current && current.ID === id) connectStream(id, streamSeq); }, wait);
  };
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

// ---------- the work panel: a build's review, a deployment's progress ----------

async function refreshWork() {
  if (!current) return;
  if (buildIds.has(current.ID)) {
    buildInfo = await api("GET", "/api/assignments/" + encodeURIComponent(current.ID) + "/build").catch(() => null);
    const { deployments } = await api("GET", "/api/deployments");
    depInfo = deployments.find((d) => d.build === current.ID) || null;
  }
  const key = JSON.stringify([current.State, buildInfo && [buildInfo.candidate, buildInfo.verification, buildInfo.pr_url, (buildInfo.pr_diff || "").length], depInfo && [depInfo.status, depInfo.healthy_since_ns]]);
  if (key === workKey && workTab !== "deploy") return;
  workKey = key;
  renderWork();
}
let workKey = "";

// parseDiff: a unified diff as files of lines, with new-file line numbers.
// Characters that hide or reorder text (bidirectional controls, zero-width)
// are shown as visible markers wherever a change is reviewed (red-team F-3).
const HIDDEN_CHARS = /[\u200B-\u200F\u202A-\u202E\u2060-\u2069\uFEFF]/g;
const reveal = (t) => (t || "").replace(HIDDEN_CHARS, (c) => "⟦U+" + c.codePointAt(0).toString(16).toUpperCase().padStart(4, "0") + "⟧");
const hiddenCount = (t) => ((t || "").match(HIDDEN_CHARS) || []).length;

// diffInfo reads a deployment's or build's description of its whole diff.
function diffInfo(x) {
  if (!x) return null;
  if (typeof x === "object") return x;
  try { return JSON.parse(x); } catch { return null; }
}

// diffFiles: the files of a diff, every one the forge named when it
// described the whole diff, with the lines only of those whose text was kept
// (red-team F-1: a long diff is cut; files after the cut are still listed).
function diffFiles(text, info) {
  const parsed = parseDiff(text);
  if (!info || !info.files || !info.files.length) return parsed;
  const byName = new Map(parsed.map((f) => [f.name, f]));
  const last = parsed.length ? parsed[parsed.length - 1].name : "";
  return info.files.map((f) => {
    const p = byName.get(f.name);
    return { name: f.name, add: f.add, del: f.del, lines: p ? p.lines : [], unshown: !p, partial: !!p && !!info.truncated && f.name === last };
  });
}

// cutNotice warns that only the start of a change is shown.
function cutNotice(info, files, prURL) {
  if (!info || !info.truncated) return null;
  const n = el("div", "cutnote");
  const unshown = (files || []).filter((f) => f.unshown).length;
  n.append(icon("alert", "s"), el("div", "", "This change is too large to show in full (" + Math.round((info.bytes || 0) / 1024) + " KiB). Only its start is shown here" +
    (unshown ? "; " + unshown + " changed file" + (unshown === 1 ? " is" : "s are") + " not shown at all" : "") +
    (info.files_complete === false ? ", and there may be more files than listed" : "") +
    ". Review the whole change in the pull request before you approve it."));
  if (prURL && prURL.startsWith("https://")) { const a = el("a", "", "Open the pull request ↗"); a.href = prURL; a.target = "_blank"; a.rel = "noopener"; n.append(a); }
  return n;
}

// changeSummary: "The exact change (N lines in M files)", or that it is cut.
function changeSummary(d, info) {
  const lines = (d.diff || "").split("\n").filter((l) => /^[+-][^+-]/.test(l)).length;
  if (info && info.truncated) {
    const total = (info.files || []).reduce((s, f) => s + f.add + f.del, 0);
    return "The change: only the start is shown (" + lines + " of " + (total || "?") + " changed lines; " + (info.files || []).length + " files)";
  }
  return "The exact change (" + lines + " lines)";
}

function parseDiff(text) {
  const files = []; let f = null, oldN = 0, newN = 0;
  for (const line of (text || "").split("\n")) {
    if (line.startsWith("diff --git ")) {
      const m = line.match(/ b\/(.+)$/);
      f = { name: m ? m[1] : line.slice(11), add: 0, del: 0, lines: [] }; files.push(f); continue;
    }
    if (!f) { if (line.startsWith("--- ") || line.startsWith("+++ ")) { f = { name: "(change)", add: 0, del: 0, lines: [] }; files.push(f); } else continue; }
    if (line.startsWith("+++ ")) { const m = line.match(/^\+\+\+ (?:b\/)?(.+)$/); if (m && m[1] !== "/dev/null") f.name = m[1]; continue; }
    if (line.startsWith("--- ") || line.startsWith("index ") || line.startsWith("new file") || line.startsWith("deleted file") || line.startsWith("similarity") || line.startsWith("rename ")) continue;
    if (line.startsWith("@@")) {
      const m = line.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)/); if (m) { oldN = +m[1]; newN = +m[2]; }
      f.lines.push({ t: "h", text: line }); continue;
    }
    if (line.startsWith("+")) { f.add++; f.lines.push({ t: "a", n: newN++, text: line.slice(1) }); }
    else if (line.startsWith("-")) { f.del++; f.lines.push({ t: "d", n: oldN++, text: line.slice(1) }); }
    else if (line.startsWith(" ")) { f.lines.push({ t: "c", n: newN++, text: line.slice(1) }); oldN++; }
  }
  return files.filter((x) => x.lines.length || x.add || x.del);
}

function diffView(file) {
  const v = el("div", "diffview");
  if (file.unshown) { v.append(el("p", "cutnote", "This file comes after the part of the change Familiar keeps: its lines are not shown here. Read it in the pull request.")); return v; }
  for (const l of file.lines) {
    const row = el("div", "dl " + l.t);
    if (l.t === "h") { row.append(el("span", "ln", ""), el("span", "mk", ""), el("span", "tx", l.text)); }
    else row.append(el("span", "ln", String(l.n)), el("span", "mk", l.t === "a" ? "+" : (l.t === "d" ? "−" : " ")), el("span", "tx", reveal(l.text)));
    v.append(row);
  }
  return v;
}

function verdictOf(b) {
  if (!b || !b.candidate) return { word: "Not yet", tone: "", icon: "ring", cls: "o" };
  if (b.verification === "passed") return { word: "Passed", tone: "ok", icon: "checkc", cls: "y" };
  if (b.verification === "failed") return { word: "Failed", tone: "bad", icon: "xc", cls: "n" };
  return { word: current && current.State === "verifying" ? "Checking" : "Waiting", tone: "wait", icon: "half", cls: "w" };
}

// reviewWords: how the review of the change went (ADR-0027), apart from the
// checks: tests passing doesn't mean anyone read the code.
function reviewWords(r) {
  if (!r) return { word: "Not reviewed", tone: "wait", text: "No automatic review ran on this change. Only your checks did." };
  if (r.status === "skipped") return { word: "Not needed", tone: "", text: "Not reviewed: " + (r.reason || "nothing to review") + "." };
  if (r.status !== "done") return { word: "Didn't finish", tone: "wait", text: "The automatic review didn't finish" + (r.reason ? " (" + r.reason + ")" : "") + ". Only your checks ran on this change." };
  const n = r.findings.length, high = r.findings.filter((f) => f.severity === "high").length;
  const back = r.sent_back ? " It first found " + r.sent_back + " serious problem" + (r.sent_back > 1 ? "s" : "") + " and sent the builder back to fix " + (r.sent_back > 1 ? "them." : "it.") : "";
  if (!n) return { word: "Nothing found", tone: "ok", text: "A second reader looked for bugs and security problems and found nothing to report." + back + " That isn't proof there are none." };
  return { word: n + " finding" + (n > 1 ? "s" : ""), tone: high ? "bad" : "wait", text: "A second reader looked for bugs and security problems. Decide on these before you merge." + back };
}

function reviewedCard(b) {
  const w = reviewWords(b.review);
  const c = wcard("search", "Code and security review", pill(w.word, w.tone));
  c.append(el("p", "", w.text));
  const fs = (b.review && b.review.findings) || [];
  for (const f of fs) {
    const d = el("details", "finding"); const s = el("summary");
    s.append(pill(f.severity, f.severity === "high" ? "bad" : (f.severity === "medium" ? "wait" : "")), " ", f.kind === "security" ? "Security: " : "", f.title);
    d.append(s, el("p", "small mono", reveal(f.file) + (f.line ? ":" + f.line : "")), el("p", "", f.detail)); c.append(d);
  }
  return c;
}

function checkList(b) {
  const v = verdictOf(b); const ul = el("ul", "checks");
  for (const c of b.verify || []) {
    const li = el("li"); li.append(icon(v.icon, "s " + v.cls), el("code", "", c)); ul.append(li);
  }
  if (b.verification === "failed") ul.append(el("li", "muted small", "The check stops at the first failing command; its output is under Checks."));
  return ul;
}

function wcard(iconName, title, right) {
  const c = el("div", "wcard"); const h = el("h4"); h.append(icon(iconName, "s"), title); if (right) h.append(right); c.append(h); return c;
}

function renderWork() {
  const w = $("work");
  if (!buildInfo) { w.hidden = true; w.replaceChildren(); return; }
  w.hidden = false;
  const b = buildInfo, info = b.pr_diff ? b.pr_diff_info : (depInfo && diffInfo(depInfo.diff_info)), files = diffFiles(b.pr_diff || (depInfo && depInfo.diff) || "", info);
  const tabs = [["overview", "Overview", "file"], ["changes", "Changes" + (files.length ? " (" + files.length + ")" : ""), "code"], ["checks", "Checks", "flask"],
    ["pr", "Pull request", "branch"]];
  if (depInfo) tabs.push(["deploy", "Deployment", "layers"]);
  if (!workTab) workTab = depInfo && !["succeeded", "rejected", "expired"].includes(depInfo.status) ? "deploy" : "overview";
  const bar = el("div", "wtabs");
  for (const [id, label, ic] of tabs) {
    const t = el("button", id === workTab ? "on" : ""); t.type = "button"; t.append(icon(ic, "s"), label);
    t.onclick = () => { workTab = id; w.classList.remove("min"); renderWork(); }; bar.append(t);
  }
  bar.append(el("span", "grow"));
  bar.append(ibtn("chev", w.classList.contains("min") ? "Show the panel" : "Hide the panel", () => { w.classList.toggle("min"); }));
  const body = el("div", "wbody");
  ({ overview: workOverview, changes: workChanges, checks: workChecks, pr: workPR, deploy: workDeploy }[workTab] || workOverview)(body, b, files);
  w.replaceChildren(bar, body);
}

function workOverview(body, b, files) {
  if (canRetry(current)) body.append(retryCard(b), el("div", "spacer"));
  if (canAskChanges(current, b)) body.append(changesCard(b), el("div", "spacer"));
  if (b.follows) {
    const f = el("p", "muted small"); const a = el("a", "", b.follows); a.href = "#c=" + encodeURIComponent(b.follows);
    f.append("Changes to the pull request of build ", a, ", on its branch " + b.branch + ".");
    body.append(f);
  }
  const v = verdictOf(b);
  const g = el("div", "grid3");
  const changed = wcard("code", "What changed", files.length ? el("span", "right small", files.reduce((s, f) => s + f.add, 0) + "+ / " + files.reduce((s, f) => s + f.del, 0) + "−") : null);
  if (files.length) {
    const ul = el("ul", "files");
    for (const f of files.slice(0, 8)) { const li = el("li", f.unshown ? "unshown" : ""); li.append(el("span", "fname", reveal(f.name)), el("span", "add", "+" + f.add), el("span", "del", "−" + f.del)); li.onclick = () => { workTab = "changes"; renderWork(); }; ul.append(li); }
    if (files.length > 8) ul.append(el("li", "muted", "and " + (files.length - 8) + " more"));
    changed.append(ul);
  } else changed.append(el("p", "", b.candidate ? "Commit " + b.candidate.slice(0, 7) + " on " + b.branch + ". The full diff appears here when the pull request opens." : "The builder is working in its sandbox; nothing to show yet."));
  const checks = wcard("flask", "Checks run", pill(b.verify.length + " command" + (b.verify.length === 1 ? "" : "s")));
  checks.append(checkList(b));
  const out = wcard("shieldc", "Verification outcome", pill(v.word, v.tone));
  out.append(el("p", "", b.verification === "passed" ? "An independent verifier, with no credentials, ran your checks on exactly commit " + b.candidate.slice(0, 7) + ": all passed."
    : (b.verification === "failed" ? "The independent verifier's check failed on commit " + b.candidate.slice(0, 7) + ". GIDEON gets the output as untrusted evidence and corrects it."
      : "A separate verifier pod runs your checks on exactly the commit the builder offers. The builder never judges its own work.")));
  g.append(changed, checks, out);
  if (b.candidate) { body.append(reviewedCard(b), el("div", "spacer")); }
  const crit = wcard("target", "Success criteria"); crit.append(mdRender(b.criteria || ""));
  const obj = wcard("file", "Objective"); obj.append(mdRender(current.Objective || ""));
  const g2 = el("div", "grid2"); g2.append(obj, crit); g2.classList.add("gap-top");
  body.append(g, el("div", "spacer"), g2);
}

function workChanges(body, b, files) {
  if (!files.length) { body.append(el("p", "empty", b.pr_url ? "The forge reported no diff for this pull request." : "No pull request yet: the diff appears when the check passes and the pull request opens.")); return; }
  const split = el("div", "split");
  const left = wcard("file", "Changed files (" + files.length + ")");
  const ul = el("ul", "files"); let sel = files[0];
  const right = el("div", "wcard");
  const show = (f) => {
    sel = f; for (const li of ul.children) li.classList.toggle("on", li.dataset.n === f.name);
    const h = el("h4"); h.append(icon("code", "s"), el("span", "mono", reveal(f.name)), el("span", "right small", "+" + f.add + " −" + f.del));
    right.replaceChildren(h, diffView(f));
  };
  for (const f of files) { const li = el("li", f.unshown ? "unshown" : ""); li.dataset.n = f.name; li.title = f.unshown ? "Not shown here: after the part Familiar keeps" : ""; li.append(el("span", "fname", reveal(f.name)), el("span", "add", "+" + f.add), el("span", "del", "−" + f.del)); li.onclick = () => show(f); ul.append(li); }
  left.append(ul); split.append(left, right);
  const note = cutNotice(b.pr_diff ? b.pr_diff_info : (depInfo && diffInfo(depInfo.diff_info)), files, b.pr_url);
  if (note) body.append(note);
  body.append(split); show(sel);
}

function workChecks(body, b) {
  const v = verdictOf(b); const g = el("div", "grid2");
  const c1 = wcard("flask", "Your checks, in order", pill(v.word, v.tone)); c1.append(checkList(b));
  c1.append(el("p", "muted small", "Run by a separate verifier pod: it fetches exactly the candidate commit with a fetch-only token, then runs these with no credential at all. The verdict is the pod's exit code, not anything the model says."));
  const c2 = wcard("file", "Verifier output (last lines, untrusted)");
  c2.append(b.verify_detail ? el("pre", "out", b.verify_detail) : el("p", "muted", "No output recorded" + (b.verification ? "." : " yet.")));
  g.append(c1, c2); body.append(g);
}

function workPR(body, b, files) {
  const card = wcard("branch", "Pull request", pill(b.pr_url ? "Open" : (b.no_pr ? "Not requested" : "Not yet"), b.pr_url ? "info" : ""));
  card.append(el("p", "", el("strong", "", firstSentence(current.Objective)).textContent));
  const kv = el("dl", "kv");
  const add = (k, v) => { kv.append(el("dt", "", k)); const dd = el("dd"); dd.append(v); kv.append(dd); };
  add("Branch", b.branch + " → " + b.base_branch);
  add("Repository", b.repo + (b.upstream ? " (" + b.upstream.replace(/^github:/, "GitHub ").replace(/^gitea:/, "Gitea ") + ")" : ""));
  add("Commit", b.candidate ? b.candidate.slice(0, 12) : "–");
  if (files.length) add("Changes", files.length + " file" + (files.length > 1 ? "s" : "") + ", +" + files.reduce((s, f) => s + f.add, 0) + " −" + files.reduce((s, f) => s + f.del, 0));
  add("Checks", verdictOf(b).word);
  card.append(kv);
  card.append(el("p", "muted small", depInfo ? "Familiar merges this pull request only through a deployment you approve, at exactly the checked commit." : "You review and merge it in the forge. GIDEON never merges."));
  const acts = el("div", "ractions");
  if (b.pr_url) { const btn = el("button", "amber"); btn.type = "button"; btn.append(icon("ext", "s"), "Open pull request"); btn.onclick = () => window.open(b.pr_url, "_blank", "noopener"); acts.append(btn); }
  if (depInfo && depInfo.status === "proposed") { const btn = el("button", "primary"); btn.type = "button"; btn.append(icon("layers", "s"), "Review the deployment"); btn.onclick = () => { workTab = "deploy"; renderWork(); }; acts.append(btn); }
  card.append(acts);
  body.append(card);
}

function depSteps(d) {
  const steps = [["Verified", "check passed"], ["Approved", ""], ["Merged", ""], ["Synced", d.app], ["Healthy", Math.round(d.observe_ns / 6e10) + " min watch"], ["Deployed", ""]];
  const at = { proposed: 1, approved: 2, merging: 2, syncing: 3, observing: 4, succeeded: 6, rolling_back: 4, rolled_back: 4, failed: d.merge_commit ? 4 : 2, rejected: 1, expired: 1 }[d.status] ?? 1;
  const bad = ["rolling_back", "rolled_back", "failed", "rejected", "expired"].includes(d.status);
  if (d.decided_by) steps[1][1] = d.decided_by.replace(/^owner:/, "by ");
  else if (d.status === "proposed") steps[1][1] = "waiting for you";
  if (d.merge_commit) steps[2][1] = d.merge_commit.slice(0, 7);
  return { steps, at, bad };
}

function workDeploy(body, b) {
  const d = depInfo; if (!d) return;
  const top = el("div", "wcard stepcard");
  const head = el("div", "stephead");
  head.append(icon("cube", "l"), el("strong", "", "Deployment: " + d.app), pill(DEP_WORDS[d.status] || d.status, d.status === "succeeded" ? "ok" : (["failed", "rolled_back", "rolling_back", "rejected", "expired"].includes(d.status) ? "bad" : "wait")),
    el("span", "grow"), el("span", "muted small", d.repo + " · pull request #" + d.pr_number + " · updated " + ago(nsDate(d.updated_ns))));
  top.append(head);
  const { steps, at, bad } = depSteps(d);
  const sp = el("div", "stepper");
  steps.forEach(([name, sub], i) => {
    const st = el("div", "st " + (i < at ? "done" : (i === at ? (bad ? "bad" : "now") : "")));
    const dot = el("div", "sdot"); if (i < at) dot.append(icon("check", "s")); else if (i === at && bad) dot.append(icon("x", "s"));
    st.append(dot, el("span", "", name)); if (sub) st.append(el("small", "", sub)); sp.append(st);
  });
  top.append(sp);
  if (d.detail) top.append(el("p", "muted small", d.detail));
  body.append(top);

  const g = el("div", "grid2");
  const hc = wcard("pulse", "Health", null);
  if (d.status === "observing" && d.healthy_since_ns) {
    const done = Math.min(1, (Date.now() * 1e6 - d.healthy_since_ns) / d.observe_ns);
    hc.querySelector("h4").append(pill("Healthy", "ok"));
    const bar = el("div", "bar"); const fill = el("i"); fill.style.width = Math.round(done * 100) + "%"; bar.append(fill);
    hc.append(el("p", "", "Synced and Healthy at " + d.merge_commit.slice(0, 7) + " for " + Math.floor(done * d.observe_ns / 6e10) + " of " + Math.round(d.observe_ns / 6e10) + " minutes."), bar);
  } else if (d.status === "succeeded") { hc.querySelector("h4").append(pill("Healthy", "ok")); hc.append(el("p", "", "Stayed Synced and Healthy for the whole " + Math.round(d.observe_ns / 6e10) + "-minute window.")); }
  else if (["rolled_back", "rolling_back", "failed"].includes(d.status)) { hc.querySelector("h4").append(pill("Unhealthy", "bad")); hc.append(el("p", "", d.detail || "The app did not stay healthy.")); }
  else hc.append(el("p", "", d.status === "proposed" ? "Watched after the sync: the app must be Synced and Healthy at the merged commit for " + Math.round(d.observe_ns / 6e10) + " minutes before this counts as done."
    : "Waiting for the app to report Synced and Healthy at the merged commit."));
  const rb = wcard("undo", "Rollback plan");
  const ul = el("ul", "checks");
  for (const [ic, t] of [["pulse", "Trigger: the app reports Degraded, or doesn't converge in time"], ["undo", "Action: Argo CD rolls back to the previous revision" + (d.prev_revision ? " (" + d.prev_revision.slice(0, 7) + ")" : "") + "; nothing is pruned"],
    ["shield", "Then: deployments to this app pause until you resume them"], ["code", "And: a build opens to revert the merge, for you to review"]]) { const li = el("li"); li.append(icon(ic, "s"), t); ul.append(li); }
  rb.append(ul);
  g.append(hc, rb); body.append(g);

  const dinfo = diffInfo(d.diff_info);
  const det = el("details", "box"); det.append(el("summary", "", changeSummary(d, dinfo) + " · fingerprint " + d.fingerprint.slice(7, 19)), el("pre", "diff", reveal(d.diff) || "(no diff available)"));
  const note = cutNotice(dinfo, diffFiles(d.diff, dinfo), d.pr_url);
  body.append(el("div", "spacer"));
  if (note) body.append(note);
  if (hiddenCount(d.diff)) body.append(el("div", "cutnote", "This change contains " + hiddenCount(d.diff) + " invisible or text-reordering characters, marked ⟦U+…⟧ below. Check what they do before you approve."));
  body.append(det);

  if (d.status === "proposed") {
    const ap = el("div", "approve");
    const txt = el("div", "atext");
    txt.append(el("strong", "", "Deployment approval"), el("span", "", "Merges pull request #" + d.pr_number + " only at " + d.head.slice(0, 7) + " onto " + d.base_branch + " at " + d.base_head.slice(0, 7) +
      ", then syncs " + d.app + ". Anything that changes before it runs voids your approval. Expires " + when(nsDate(d.expires_ns)) + "."));
    const ok = el("button", "primary"); ok.type = "button"; ok.append(icon("check", "s"), "Approve and deploy");
    ok.onclick = () => decide(ok, () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: true, fingerprint: d.fingerprint }));
    const no = el("button", "danger"); no.type = "button"; no.append(icon("x", "s"), "Reject");
    no.onclick = () => decide(no, () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: false, fingerprint: d.fingerprint }));
    ap.append(icon("shieldc", "l"), txt, ok, no); body.append(ap);
  }
}

async function decide(btn, fn) {
  btn.disabled = true;
  try { await fn(); say("done"); } catch (e) { say(e.message); }
  await refreshAll();
}

// ---------- the context column ----------

const ACTION_WORDS = { "model.invoke": "Model calls (through the gateway)", "research.search": "Web search", "research.fetch": "Web reading",
  "inventory.read": "Site inventory (read-only)", "history.read": "Resource history (read-only)", "ops.read": "Cluster, metrics and security reads (read-only)",
  "forge.fetch": "Git fetch (brokered)", "forge.push": "Git push to its own branch (brokered)" };

function ccard(iconName, title, right) {
  const c = el("section", "ccard"); const h = el("h3"); h.append(icon(iconName, "s"), title);
  if (right) h.append(typeof right === "string" ? el("span", "right", right) : right);
  c.append(h); return c;
}
function kvList(pairs) {
  const kv = el("dl", "kv");
  for (const [k, v, ic] of pairs) { if (v === undefined || v === null || v === "") continue; kv.append(el("dt", "", k)); const dd = el("dd"); if (ic) dd.append(icon(ic, "s")); dd.append(v); kv.append(dd); }
  return kv;
}
function stepItem(cls, iconName, label, whenText, now) {
  const li = el("li", now ? "now" : ""); li.append(icon(iconName, "s " + cls), el("span", "", label), el("span", "when", whenText || "")); return li;
}
function healthPill() {
  if (!health) return pill("unknown");
  return pill(health.state === "normal" ? "healthy" : health.state, health.state === "normal" ? "ok" : (health.state === "stale" ? "wait" : "bad"));
}

function renderContext() {
  const ctx = $("ctx"); if (!current) return;
  const head = el("div", "ctx-head"); const ci = el("div", "cicon"); ci.append(icon("layers", "l"));
  const ht = el("div"); ht.append(el("strong", "", "Assignment context"), el("span", "", "Context, state and controls for this work")); head.append(ci, ht);
  const out = [head];
  const st = state.state || current.State;
  const k = kindOf(current);

  // status
  const sc = depInfo
    ? ccard("target", "Status", pill(DEP_WORDS[depInfo.status] || depInfo.status, depInfo.status === "succeeded" ? "ok" : (["failed", "rolled_back", "rolling_back", "rejected", "expired"].includes(depInfo.status) ? "bad" : "wait")))
    : ccard("target", "Status", pill(buildInfo ? (BUILD_WORDS[st] || st) : (STATE_WORDS[st] || st), st === "completed" ? "ok" : (st === "failed" ? "bad" : (st === "blocked" ? "wait" : "info"))));
  if (buildInfo) {
    const b = buildInfo, v = verdictOf(b), steps = el("ul", "steps");
    steps.append(stepItem(b.candidate ? "y" : (st === "running" ? "w" : "o"), b.candidate ? "checkc" : (st === "running" ? "half" : "ring"), "Build in a sandbox", b.candidate ? "commit " + b.candidate.slice(0, 7) : "", !b.candidate && st === "running"));
    steps.append(stepItem(v.cls, v.icon, "Independent check", v.word, b.candidate && !b.verification));
    steps.append(stepItem(b.pr_url ? "y" : "o", b.pr_url ? "checkc" : "ring", "Pull request", b.pr_url ? "open" : (b.no_pr ? "not requested" : ""), false));
    if (depInfo) {
      const ok = depInfo.status === "succeeded", badDep = ["failed", "rolled_back", "rolling_back", "rejected", "expired"].includes(depInfo.status);
      steps.append(stepItem(ok ? "y" : (badDep ? "n" : "w"), ok ? "checkc" : (badDep ? "xc" : "half"), depInfo.status === "proposed" ? "Deployment" : "Deploy " + depInfo.app, DEP_WORDS[depInfo.status], !ok && !badDep));
    }
    sc.append(steps);
  } else {
    const steps = el("ul", "steps");
    const trail = (current.events || []).map((e) => e.split("→").pop().trim()).filter(Boolean);
    steps.append(stepItem("y", "checkc", k.word + " started", "", false));
    if (trail.includes("running") || trail.includes("blocked")) steps.append(stepItem("y", "checkc", "GIDEON worked on it", "", false));
    const fin = endedWords(st, state.reason || current.Reason, current.Responsibility === "conversation" && !buildInfo);
    steps.append(stepItem(ENDED.has(st) ? (fin.ok ? "y" : "n") : "w", ENDED.has(st) ? (fin.ok ? "checkc" : "xc") : "half",
      st === "blocked" ? "Your turn" : (ENDED.has(st) ? fin.word : "In progress: " + (STATE_WORDS[st] || st)), "", !ENDED.has(st)));
    sc.append(steps);
    if (state.reason && st !== "blocked" && st !== "running" && !fin.quiet) sc.append(el("p", "muted small", state.reason));
  }
  out.push(sc);

  loadAsks().catch(() => {});

  // work GIDEON proposed in this conversation (a build waiting for you)
  const pw = el("section", "ccard"); pw.hidden = true; out.push(pw);
  api("GET", "/api/build-proposals?status=pending").then(({ proposals }) => {
    const mine = proposals.filter((p) => p.conversation === current.ID);
    proposedHere = mine.length;
    updateStartButton();
    if (!mine.length) return;
    const p = mine[0];
    const h = el("h3"); h.append(icon("target", "s"), "Proposed work", pill("planned", "wait")); pw.append(h);
    pw.append(el("p", "task", firstSentence(p.objective)), el("p", "muted small", "A build on " + p.repo + ". Its success criteria are the checklist:"));
    const ul = el("ul", "checks");
    for (const line of p.criteria.split("\n").map((x) => x.replace(/^\s*(\d+[.)]|[-*])\s*/, "").trim()).filter(Boolean)) { const li = el("li"); li.append(icon("ring", "s o"), line); ul.append(li); }
    pw.append(ul);
    pw.append(el("p"), asksLink("Review and start it →"));
    pw.hidden = false;
  }).catch(() => {});

  // this conversation's builds and their stages (ADR-0021 §1)
  const tw = el("section", "ccard"); tw.hidden = true; out.push(tw);
  if (!buildIds.has(current.ID)) {
    Promise.all([api("GET", "/api/assignments/" + encodeURIComponent(current.ID) + "/thread"), api("GET", "/api/thread-proposals?status=pending")]).then(([{ builds }, { proposals }]) => {
      const mine = proposals.filter((p) => p.conversation === current.ID);
      if (!builds.length && !mine.length) return;
      const h = el("h3"); h.append(icon("branch", "s"), "This conversation's work"); tw.append(h);
      // One card per change (ADR-0023 §3): its builds, follow-ups and
      // retries, at its furthest stage; a finished change folds to a line.
      for (const ch of threadChanges(builds, forgeSeen)) {
        const box = el(ch.stage.done ? "details" : "div", "change" + (ch.stage.done ? " done" : ""));
        const head = el(ch.stage.done ? "summary" : "div", "chead");
        const a = el("a", "", ch.title); a.href = "#c=" + encodeURIComponent(ch.builds[ch.builds.length - 1].assignment);
        head.append(a, " ", pill(ch.stage.word, ch.stage.tone));
        const pr = ch.builds.map((b) => b.pr_url).filter((u) => u && /^https:\/\//.test(u)).pop();
        if (pr) { const l = el("a", "small", " PR"); l.href = pr; l.target = "_blank"; l.rel = "noopener"; head.append(l); }
        box.append(head);
        if (ch.builds.length > 1 || ch.stage.done) {
          const ul = el("ul", "thread small");
          for (const b of ch.builds) {
            const st = ch.merged.has(b.pr_url) && !b.merged ? { word: "merged through a follow-up", tone: "ok" } : threadStage(b);
            const li = el("li"); const ba = el("a", "", (b.retry_of ? "retry: " : (b.follows ? "follow-up: " : "build: ")) + firstSentence(b.objective).slice(0, 60));
            ba.href = "#c=" + encodeURIComponent(b.assignment); li.append(ba, " ", pill(st.word, st.tone)); ul.append(li);
          }
          box.append(ul);
        }
        tw.append(box);
      }
      if (mine.length) tw.append(el("p"), asksLink(mine.length + " next step" + (mine.length > 1 ? "s" : "") + " waiting for you →"));
      tw.hidden = false;
    }).catch(() => {});
  }

  // other projects this conversation asked to see (ADR-0025): decide here,
  // or remove an approval
  if (current.Responsibility === "conversation") {
    const ac = el("section", "ccard"); ac.hidden = true; out.push(ac);
    api("GET", "/api/access-requests?conversation=" + encodeURIComponent(current.ID)).then(({ requests }) => {
      const live = requests.filter((r) => r.status === "pending" || r.status === "approved");
      if (!live.length) return;
      const h = el("h3"); h.append(icon("folder", "s"), "Other projects"); ac.append(h);
      for (const r of live) ac.append(accessCard(r, true));
      ac.hidden = false;
    }).catch(() => {});
  }

  // environment
  const env = ccard("server", "Environment");
  const rows = [["Project", pname(current.Project), "folder"], ["Privacy", CLASS_SHORT[current.ContextClass] || current.ContextClass, "shield"], ["Model", modelName(state.model || current.Model) || "default", "cube"]];
  if (buildInfo) rows.push(["Repository", buildInfo.repo, "code"], ["Branch", buildInfo.branch, "branch"]);
  if (depInfo) rows.push(["App", depInfo.app, "layers"]);
  env.append(kvList(rows));
  const hr = el("div", "row"); hr.append(el("span", "muted", "Site"), healthPill()); env.append(hr);
  out.push(env);

  // verification evidence and candidate (builds)
  if (buildInfo && buildInfo.candidate) {
    const b = buildInfo, v = verdictOf(b);
    const ve = ccard("shieldc", "Verification evidence", pill(v.word, v.tone));
    const ul = el("ul", "checks");
    for (const [ok, t] of [[!!b.candidate, "Builder offered commit " + b.candidate.slice(0, 7)], [b.verification === "passed", b.verify.length + " owner check" + (b.verify.length === 1 ? "" : "s") + (b.verification === "failed" ? " failed" : " passed")],
      [true, "Checked by a separate pod with no credentials"]]) {
      const li = el("li"); li.append(icon(ok ? "checkc" : (b.verification === "failed" ? "xc" : "ring"), "s " + (ok ? "y" : (b.verification === "failed" ? "n" : "o"))), t); ul.append(li);
    }
    const rw = reviewWords(b.review); const rl = el("li"); rl.append(icon(rw.tone === "ok" ? "checkc" : "ring", "s " + (rw.tone === "ok" ? "y" : (rw.tone === "bad" ? "n" : "o"))), "Code and security review: " + rw.word.toLowerCase()); ul.append(rl);
    ve.append(ul);
    const more = el("a", "", "View checks →"); more.href = "#"; more.onclick = (ev) => { ev.preventDefault(); workTab = "checks"; renderWork(); };
    ve.append(el("p", "small"), more);
    out.push(ve);
    const ca = ccard("cube", "Candidate");
    const commit = el("span", "mono", b.candidate.slice(0, 12));
    const dd = el("span"); dd.append(commit, ibtn("copy", "Copy the full commit id", () => navigator.clipboard.writeText(b.candidate).then(() => say("copied"))));
    ca.append(kvList([["Commit", dd], ["Branch", b.branch], ["Base", b.base_branch]]));
    if (b.pr_url) { const a = el("a", "", "Open the pull request ↗"); a.href = b.pr_url; a.target = "_blank"; a.rel = "noopener"; ca.append(el("p"), a); }
    out.push(ca);
  }

  // budget
  const held = state.held_usd ?? current.HeldUSD ?? 0;
  const spent = settled(state.spent_usd ?? current.SpentUSD ?? 0, held), budget = state.budget_usd ?? current.BudgetUSD ?? 0;
  const frac = budget ? Math.min(1, spent / budget) : 0;
  const bc = ccard("coin", "Budget", Math.round(frac * 100) + "% used");
  const bar = el("div", "bar" + (frac > .9 ? " bad" : (frac > .7 ? " warn" : ""))); const fill = el("i"); fill.style.width = Math.round(frac * 100) + "%"; bar.append(fill);
  const br = el("div", "row"); br.append(el("span", "", money(spent) + " of " + money(budget)), el("span", "muted small", "spend limit"));
  bc.append(bar, br);
  if (!ENDED.has(state.state || current.State)) {
    // A dialog, not a field here: this card is redrawn on every live update.
    const rb = el("button", "quiet small", "Raise limit…"); rb.type = "button"; rb.onclick = () => openRaise(budget);
    bc.append(rb);
  }
  if (held > 0.0005) bc.append(el("p", "muted small", money(held) + " more is held for a call in progress; when it ends, only its real cost is charged."));
  out.push(bc);

  // work time and the approval's lifetime (ADR-0022 §2)
  const wl = state.work_limit_min || 0, wu = state.work_used_min || 0;
  if (wl > 0) {
    const wf = Math.min(1, wu / wl);
    const wc = ccard("clock", "Work time", Math.round(wf * 100) + "% used");
    const wbar = el("div", "bar" + (wf > .9 ? " bad" : (wf > .7 ? " warn" : ""))); const wfill = el("i"); wfill.style.width = Math.round(wf * 100) + "%"; wbar.append(wfill);
    const wr = el("div", "row"); wr.append(el("span", "", hm(wu) + " of " + hm(wl)), el("span", "muted small", "counted only while it runs"));
    wc.append(wbar, wr);
    if (!ENDED.has(state.state || current.State)) {
      const tb = el("button", "quiet small", "Give it more time…"); tb.type = "button"; tb.onclick = () => openMoreTime(wl);
      wc.append(tb);
    }
    out.push(wc);
  }
  if (state.expires_ns && !ENDED.has(state.state || current.State) && (current.Responsibility === "conversation" || buildInfo)) {
    out.push(el("p", "muted small", "Stays open until " + when(nsDate(state.expires_ns)) + " without your input; anything you do here extends it."))
  }

  // recent decisions (filled asynchronously)
  const dec = ccard("pin", "Recent decisions"); dec.append(el("p", "muted small", "…")); out.push(dec);
  api("GET", "/api/knowledge?project=" + encodeURIComponent(current.Project)).then(({ knowledge }) => {
    const ds = knowledge.filter((x) => x.Status === "accepted" && x.Kind === "decision").slice(-3).reverse();
    const ul = el("ul", "list dots");
    for (const x of ds) ul.append(el("li", "", x.Title));
    dec.replaceChildren(dec.firstChild, ds.length ? ul : el("p", "muted small", "No confirmed decisions in " + pname(current.Project) + " yet."));
    const a = el("a", "small", "All project notes →"); a.href = "#knowledge"; dec.append(a);
  }).catch(() => {});

  // guardrails (what holds regardless of the model)
  const gr = ccard("shield", "Guardrails");
  const g = ["No credentials in the sandbox: every call goes through a broker that asks the control plane", "Spend limit enforced at the model gateway"];
  if (current.ContextClass === "internal-private") g.push("Private: web research only through briefs you release");
  else g.push("Shareable: no private context reaches it");
  if (buildInfo) g.push("Pushes only to " + buildInfo.branch + "; the check runs on exactly the offered commit");
  if (depInfo) g.push("Merges only at the approved commit; syncs never prune");
  else g.push("Nothing merges or deploys without you");
  const gl = el("ul", "checks"); for (const t of g) { const li = el("li"); li.append(icon("checkc", "s y"), t); gl.append(li); } gr.append(gl); out.push(gr);

  // tools allowed
  const acts = (current.Scope && current.Scope.actions) || [];
  if (acts.length) {
    const tc = ccard("wrench", "Tools allowed");
    const tl = el("ul", "checks");
    for (const a of acts) { const li = el("li"); li.append(icon("checkc", "s y"), ACTION_WORDS[a] || a); tl.append(li); }
    tc.append(tl, el("p", "muted small", "The assignment's scope only narrows: each call still needs a grant in your policy.")); out.push(tc);
  }

  // documents
  if (docs.length) {
    const dc = ccard("file", "Documents", String(docs.length));
    const ul = el("ul", "list");
    for (const d of docs) { const li = el("li"); const a = el("a", "", d.title); a.href = "#"; a.onclick = (ev) => { ev.preventDefault(); openDoc(d); }; li.append(a, el("span", "k", d.kind + " · " + d.class)); ul.append(li); }
    dc.append(ul); out.push(dc);
  }
  ctx.replaceChildren(...out);
}

// The context column outside a conversation: the site and what waits.
async function renderSiteContext() {
  const ctx = $("ctx");
  const head = el("div", "ctx-head"); const ci = el("div", "cicon"); ci.append(icon("server", "l"));
  const ht = el("div"); ht.append(el("strong", "", "Site context"), el("span", "", "Health, what waits for you, what runs next")); head.append(ci, ht);
  const hc = ccard("pulse", "Site health", healthPill());
  if (health && health.memory_requested_frac !== undefined) {
    for (const [label, v] of [["Memory requested", health.memory_requested_frac], ["Memory in use", health.memory_used_frac]]) {
      const r = el("div", "row"); r.append(el("span", "", label), el("b", "", Math.round(v * 100) + "%"));
      const bar = el("div", "bar" + (v > .92 ? " bad" : (v > .8 ? " warn" : ""))); const f = el("i"); f.style.width = Math.round(v * 100) + "%"; bar.append(f);
      hc.append(r, bar);
    }
    hc.append(el("p", "muted small", "What admission uses: heavy work starts only when the site is healthy and has room."));
  } else hc.append(el("p", "muted small", "No resource reading yet."));
  const wn = waiting.count + (waiting.held || 0);
  const wc = ccard("inbox", "Needs you", wn ? pill(String(wn), "wait") : pill("none", "ok"));
  if (wn) {
    const ul = el("ul", "list dots"); for (const p of waiting.parts) ul.append(el("li", "", p.text));
    if (waiting.held) ul.append(el("li", "", waiting.held + " stopped for you"));
    wc.append(ul); const a = el("a", "small", "Review →"); a.href = "#home"; wc.append(a);
  }
  else wc.append(el("p", "muted small", "Nothing needs a decision."));
  const sc = ccard("clock", "Scheduled work");
  ctx.replaceChildren(head, hc, wc, sc);
  try {
    const { responsibilities } = await api("GET", "/api/responsibilities");
    const ul = el("ul", "list");
    for (const r of responsibilities.filter((x) => inProject(x.project)).slice(0, 4)) {
      const li = el("li"); li.append(el("span", "", clip(firstLine(r.objective), 80)), el("span", "k", cadence(r))); ul.append(li);
    }
    sc.append(ul.children.length ? ul : el("p", "muted small", "None in this project."));
  } catch { sc.append(el("p", "muted small", "unavailable")); }
}

// ---------- pages ----------

function rowcard(a, extra) {
  const k = kindOf(a);
  const r = el("div", "rowcard"); const ri = el("div", "ri"); ri.append(icon(k.icon));
  const rt = el("div", "rt"); rt.append(el("strong", "", firstLine(a.Objective) || a.ID), el("span", "", k.word + " · " + pname(a.Project) + " · " + money(settled(a.SpentUSD, a.HeldUSD)) + " of " + money(a.BudgetUSD)));
  const words = buildIds.has(a.ID) ? (BUILD_WORDS[a.State] || a.State) : (STATE_WORDS[a.State] || a.State);
  r.append(ri, rt);
  if (stars.has(a.ID)) r.append(icon("star", "s w"));
  r.append(pill(words, a.State === "blocked" ? "wait" : (a.State === "completed" ? "ok" : (a.State === "failed" ? "bad" : "info"))));
  if (extra) r.append(extra);
  r.onclick = () => { location.hash = "c=" + encodeURIComponent(a.ID); };
  return r;
}

// ADR-0023 §1: Home is where things stand, grouped by what each item needs.
// homeSince: the start of "done since you were last here" for this visit.
let homeSince = null;
const HOME_SEEN = "familiar.homeSeen";

// whyLine: one line on why an item is where it is, and the action it needs.
function whyLine(a) {
  const r = a.Reason || "";
  if (a.Wait === "familiar") return { why: "Problem in Familiar: " + r.slice("familiar: ".length).split(". ")[0], act: "reply to try again" };
  if (r.startsWith("work time: ")) return { why: "Out of work time", act: "give it more time" };
  if (r.startsWith("budget: ")) return { why: "Spend limit reached", act: "raise the limit" };
  if (a.Wait === "needs_you" && r.startsWith("worker: needs_owner")) return { why: "Stopped with a message for you", act: "read it and reply" };
  if (a.State === "awaiting_approval") return { why: "Waiting for your approval", act: "approve or reject" };
  if (a.Wait === "needs_you") return { why: firstSentence(r) || "Stopped for you", act: "open" };
  if (a.Wait === "your_turn") return { why: "Your turn", act: "" };
  if (a.Wait === "working") return { why: a.State === "verifying" ? "Being checked" : "Working", act: "" };
  if (a.Wait === "waiting") return { why: a.State === "deferred" ? "Waiting for room on the node" : (r.startsWith("sandbox start failed") || r.startsWith("lease expired") || r.startsWith("its run stopped") ? "Retrying after a problem in Familiar" : "Starting"), act: "" };
  return { why: "", act: "" };
}

// homeGroups sorts the open work (ADR-0023 §1). A completed build whose pull
// request Familiar watches (ADR-0021) and nobody has merged waits on CI or the
// owner's merge. Pull requests from before the watcher, or merged through a
// follow-up build of the same pull request, don't.
function homeGroups(assignments, builds, since) {
  const g = { needs: [], working: [], waiting: [], turn: [], done: [] };
  const merged = new Set([...builds.values()].filter((b) => b.pr_url && b.merged).map((b) => b.pr_url));
  for (const a of assignments) {
    const b = builds.get(a.ID);
    if (a.Wait === "needs_you" || a.Wait === "familiar") g.needs.push(a);
    else if (a.Wait === "working") g.working.push(a);
    else if (a.Wait === "waiting") g.waiting.push(a);
    else if (a.Wait === "your_turn") g.turn.push(a);
    else if (a.Wait === "done") {
      if (b && b.pr_url && a.State === "completed" && b.head_verdict && !b.merged && !merged.has(b.pr_url)) g.waiting.push(a);
      else g.done.push(a);
    }
  }
  // Completed (owner, 2026-12-19): finished work, newest first, collapsed on
  // Home; what finished since the last visit is counted as new.
  g.done.sort((x, y) => (y.UpdatedNS || 0) - (x.UpdatedNS || 0));
  g.fresh = since ? g.done.filter((a) => (a.UpdatedNS || 0) > since).length : 0; // a first visit has no "since"
  g.done = g.done.slice(0, 25);
  return g;
}

function homeRow(a, extra) {
  const r = rowcard(a, extra);
  const w = whyLine(a); const b = buildIds.get(a.ID);
  const why = a.Wait === "done" && b && b.pr_url ? prStage(b).word : w.why + (w.act ? " · " + w.act : "");
  if (why) r.querySelector(".rt").append(el("span", "why", why));
  return r;
}

async function pageHome(page) {
  const { assignments } = await api("GET", "/api/assignments");
  if (homeSince === null) {
    homeSince = parseInt(localStorage.getItem(HOME_SEEN) || "0", 10) || 0;
    localStorage.setItem(HOME_SEEN, String(Date.now() * 1e6));
  }
  const mine = assignments.filter((a) => inProject(a.Project));
  const g = homeGroups(mine, buildIds, homeSince);
  const needs = waiting.count + g.needs.length;
  const hour = new Date().getHours();
  const hello = el("div", "hello"); const av = el("div", "avatar g"); av.append(logo());
  const ht = el("div"); ht.append(el("h1", "", (hour < 12 ? "Good morning" : (hour < 18 ? "Good afternoon" : "Good evening")) + "."),
    el("p", "lead", needs ? needs + " thing" + (needs > 1 ? "s need" : " needs") + " you. Nothing happens until you decide." : "Nothing needs you. Start a conversation, or pick up where you left off."));
  const nb = el("button", "primary"); nb.type = "button"; nb.append(icon("plus", "s"), "New conversation"); nb.onclick = openNew;
  hello.append(av, ht, el("span", "grow"), nb); page.replaceChildren(hello);
  const month = el("div", "month"); month.hidden = true; page.append(month);
  api("GET", "/api/spend").then((s) => {
    const m = monthLine(s); if (!m) return;
    if (s.budget_usd > 0) { const bar = el("div", "bar" + (m.frac > .9 ? " bad" : (m.frac > .7 ? " warn" : ""))); const fill = el("i"); fill.style.width = Math.round(m.frac * 100) + "%"; bar.append(fill); month.append(bar); }
    month.append(el("p", "small muted", m.text)); month.hidden = false;
  }).catch(() => {});
  const section = (title, xs) => {
    if (!xs.length) return; // an empty group says nothing
    page.append(el("h2", "", title + " (" + xs.length + ")"));
    const rows = el("div", "rows"); for (const a of xs) rows.append(homeRow(a)); page.append(rows);
  };
  // Needs you: GIDEON's requests and proposals, then work stopped for you.
  page.append(el("h2", "", "Needs you" + (needs ? " (" + needs + ")" : "")));
  const body = el("div"); page.append(body);
  if (waiting.count) await renderReview(body, null);
  if (g.needs.length) { const rows = el("div", "rows"); for (const a of g.needs) rows.append(homeRow(a)); page.append(rows); }
  if (!needs) page.append(el("p", "empty", "Nothing needs you."));
  section("Working", g.working);
  section("Waiting", g.waiting);
  section("Your turn", g.turn);
  const pinned = mine.filter((a) => stars.has(a.ID) && a.Wait === "done");
  if (pinned.length) section("Pinned", pinned);
  if (!g.working.length && !g.waiting.length && !g.turn.length) page.append(el("p", "empty", "Nothing else is open."));
  if (g.done.length) {
    const d = el("details", "done-since");
    d.append(el("summary", "", "Completed" + (g.fresh ? " (" + g.fresh + " new since you were last here)" : "")));
    const rows = el("div", "rows"); for (const a of g.done) rows.append(homeRow(a)); d.append(rows); page.append(d);
  }
}

async function pageConversations(page) {
  const { assignments } = await api("GET", "/api/assignments");
  const tb = el("div", "toolbar"); const h = el("h1", "", "Conversations");
  const lab = el("label", "muted small"); const cb = el("input"); cb.type = "checkbox"; cb.checked = localStorage.getItem("familiar.ended") === "1"; lab.append(cb, " show ended");
  const nb = el("button", "primary"); nb.type = "button"; nb.append(icon("plus", "s"), "New conversation"); nb.onclick = openNew;
  tb.append(h, el("span", "grow"), lab, nb);
  const rows = el("div", "rows");
  const draw = () => {
    rows.replaceChildren();
    const xs = assignments.filter((a) => inProject(a.Project) && !buildIds.has(a.ID) && (cb.checked || !ENDED.has(a.State)));
    for (const a of xs) rows.append(rowcard(a));
    if (!xs.length) rows.append(el("p", "empty", "No conversations" + (project ? " in " + pname(project) : "") + (cb.checked ? "." : " open. Tick “show ended” for older ones.")));
  };
  cb.onchange = () => { localStorage.setItem("familiar.ended", cb.checked ? "1" : "0"); draw(); };
  draw(); page.replaceChildren(tb, el("p", "lead", "Talk designs through, investigate, plan. GIDEON keeps notes and decisions for each project between conversations. Start a General conversation for anything not about one project: what it keeps, every project sees."), rows);
}

async function pageResearch(page) {
  const { assignments } = await api("GET", "/api/assignments");
  page.replaceChildren(el("h1", "", "Research"), el("p", "lead", "Private work can't search the web. GIDEON writes down exactly what it wants to know; you read the text and release it or not. A separate helper then searches, and only its findings come back."));
  const body = el("div"); page.append(body);
  await renderReview(body, new Set(["releases"]), true);
  page.append(el("h2", "", "Research runs"));
  const rows = el("div", "rows");
  const xs = assignments.filter((a) => a.Origin.startsWith("release:") && inProject(a.Project));
  for (const a of xs) rows.append(rowcard(a));
  page.append(xs.length ? rows : el("p", "empty", "No research has run yet."));
}

async function pageBuilds(page) {
  const builds = await loadBuildIds();
  const { assignments } = await api("GET", "/api/assignments");
  const proj = (b) => (assignments.find((a) => a.ID === b.assignment) || {}).Project;
  page.replaceChildren(el("h1", "", "Builds"), el("p", "lead", "GIDEON changes code alone in a sandbox. A separate verifier runs your checks on exactly the commit it offers, and only a passing commit becomes a pull request. You review and merge it."));
  const d = el("details", "box"); d.open = !builds.length;
  d.append(el("summary", "", "Start a build"));
  if (!repos.length) d.append(el("p", "muted", "No repositories are set up for builds (they're listed in the policy)."));
  else d.append(buildForm((id) => { location.hash = "c=" + encodeURIComponent(id); }));
  page.append(d);
  const body = el("div"); page.append(body);
  await renderReview(body, new Set(["proposals"]), true);
  const xs = builds.filter((b) => inProject(proj(b)));
  if (!xs.length) { page.append(el("p", "empty", "No builds yet.")); return; }
  const t = el("table", "t");
  t.append(headRow(["started", "change", "repository", "status", "result", "spent"], ["spent"]));
  for (const b of xs) {
    const tr = el("tr", "click");
    const res = el("td");
    if (b.pr_url) res.append(el("span", "", b.state === "completed" ? prStage(b).word : "pull request open"));
    else if (b.verification === "passed") res.append(el("span", "", b.no_pr ? "checked; no pull request asked" : "checked; opening pull request"));
    else if (b.verification === "failed") res.append(el("span", "", "check failed: GIDEON corrects it"));
    else if (b.candidate) res.append(el("span", "muted", "candidate " + b.candidate.slice(0, 7)));
    const tone = b.state === "completed" ? "ok" : (b.state === "failed" ? "bad" : (["blocked", "suspended"].includes(b.state) ? "you" : ""));
    tr.append(el("td", "", when(nsDate(b.created_ns))), el("td", "", firstSentence(b.objective)), el("td", "", b.repo), el("td", "st " + tone, BUILD_WORDS[b.state] || b.state), res,
      el("td", "n", money(settled(b.spent_usd, b.held_usd)) + " of " + money(b.budget_usd)));
    tr.onclick = () => { location.hash = "c=" + encodeURIComponent(b.assignment); };
    t.append(tr);
  }
  page.append(el("h2", "", "All builds"), t);
}

function buildForm(after, objective) {
  const f = el("form", "bform");
  const repo = el("select"); for (const r of repos.filter((x) => inProject(x.project))) repo.append(el("option", "", r.id));
  if (!repo.options.length) for (const r of repos) repo.append(el("option", "", r.id));
  const obj = el("textarea"); obj.rows = 3; obj.required = true; obj.placeholder = "What should change, and why. Start with one sentence that could title the pull request."; if (objective) obj.value = objective;
  const crit = el("textarea"); crit.rows = 3; crit.required = true; crit.placeholder = "1. Checkable success criteria, one per line";
  const cmds = el("textarea", "mono"); cmds.rows = 3;
  const budget = el("input"); budget.type = "number"; budget.min = "0.5"; budget.max = "100"; budget.step = "0.5"; budget.value = "3";
  const note = el("p", "muted small");
  const fill = () => { const r = repos.find((x) => x.id === repo.value); if (!r) return; cmds.value = (r.default_verify || []).join("\n");
    note.textContent = r.upstream.replace(/^github:/, "GitHub ").replace(/^gitea:/, "Gitea ") + ", from " + r.default_branch + (r.context_class === "public" ? ". Public: the objective and criteria appear in the pull request." : "."); };
  repo.onchange = fill; fill();
  const go = el("button", "amber"); go.type = "submit"; go.append(icon("play", "s"), "Start build");
  const row = el("div", "row2"); const lb = el("label", "rbudget", "Spend limit (USD) "); lb.append(budget); row.append(lb, go);
  f.append(el("label", "", "Repository"), repo, note, el("label", "", "What to change"), obj, el("label", "", "Success criteria"), crit,
    el("label", "", "Checks the independent verifier runs, one per line, in order"), cmds, row);
  f.onsubmit = async (ev) => {
    ev.preventDefault(); go.disabled = true;
    try { const id = await startBuild(repo.value, obj.value, crit.value, cmds.value, parseFloat(budget.value)); after(id); }
    catch (e) { say(e.message); go.disabled = false; }
  };
  return f;
}

async function startBuild(repoID, objective, criteria, checks, budget) {
  const r = repos.find((x) => x.id === repoID);
  if (!r) throw new Error("pick a repository");
  const id = "build-" + Date.now().toString(36);
  await api("POST", "/api/assignments", { id, project: r.project, context_class: r.context_class, objective, deadline_hours: 6,
    budget_usd: budget, build: { repo: r.id, criteria, verify: checks.split("\n").map((x) => x.trim()).filter(Boolean) } });
  say("build started: " + id);
  await loadBuildIds();
  return id;
}

// Raising the spend limit while the work runs (or waits), so it needn't
// pause at the old one; the parked bar does the same once it has paused.
// ---------- phone notifications (ADR-0023 §6) ----------
// Per device: the owner turns notices on here. A notice carries no content;
// the service worker asks the front door what to show (counts only).
const pushSupported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
const isIOS = () => /iPhone|iPad|iPod/.test(navigator.userAgent);
// touch: a finger is the main pointer (a phone or tablet).
const touch = () => matchMedia("(pointer: coarse)").matches;
const standalone = () => matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
function deviceLabel() {
  const ua = navigator.userAgent;
  const what = /iPhone/.test(ua) ? "iPhone" : (/iPad/.test(ua) ? "iPad" : (/Android/.test(ua) ? "Android" : (/Mac/.test(ua) ? "Mac" : (/Windows/.test(ua) ? "Windows" : "a device"))));
  return what + (standalone() ? " (app)" : " (browser)");
}
function keyBytes(b64) {
  const s = atob(b64.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((b64.length + 3) % 4));
  return Uint8Array.from(s, (c) => c.charCodeAt(0));
}
async function pushSub() {
  const reg = await navigator.serviceWorker.getRegistration("/app/");
  return reg ? reg.pushManager.getSubscription() : null;
}
async function renderNotify() {
  const b = $("notify-btn"), l = $("notify-label");
  if (!pushSupported()) {
    // iPhones offer notices only to a web app added to the Home Screen.
    if (isIOS() && !standalone()) { b.hidden = false; b.disabled = true; l.textContent = "Notifications: add GIDEON to your Home Screen first"; }
    else b.hidden = true;
    return;
  }
  b.hidden = false; b.disabled = false;
  const on = Notification.permission === "granted" && !!(await pushSub().catch(() => null));
  // A browser that offers notifications but has no push service behind them
  // (2026-12-19: Orion on a Mac) fails when it subscribes; it stays retryable.
  const failed = !on && localStorage.getItem("familiar.pushfail") === "1";
  b.classList.toggle("on", on);
  l.textContent = on ? "Notifications on (this device)" : (Notification.permission === "denied" ? "Notifications blocked in this browser"
    : (failed ? "Notifications don't work in this browser" : "Turn on notifications"));
  b.title = on ? "Turn notifications off on this device"
    : (failed ? "This browser couldn't sign up for notifications. Safari, Chrome, Firefox or the phone app can. Click to try again."
      : "Get a notice when something needs you or your work finishes");
}
async function toggleNotify() {
  const sub = await pushSub().catch(() => null);
  if (sub) {
    await api("POST", "/api/push/unsubscribe", { endpoint: sub.endpoint }).catch(() => {});
    await sub.unsubscribe();
    say("notifications off on this device");
  } else {
    if ((await Notification.requestPermission()) !== "granted") { say("notifications weren't allowed"); return renderNotify(); }
    const { key } = await api("GET", "/api/push/key");
    const reg = await navigator.serviceWorker.register("/app/sw.js", { scope: "/app/" });
    await navigator.serviceWorker.ready;
    let s;
    try {
      s = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(key) });
    } catch {
      // The browser's own words ("No Connection to Push Daemon") mean nothing to the owner.
      localStorage.setItem("familiar.pushfail", "1");
      say("This browser can't receive notifications: it has no notification service behind it. Use Safari, Chrome or Firefox, or the app on your phone.");
      return renderNotify();
    }
    localStorage.removeItem("familiar.pushfail");
    await api("POST", "/api/push/subscribe", { endpoint: s.endpoint, label: deviceLabel() });
    say("notifications on: you'll hear when something needs you or your work finishes");
  }
  renderNotify();
}

// applyRail collapses the navigation to icons or expands it (ADR-0023 §4),
// remembered per device. Each link keeps its name as a tooltip.
function applyRail(on) {
  $("shell").classList.toggle("rail", on);
  $("rail-btn").setAttribute("aria-pressed", String(on));
  $("rail-btn").title = (on ? "Expand" : "Collapse") + " the navigation ( [ )";
  for (const a of document.querySelectorAll("#nav .navlist a, #new-btn")) a.title = on ? a.textContent.trim().replace(/\d+$/, "") : "";
}

// applyCtx shows or hides the side column. Hidden, its toggle shows a dot
// when the work is stopped for the owner (ADR-0023 §4).
let ctxNeedsYou = false;
function applyCtx(off) {
  $("shell").classList.toggle("noctx", off);
  $("ctx-toggle").setAttribute("aria-pressed", String(!off)); $("page-ctx").setAttribute("aria-pressed", String(!off));
  $("ctx-dot").hidden = !(off && ctxNeedsYou);
}

// hm renders minutes for the owner: "9h", "2h 10m", "45m".
const hm = (min) => { const h = Math.floor(min / 60), m = min % 60; return h && m ? h + "h " + m + "m" : (h ? h + "h" : m + "m"); };
const WORK_TIME = "work time: ", EXPIRED = "expired: ", FAULT = "familiar: ";
const isExpired = (s) => s.state === "cancelled" && (s.reason || "").startsWith(EXPIRED);

function openMoreTime(limitMin) {
  if (!current) return;
  const now = Math.ceil(limitMin / 60);
  $("time-dialog").dataset.id = current.ID;
  $("time-note").textContent = "Now " + hm(limitMin) + " (at most 72 hours). Only the time it spends running counts; its spend limit still applies.";
  $("time-hours").min = String(now + 1);
  $("time-hours").value = String(Math.min(72, now + 3));
  $("time-dialog").showModal();
  $("time-hours").select();
}

function openRaise(budget) {
  if (!current) return;
  $("raise-dialog").dataset.id = current.ID;
  // The field is pre-filled with a suggestion, not the current limit (owner,
  // 2026-12-20: "10" read as what the limit already was).
  $("raise-note").textContent = "The limit is now " + money(budget) + ". Filled in below is a suggestion; type any amount up to $100. Only what the work really costs is charged.";
  $("raise-usd").min = String(Math.round((budget + 0.01) * 100) / 100);
  $("raise-usd").value = String(Math.min(100, Math.max(Math.ceil(budget * 2), Math.ceil(budget + 1))));
  $("raise-dialog").showModal();
  $("raise-usd").select();
}

// A completed build's pull request can be changed (ADR-0014 amendment,
// 2026-12-17): a follow-up build on the same branch, so the same pull
// request updates. A dialog, because this card is redrawn on live updates.
const canAskChanges = (a, b) => a.State === "completed" && !!b.pr_url && !b.no_pr;

function changesCard(b) {
  const c = wcard("code", "Pull request open");
  const link = el("a", "", b.pr_url); link.href = b.pr_url; link.target = "_blank"; link.rel = "noopener";
  const p = el("p", ""); p.append("If a check fails or you want something different, ask GIDEON for changes. It works on the same branch, so ", link, " updates; your checks run again before it counts as done.");
  const go = el("button", "amber"); go.type = "button"; go.append(icon("wrench", "s"), "Ask for changes…");
  go.onclick = () => openChanges(b);
  c.append(p, go);
  return c;
}

function openChanges(b) {
  if (!current) return;
  $("changes-dialog").dataset.id = current.ID;
  $("changes-note").textContent = "A new build on " + b.branch + " with the same checks and success criteria. While it works, the pull request shows its work in progress: wait for it to finish before merging.";
  $("changes-usd").value = String(Math.min(100, Math.max(1, current.BudgetUSD || 5)));
  $("changes-dialog").showModal();
  $("changes-text").focus();
}

async function askChanges(of, changes, usd) {
  const id = "build-" + Date.now().toString(36);
  await api("POST", "/api/assignments/" + encodeURIComponent(of) + "/changes", { id, changes, budget_usd: usd });
  await loadBuildIds();
  return id;
}

// A conversation that failed (not a build, not scheduled work) can be resumed:
// it waits for the owner again, with everything it had (2026-12-18).
// Failed, or expired after the approval's lifetime (ADR-0022 §2).
const canResume = (a, isBuild) => !!a && (a.State === "failed" || (a.State === "cancelled" && (a.Reason || "").startsWith("expired: ")))
  && a.Responsibility === "conversation" && !isBuild;

// A failed or cancelled build can be retried: a new build with the same
// repository, objective, criteria, checks, spend limit and model, from the
// base branch. Revert builds belong to a deployment's rollback: not here.
const canRetry = (a) => ["failed", "cancelled"].includes(a.State) && !a.ID.startsWith("revert-");

async function retryBuild(a, resume) {
  const id = "build-" + Date.now().toString(36);
  // The server copies the old build's objective, checks, limit and model,
  // and keeps the new one in the same conversation's thread.
  await api("POST", "/api/assignments/" + encodeURIComponent(a.ID) + "/retry", resume ? { id, resume: true } : { id });
  say("retry started: " + id);
  await loadBuildIds();
  return id;
}

function retryCard(b) {
  const c = wcard("x", current.State === "failed" ? "This build failed" : "This build was cancelled");
  c.append(el("p", "", "Either way it's a new build with the same objective, success criteria, checks and spend limit. If it came from a conversation, GIDEON hears how the new one goes there."));
  if (current.Reason) c.append(el("p", "muted small", "Reason recorded: " + current.Reason));
  const row = el("div", "ractions");
  const go = (label, resume, cls) => {
    const x = el("button", cls); x.type = "button"; x.append(icon("play", "s"), label);
    x.onclick = async () => {
      for (const y of row.children) y.disabled = true;
      try { const id = await retryBuild(current, resume); location.hash = "c=" + encodeURIComponent(id); }
      catch (e) { say(e.message); for (const y of row.children) y.disabled = false; }
    };
    row.append(x);
  };
  go("Continue from its saved work", true, "amber"); go("Start over", false, "");
  c.append(row, el("p", "muted small", "Continuing uses what the build last saved on its branch (its last message says whether it saved any). Starting over begins from "
    + (b.follows ? "the pull request's branch." : b.base_branch + " and leaves that work behind.")));
  return c;
}

const ROLLOUT_WORDS = { "": { word: "watching", tone: "" }, deployed: { word: "deployed, healthy", tone: "ok" },
  deploy_unhealthy: { word: "deployed, not healthy", tone: "bad" }, deploy_not_seen: { word: "didn't arrive", tone: "bad" }, ended: { word: "watch ended", tone: "" } };

async function pageDeployments(page) {
  const [dep, { evidence }] = await Promise.all([api("GET", "/api/deployments"), api("GET", "/api/promotion-evidence")]);
  const { rollouts } = await api("GET", "/api/watched-rollouts").catch(() => ({ rollouts: [] }));
  page.replaceChildren(el("h1", "", "Deployments"), el("p", "lead", "Most apps deploy when you merge their deploy pull request: Argo CD syncs it, and Familiar watches until it runs healthy and tells the conversation. For an app set to deploy through Familiar, you approve a deployment by its exact effect; Familiar merges it, syncs the app, watches its health, and rolls back on its own if it fails."));
  for (const x of dep.suspensions) {
    const box = el("div", "suspended"); box.append(icon("shield"), el("span", "", "Deployments paused" + (x.scope === "*" ? " everywhere" : " for " + x.scope) + ": " + x.reason));
    const b = el("button", "primary", "Resume"); b.type = "button";
    b.onclick = () => decide(b, () => api("POST", "/api/deploy-suspensions/" + encodeURIComponent(x.scope) + "/resume", {}));
    box.append(b); page.append(box);
  }
  const body = el("div"); page.append(body);
  await renderReview(body, new Set(["deployments"]), true);
  // Deploys the owner merged, which Familiar watched (ADR-0021 §7).
  page.append(el("h2", "", "Deploys you merged"));
  if (!rollouts.length) page.append(el("p", "empty", "None watched yet. Familiar watches a deploy pull request that one of GIDEON's builds opened, once you merge it."));
  else {
    const t = el("table", "t");
    t.append(headRow(["when", "app", "change", "result"]));
    for (const w of rollouts.slice(0, 30)) {
      const ro = ROLLOUT_WORDS[w.outcome] || ROLLOUT_WORDS[""];
      const tr = el("tr", "click");
      tr.append(el("td", "", when(nsDate(w.created_ns))), el("td", "", w.app), el("td", "", firstSentence(w.objective).slice(0, 90)), el("td", "st " + ro.tone, ro.word));
      tr.onclick = () => { location.hash = "c=" + encodeURIComponent(w.conversation || w.build); };
      t.append(tr);
    }
    page.append(t);
  }
  page.append(el("h2", "", "Deploys through Familiar"));
  if (!dep.deployments.length) page.append(el("p", "empty", "No deployments yet."));
  else {
    const t = el("table", "t"); const head = el("tr");
    for (const h of ["when", "app", "change", "status", "detail"]) head.append(el("th", "", h));
    t.append(head);
    for (const d of dep.deployments.slice(0, 30)) {
      const tr = el("tr", "click");
      const tn = d.status === "succeeded" ? "ok" : (["failed", "rolled_back"].includes(d.status) ? "bad" : (d.status === "proposed" ? "you" : ""));
      tr.append(el("td", "", when(nsDate(d.updated_ns))), el("td", "", d.app), el("td", "", d.repo + " #" + d.pr_number), el("td", "st " + tn, DEP_WORDS[d.status] || d.status), el("td", "muted small", d.detail));
      tr.onclick = () => { location.hash = "c=" + encodeURIComponent(d.build); };
      t.append(tr);
    }
    page.append(t);
  }
  if (evidence.length) {
    page.append(el("h2", "", "Track record"), el("p", "muted small", "What Familiar's own records show for each deployable repository. Letting one deploy without asking you each time (standing authority) is your decision, made in the policy; any failure takes it back to asking."));
    const t2 = el("table", "t"); const nums = ["deployed", "rolled back", "failed", "refused (state moved)", "builds", "correction rounds"];
    t2.append(headRow(["repository", ...nums, "last failure"], nums));
    for (const x of evidence) {
      const tr = el("tr"); const dd = x.deployments || {};
      tr.append(el("td", "", x.repo), el("td", "n", String(dd.succeeded || 0)), el("td", "n", String(dd.rolled_back || 0)), el("td", "n", String(dd.failed || 0)),
        el("td", "n", String(x.precondition_refusals)), el("td", "n", String(x.builds)), el("td", "n", String(x.correction_rounds)),
        el("td", "", x.last_failure_ns ? when(nsDate(x.last_failure_ns)) : "never"));
      t2.append(tr);
    }
    page.append(t2);
  }
}

async function pageKnowledge(page) {
  const [{ knowledge }, { skills }] = await Promise.all([api("GET", "/api/knowledge"), api("GET", "/api/skills?status=approved")]);
  page.replaceChildren(el("h1", "", "Knowledge"), el("p", "lead", "What GIDEON keeps between conversations: notes you confirmed (decisions, facts, preferences) and skills you approved. Confirmed notes are in every later private conversation of their project; General notes are in every project's."));
  const add = el("details", "box"); add.append(el("summary", "", "Add a note"));
  const f = el("form", "bform");
  const pj = el("select"); pj.append(popt(SITE, "General (every project)")); for (const p of projects) if (p !== SITE) pj.append(popt(p)); if (project) pj.value = project;
  const kind = el("select"); for (const k of ["decision", "fact", "preference", "rejected", "question", "observation"]) kind.append(el("option", "", k));
  const cls = el("select"); for (const c of ["internal-private", "internal-shareable", "public"]) cls.append(el("option", "", c));
  const title = el("input"); title.maxLength = 200; title.required = true; title.placeholder = "Title";
  const body = el("textarea"); body.rows = 3; body.required = true; body.placeholder = "What";
  const why = el("textarea"); why.rows = 2; why.placeholder = "Why (optional)";
  const go = el("button", "primary", "Record"); go.type = "submit";
  f.append(el("label", "", "Project"), pj, el("label", "", "Kind"), kind, el("label", "", "Privacy"), cls, title, body, why, go);
  f.onsubmit = async (ev) => { ev.preventDefault(); try { await api("POST", "/api/knowledge", { project: pj.value, class: cls.value, kind: kind.value, title: title.value, body: body.value, rationale: why.value }); say("recorded"); route(); } catch (e) { say(e.message); } };
  add.append(f); page.append(add);
  const live = knowledge.filter((k) => (k.Status === "proposed" || k.Status === "accepted") && (inProject(k.Project) || k.Project === SITE));
  const byProj = new Map(); for (const k of live) { if (!byProj.has(k.Project)) byProj.set(k.Project, []); byProj.get(k.Project).push(k); }
  if (!live.length) page.append(el("p", "empty", "No notes yet."));
  for (const [p, ks] of byProj) {
    page.append(el("h2", "", p === SITE ? "General (every project)" : p));
    for (const k of ks) {
      const by = k.Source.startsWith("owner:") ? "you" : (k.Source.startsWith("import:") ? "site profile" : "GIDEON");
      const c = reviewCard(k.Kind, k.Title, (k.Status === "proposed" ? "to confirm" : "confirmed") + " · by " + by + " · " + (CLASS_WORDS[k.Class] || k.Class));
      const t = el("div", "rtext"); t.append(mdRender(k.Body)); c.append(t);
      if (k.Rationale) c.append(el("p", "rwhy", "Why: " + k.Rationale));
      const acts = k.Status === "proposed" ? [["Confirm", "accept", "primary"], ["Reject", "reject"]] : (k.Source.startsWith("import:") ? [] : [["Retract", "retract"]]);
      if (acts.length) c.append(actions(...acts.map(([label, action, cl]) => [label, () => api("POST", "/api/knowledge/" + k.ID + "/decide", { action }), cl])));
      page.append(c);
    }
  }
  page.append(el("h2", "", "Skills"));
  const sk = skills.filter((k) => inProject(k.project));
  if (!sk.length) page.append(el("p", "empty", "None yet: GIDEON proposes them from recurring work, and you approve each exact version."));
  for (const k of sk) {
    const c = reviewCard(k.kind, k.name + " v" + k.version, pname(k.project) + " · approved");
    c.append(el("p", "", k.summary));
    c.append(actions(["Revoke", async () => { if (!confirm("Revoke " + k.name + " v" + k.version + "? Work using it stops taking new actions.")) return; await api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/revoke", {}); }, "danger"]));
    page.append(c);
  }
}

async function pageScheduled(page) {
  const { responsibilities } = await api("GET", "/api/responsibilities");
  page.replaceChildren(el("h1", "", "Scheduled work"), el("p", "lead", "Responsibilities you defined in the policy: recurring reviews and checks GIDEON runs on its own, each within its own budget. They report; anything they propose still waits for you."));
  const xs = responsibilities.filter((r) => inProject(r.project));
  if (!xs.length) page.append(el("p", "empty", "None (responsibilities are defined in the policy)."));
  for (const r of xs) {
    const c = reviewCard(r.id, firstLine(r.objective), pname(r.project) + " · " + (CLASS_SHORT[r.context_class] || r.context_class) + " · " + cadence(r) + " · up to " + money(r.budget_usd) + " a run");
    if (r.runs.length) {
      const rows = el("div", "rows");
      for (const run of r.runs) {
        const rc = el("div", "rowcard"); const rt = el("div", "rt"); rt.append(el("strong", "", when(run.created)), el("span", "", (STATE_WORDS[run.state] || run.state) + " · $" + settled(run.spent_usd, run.held_usd).toFixed(2)
          + (["failed", "suspended", "blocked"].includes(run.state) && run.reason ? " · " + clip(firstSentence(run.reason), 140) : "")));
        rc.append(rt, pill(STATE_WORDS[run.state] || run.state, run.state === "completed" ? "ok" : (run.state === "failed" ? "bad" : "info"))); rc.onclick = () => { location.hash = "c=" + encodeURIComponent(run.id); }; rows.append(rc);
      }
      c.append(rows);
    }
    if (!r.suspended) c.append(actions(["Run now", async () => { const { id } = await api("POST", "/api/responsibilities/" + encodeURIComponent(r.id) + "/run", {}); say("started " + id); }, "primary"]));
    page.append(c);
  }
}

const mib = (b) => (b == null ? "–" : Math.round(b / 1048576) + " Mi");

// ---------- the site map: one entity's page, and search (ADR-0024 §3) ----------
let entityId = "";
// How a relation reads from each end.
const REL_OUT = { in: "In namespace", runs: "Runs image", mounts: "Mounts", selects: "Sends traffic to", routes: "Routes to",
  deploys: "Deploys", source: "Comes from repository", uses: "Uses storage class", reaches: "May reach" };
const REL_IN = { in: "Contains", runs: "Run by", mounts: "Mounted by", selects: "Gets traffic from service", routes: "Gets traffic from ingress",
  deploys: "Deployed by", source: "Source of", uses: "Used by", reaches: "May be reached from" };
const entityLink = (id, n) => { const a = el("a", "", n ? (n.namespace && n.kind !== "namespace" ? n.namespace + "/" : "") + n.name : id.replace(/^[a-z]+\//, "")); a.href = "#e=" + encodeURIComponent(id); return a; };

// relGroups: an entity's relations, grouped by how each reads from it.
function relGroups(id, relations) {
  const groups = new Map();
  for (const r of relations) {
    const out = r.from === id, other = out ? r.to : r.from;
    const word = (out ? REL_OUT : REL_IN)[r.rel] || r.rel;
    if (!groups.has(word)) groups.set(word, []);
    groups.get(word).push({ other, inferred: r.status === "inferred", evidence: r.evidence || "", stale: !!r.stale });
  }
  for (const xs of groups.values()) xs.sort((a, b) => a.other.localeCompare(b.other));
  return groups;
}

async function pageEntity(page) {
  const id = entityId;
  const { entity: e, relations, names, endorsed, familiar } = await api("GET", "/api/inventory/entity?id=" + encodeURIComponent(id));
  crumbs("Workspace", "Site", e.name);
  const head = el("div", "toolbar"); head.append(el("h1", "", e.name));
  page.replaceChildren(head);
  const what = [e.kind + (e.kind === "workload" && e.attrs && e.attrs.workload_kind ? " (" + e.attrs.workload_kind + ")" : "")];
  const lead = el("p", "lead"); lead.append(what.join(""));
  if (e.namespace) { lead.append(" in namespace "); lead.append(entityLink("namespace/" + e.namespace, { name: e.namespace, kind: "namespace" })); }
  lead.append(" · " + (e.stale ? "not seen in the latest collection" : "seen " + when(e.last_seen)) + (e.status === "inferred" ? " · inferred" : ""));
  page.append(lead);
  const cls = endorsed.filter((x) => x.key === "class");
  if (cls.length) page.append(el("p", "small", "Class: " + cls.map((x) => x.value + (x.subject === id ? "" : " (its namespace's)")).join(", ") + ". You confirmed this."));
  // Attributes, as the inventory read them (no Secrets or ConfigMaps are ever read).
  const attrs = Object.entries(e.attrs || {}).filter(([k]) => !k.startsWith("label:"));
  if (attrs.length) {
    page.append(el("h2", "", "What it is"));
    page.append(kvList(attrs.map(([k, v]) => [k.replace(/_/g, " "), typeof v === "object" ? el("code", "small", JSON.stringify(v)) : String(v)])));
  }
  if (familiar) page.append(familiarSection(familiar));
  if (e.kind === "namespace") {
    // A namespace's own map (ADR-0024 §3): drill-down from the overview.
    const m = await api("GET", "/api/inventory/graph?namespace=" + encodeURIComponent(e.name)).catch(() => null);
    if (m && m.nodes.length) { page.append(el("h2", "", "Map"), drawMap(m, "namespace"), el("p", "muted small", "Arrows read left to right; \u201cmay reach\u201d arrows are what network policies allow. Dashed: inferred from labels. Click anything to open it.")); }
  }
  const groups = relGroups(id, relations);
  page.append(el("h2", "", "Connections" + (relations.length ? " (" + relations.length + ")" : "")));
  if (!groups.size) page.append(el("p", "empty", "Nothing in the inventory connects to it."));
  for (const [word, xs] of groups) {
    const d = el("details", "relgroup"); d.open = xs.length <= 12;
    d.append(el("summary", "", word + " (" + xs.length + ")"));
    const ul = el("ul", "rels");
    for (const x of xs) {
      const li = el("li"); const n = names[x.other];
      li.append(el("span", "muted small", (n ? n.kind : x.other.split("/")[0]) + " "), entityLink(x.other, n));
      if (x.inferred) li.append(" ", pill("inferred", "info"));
      if (x.stale) li.append(" ", pill("not seen lately", "wait"));
      if (x.evidence) li.title = x.evidence;
      const port = (x.evidence.match(/ port (.+)$/) || [])[1];
      if (port) li.append(el("span", "muted small", " · " + port));
      ul.append(li);
    }
    d.append(ul); page.append(d);
  }
  page.append(el("p", "muted small", "From the latest inventory collection (every 6 hours). \"May reach\" is what a network policy allows, not traffic seen."));
}

// ---------- the site map's drawing (ADR-0024 §3) ----------
// A layered layout, left to right, drawn as SVG: no graph library. In the
// overview, namespaces sit in columns by dependency (a namespace that may
// reach another sits to its left); ones no policy connects sit apart. In a
// namespace's map the columns are fixed: Argo CD, ingress, service, workload,
// volume, storage, then everything outside the namespace.
const MAP_COLS = ["Argo CD", "Ingress", "Service", "Workload", "Storage", "Storage", "Outside"];

// overviewLayers: each connected namespace's column, by the longest chain of
// "may reach" ending at it (cycles stop after a bound); unconnected apart.
// Hubs, namespaces most others connect to (the ingress controller,
// monitoring, Familiar's own), take a "Shared" column of their own at the
// right and are left out of the layering, which they would otherwise tangle
// (seen on the site's data, 2026-12-19: three namespaces held 31 of 84 ends).
const HUB_DEGREE = 8;
function overviewLayers(nodes, edges) {
  const layer = new Map(), linked = new Set(), deg = new Map();
  for (const e of edges) { linked.add(e.from); linked.add(e.to); deg.set(e.from, (deg.get(e.from) || 0) + 1); deg.set(e.to, (deg.get(e.to) || 0) + 1); }
  const hubs = new Set([...deg].filter(([, d]) => d >= HUB_DEGREE).map(([id]) => id));
  const core = edges.filter((e) => !hubs.has(e.from) && !hubs.has(e.to));
  for (const n of nodes) if (linked.has(n.id) && !hubs.has(n.id)) layer.set(n.id, 0);
  for (let i = 0; i < nodes.length; i++) {
    let moved = false;
    for (const e of core) { const want = layer.get(e.from) + 1; if (want > layer.get(e.to) && want < 8) { layer.set(e.to, want); moved = true; } }
    if (!moved) break;
  }
  const last = Math.max(0, ...layer.values()) + 1;
  for (const h of hubs) layer.set(h, last);
  return { layer, hubs, shared: hubs.size ? last : -1, loose: nodes.filter((n) => !linked.has(n.id)) };
}

// routeEdges draws each arrow without crossing a box (owner, 2026-12-19:
// arrows ran through boxes). Boxes sit in rows of their columns (at: id ->
// {c, r}). An arrow between neighbouring columns curves across the gap; one
// that skips columns passes each column it crosses in a row of its own (the
// nearest free one, a new one below if need be), so maps grow downwards
// rather than tangle; one within a column bows out into the gap on its right
// and back. Backward arrows take lanes the same way, right to left. Returns
// the paths and how many rows the tallest column now has.
function routeEdges(edges, at, ncols, g) {
  const used = Array.from({ length: ncols }, () => new Set());
  for (const v of at.values()) used[v.c].add(v.r);
  const colX = (c) => g.PAD + c * (g.W + g.GX), yOf = (r) => g.TOP + r * (g.H + g.GY) + g.H / 2;
  const take = (c, want) => {
    for (let d = 0; d < 1000; d++) for (const r of d ? [want + d, want - d] : [want]) if (r >= 0 && !used[c].has(r)) { used[c].add(r); return r; }
    return used[c].size;
  };
  const span = (e) => { const a = at.get(e.from), b = at.get(e.to); return a && b ? Math.abs(a.c - b.c) : 0; };
  const paths = [];
  for (const e of [...edges].sort((x, y) => span(x) - span(y) || (x.from + x.to).localeCompare(y.from + y.to))) {
    const a = at.get(e.from), b = at.get(e.to);
    if (!a || !b || e.from === e.to) continue;
    let d;
    if (a.c === b.c) {
      const x = colX(a.c) + g.W, bow = Math.min(g.GX * 0.8, 30);
      d = "M" + x + " " + yOf(a.r) + " C" + (x + bow) + " " + yOf(a.r) + " " + (x + bow) + " " + yOf(b.r) + " " + x + " " + yOf(b.r);
    } else {
      const fwd = b.c > a.c, step = fwd ? 1 : -1, pts = [[fwd ? colX(a.c) + g.W : colX(a.c), yOf(a.r)]];
      for (let c = a.c + step; c !== b.c; c += step) {
        const y = yOf(take(c, Math.round(a.r + (b.r - a.r) * (c - a.c) / (b.c - a.c))));
        pts.push(fwd ? [colX(c), y] : [colX(c) + g.W, y], fwd ? [colX(c) + g.W, y] : [colX(c), y]);
      }
      pts.push([fwd ? colX(b.c) : colX(b.c) + g.W, yOf(b.r)]);
      d = "M" + pts[0][0] + " " + pts[0][1];
      for (let i = 1; i < pts.length; i++) {
        const [px, py] = pts[i - 1], [qx, qy] = pts[i];
        if (py === qy && Math.abs(qx - px) === g.W) d += " L" + qx + " " + qy; // straight through its lane
        else { const mx = (px + qx) / 2; d += " C" + mx + " " + py + " " + mx + " " + qy + " " + qx + " " + qy; }
      }
    }
    paths.push({ e, d });
  }
  const rows = Math.max(1, ...used.map((u) => (u.size ? Math.max(...u) + 1 : 0)));
  return { paths, rows };
}

const svg = (tag, attrs) => { const n = document.createElementNS(SVGNS, tag); for (const [k, v] of Object.entries(attrs || {})) n.setAttribute(k, v); return n; };
const gib = (mib) => mib >= 1024 ? (mib / 1024).toFixed(1) + " GiB" : mib + " MiB";

function drawMap(data, mode) {
  // Readable at the frame's width (owner, 2026-12-19: the first maps were
  // small): larger text, and a namespace's volumes and storage classes share
  // one column, so there are fewer to fit.
  const W = 176, H = 46, GX = mode === "namespace" ? 34 : 46, GY = 12, PAD = 16, TOP = 28;
  let cols = new Map(), loose = [], hubs = new Set(), shared = -1;
  if (mode === "overview") {
    const l = overviewLayers(data.nodes, data.edges); loose = l.loose; hubs = l.hubs; shared = l.shared;
    for (const n of data.nodes) if (l.layer.has(n.id)) { const c = l.layer.get(n.id); if (!cols.has(c)) cols.set(c, []); cols.get(c).push(n); }
  } else {
    for (const n of data.nodes) { const c = n.layer === 5 ? 4 : n.layer; if (!cols.has(c)) cols.set(c, []); cols.get(c).push(n); }
  }
  const keys = [...cols.keys()].sort((a, b) => a - b);
  const colOf = new Map(keys.map((k, i) => [k, i]));
  const at = new Map();
  for (const k of keys) {
    const xs = cols.get(k).sort((a, b) => (a.project || "").localeCompare(b.project || "") || a.name.localeCompare(b.name));
    xs.forEach((n, i) => at.set(n.id, { c: colOf.get(k), r: i }));
  }
  // Arrows to and from the Shared column aren't drawn (owner, 2026-12-19:
  // their lanes stacked the map tall): nearly every namespace has one, so each
  // hub box says how many it connects to, and its own page lists them.
  const hubLinks = new Map();
  for (const e of data.edges) for (const h of [e.from, e.to]) if (hubs.has(h)) hubLinks.set(h, (hubLinks.get(h) || 0) + 1);
  const drawn = data.edges.filter((e) => !hubs.has(e.from) && !hubs.has(e.to));
  const routed = routeEdges(drawn, at, keys.length, { W, H, GX, GY, PAD, TOP });
  const pos = new Map([...at].map(([id, v]) => [id, { x: PAD + v.c * (W + GX), y: TOP + v.r * (H + GY) }]));
  const width = PAD * 2 + Math.max(1, keys.length) * W + Math.max(0, keys.length - 1) * GX;
  const height = TOP + routed.rows * (H + GY) + PAD;
  // Fits its frame (scaled down, never up); a narrow screen scrolls instead
  // of shrinking the text past reading.
  const s = svg("svg", { viewBox: "0 0 " + width + " " + height, width: "100%", class: "sitemap", role: "img", "aria-label": mode === "overview" ? "Site map" : "Namespace map" });
  s.style.maxWidth = width + "px"; s.style.minWidth = Math.min(width, Math.max(640, Math.round(width * 0.8))) + "px";
  const defs = svg("defs"); const mk = svg("marker", { id: "arrow-" + mode, viewBox: "0 0 10 10", refX: "9", refY: "5", markerWidth: "6", markerHeight: "6", orient: "auto-start-reverse" });
  mk.append(svg("path", { d: "M0 0L10 5L0 10z", class: "arrowhead" })); defs.append(mk); s.append(defs);
  if (mode === "namespace") for (const k of keys) { const t = svg("text", { x: PAD + colOf.get(k) * (W + GX), y: 14, class: "colhead" }); t.textContent = MAP_COLS[k] || ""; s.append(t); }
  if (shared >= 0) { const t = svg("text", { x: PAD + colOf.get(shared) * (W + GX), y: 14, class: "colhead" }); t.textContent = "Shared"; s.append(t); }
  for (const { e, d } of routed.paths) {
    const p = svg("path", { d, class: "edge rel-" + e.rel + (e.inferred ? " inferred" : "") + (hubs.has(e.from) || hubs.has(e.to) ? " hub" : ""), "marker-end": "url(#arrow-" + mode + ")" });
    const tt = svg("title"); tt.textContent = (REL_OUT[e.rel] || e.rel).toLowerCase() + (e.count > 1 ? " (" + e.count + " rules)" : "") + (e.ports && e.ports.length ? " · " + e.ports.join(", ") : "");
    p.append(tt); s.append(p);
  }
  for (const n of data.nodes) {
    const at = pos.get(n.id); if (!at) continue;
    const g = svg("g", { class: "node kind-" + n.kind + (n.peer ? " peer" : ""), transform: "translate(" + at.x + " " + at.y + ")", tabindex: "0", role: "link" });
    g.append(svg("rect", { width: W, height: H, rx: 8 }));
    const t1 = svg("text", { x: 10, y: 19, class: "n1" }); t1.textContent = n.name.length > 19 ? n.name.slice(0, 18) + "…" : n.name;
    const sub = mode === "overview" ? (hubLinks.has(n.id) ? hubLinks.get(n.id) + " connections (not drawn)" : (n.workloads ? n.workloads + " workload" + (n.workloads > 1 ? "s" : "") + (n.memory_mib ? " · " + gib(n.memory_mib) : "") : "no workloads") + (n.outside ? " · ↗" + n.outside : ""))
      : n.kind + (n.peer && n.namespace ? " · " + n.namespace : "");
    const t2 = svg("text", { x: 10, y: 36, class: "n2" }); t2.textContent = sub.length > 29 ? sub.slice(0, 28) + "…" : sub;
    const tt = svg("title"); tt.textContent = n.name + (n.project ? " · project " + n.project : "") + (n.outside ? " · may reach " + n.outside + " outside name" + (n.outside > 1 ? "s" : "") : "");
    g.append(tt, t1, t2);
    const go = () => { location.hash = "e=" + encodeURIComponent(n.id); };
    g.addEventListener("click", go); g.addEventListener("keydown", (ev) => { if (ev.key === "Enter") go(); });
    s.append(g);
  }
  const box = el("div", "mapbox"); box.append(s);
  if (loose.length) {
    const p = el("p", "muted small", "No network policy connects these: ");
    loose.sort((a, b) => a.name.localeCompare(b.name)).forEach((n, i) => { if (i) p.append(", "); p.append(entityLink(n.id, { name: n.name, kind: "namespace" })); });
    box.append(p);
  }
  return box;
}

// familiarSection: Familiar's side of what runs here (ADR-0024 §2–§3): the
// project, its repositories, and Familiar's recent builds and deploys.
function familiarSection(f) {
  const box = el("section", "box familiar");
  const h = el("p"); h.append(el("strong", "", "Familiar project: " + f.project), el("span", "muted small", " · Argo CD app " + f.app));
  box.append(h);
  const repos = el("p", "small"); repos.append("Repositories: ");
  f.repos.forEach((r, i) => { if (i) repos.append(", "); repos.append(el("span", "mono", r.upstream.replace(/^[a-z]+:/, "")), el("span", "muted", r.role === "deploy" ? " (deploys it)" : "")); });
  box.append(repos);
  if (f.builds.length) {
    box.append(el("p", "small muted", "Recent builds"));
    const ul = el("ul", "rels");
    for (const b of f.builds) {
      const li = el("li"); const a = el("a", "", firstSentence(b.objective).slice(0, 80)); a.href = "#c=" + encodeURIComponent(b.assignment);
      const st = b.pr_url && b.state === "completed" ? prStage(b) : { word: BUILD_WORDS[b.state] || b.state, tone: b.state === "failed" ? "bad" : "info" };
      li.append(a, " ", pill(st.word, st.tone), el("span", "muted small", " · " + when(nsDate(b.created_ns)))); ul.append(li);
    }
    box.append(ul);
  }
  if (f.rollouts.length) {
    box.append(el("p", "small muted", "Deploys you merged"));
    const ul = el("ul", "rels");
    for (const w of f.rollouts) {
      const ro = ROLLOUT_WORDS[w.outcome] || ROLLOUT_WORDS[""];
      const li = el("li"); const a = el("a", "", firstSentence(w.objective).slice(0, 80)); a.href = "#c=" + encodeURIComponent(w.conversation || w.build);
      li.append(a, " ", pill(ro.word, ro.tone || "info"), el("span", "muted small", " · " + when(nsDate(w.created_ns)))); ul.append(li);
    }
    box.append(ul);
  }
  return box;
}

// Search the inventory by name (ADR-0024 §3), on the Site page.
function siteSearch() {
  const box = el("div", "sitesearch"); const input = el("input"); input.type = "search"; input.placeholder = "Find something in the site: a namespace, workload, image, host…";
  input.setAttribute("aria-label", "Search the site inventory");
  const out = el("div", "rows"); let timer = null, seq = 0;
  input.oninput = () => {
    clearTimeout(timer);
    const q = input.value.trim(); const my = ++seq;
    if (q.length < 2) { out.replaceChildren(); return; }
    timer = setTimeout(async () => {
      const { entities } = await api("GET", "/api/inventory?q=" + encodeURIComponent(q) + "&limit=40").catch(() => ({ entities: [] }));
      if (my !== seq) return;
      out.replaceChildren(...entities.map((x) => {
        const r = el("a", "rowcard"); r.href = "#e=" + encodeURIComponent(x.id);
        const rt = el("div", "rt"); rt.append(el("strong", "", x.name), el("span", "", x.kind + (x.namespace ? " · " + x.namespace : "") + (x.stale ? " · not seen lately" : "")));
        r.append(rt); return r;
      }));
      if (!entities.length) out.append(el("p", "empty", "Nothing matches."));
    }, 250);
  };
  box.append(input, out);
  return box;
}

async function pageSite(page) {
  page.replaceChildren(el("h1", "", "Site"), el("p", "lead", "What Familiar observed about the site, and the right-sizing it proposes. Observation and proposals only: nothing here changes the cluster."), siteSearch());
  // The overview (ADR-0024 §3, owner: overview first, then drill down).
  const ov = await api("GET", "/api/inventory/graph").catch(() => null);
  if (ov && ov.nodes.length) page.append(el("h2", "", "Site map"), el("p", "muted small", "One box per namespace (workloads and memory requested; ↗ outside names it may reach). An arrow is a network policy letting one namespace reach another; click a namespace for its own map."), drawMap(ov, "overview"));
  const [{ collections }, { days }, rep, drift] = await Promise.all([api("GET", "/api/inventory/collections"),
    api("GET", "/api/resources/collections"), api("GET", "/api/resources/rightsizing?action=increase,decrease"), api("GET", "/api/inventory/drift")]);
  const c = collections[0];
  const tiles = el("div", "tiles");
  // Counts, not links (owner, 2026-12-19), except unclassified namespaces,
  // which leads to the list that needs the owner.
  const tile = (num, lbl, go) => {
    const t = el(go ? "button" : "div", "tile" + (go ? "" : " stat")); t.append(el("span", "num", String(num)), el("span", "lbl", lbl));
    if (go) { t.type = "button"; t.onclick = go; } tiles.append(t);
  };
  const unc = drift.unclassified_namespaces.length;
  tile(c ? c.entities : 0, "inventory entities"); tile(c ? c.relations : 0, "relations");
  tile(unc, "namespaces unclassified", unc ? () => $("unclassified").scrollIntoView({ behavior: "smooth", block: "center" }) : null);
  tile(days.filter((d) => d.status === "complete" && d.kind === "workload").length, "days of resource history");
  page.append(tiles);
  page.append(el("h2", "", "Inventory"), el("p", "", c ? (c.entities + " entities, " + c.relations + " relations, " + c.unknown.length + " unknown · " + (c.complete ? "complete" : "partial: " + c.kinds.length + " kinds read") + " · " + when(c.started) + " · " + c.source) : "No collection yet (scripts/inventory-collect.py)."));
  page.append(el("p", "muted", drift.endorsed_but_missing.length + " endorsed but missing · " + drift.endorsed_but_stale.length + " endorsed but stale"));
  if (unc) {
    const u = el("div", "box"); u.id = "unclassified";
    u.append(el("strong", "", unc + " namespace" + (unc > 1 ? "s aren't" : " isn't") + " classified yet"),
      // Unclassified = no criticality or management fact (controller.Drift), not a
      // data class: the old text sent GIDEON looking for a field it can't set (2026-12-20).
      el("p", "muted small", "These have no criticality (how much it matters if they break) or management setting (whether GIDEON may propose changes there) yet. Both shape GIDEON's right-sizing and maintenance proposals. Ask GIDEON to propose them; you confirm each one under Needs you on Home. Familiar's own namespaces are listed here but hidden from GIDEON: set those yourself."),
      el("p", "small mono", drift.unclassified_namespaces.join(", ")));
    page.append(u);
  }
  if (modelClasses.length) page.append(el("h2", "", "Models"), el("p", "muted", "Which version of each model new work uses. Work already started keeps its own."), modelsBox());
  page.append(el("h2", "", "Right-sizing (" + rep.from + " to " + rep.to + ")"),
    el("p", "", Object.entries(rep.summary.actions || {}).map(([k, v]) => v + " " + k).join(", ") + " · requests freed " + mib(rep.summary.requests_freed_bytes) + ", added " + mib(rep.summary.requests_added_bytes) + " · " + rep.summary.note),
    el("p", "muted", "Physical: " + (rep.summary.physical_check || "no cluster aggregates yet")));
  if (rep.proposals.length) {
    const t = el("table", "t"); const nums = ["request now", "next step", "target", "p99 / max", "coverage"];
    t.append(headRow(["workload", "container", "action", ...nums, "why"], nums));
    for (const p of rep.proposals) {
      const tr = el("tr");
      tr.append(el("td", "", p.workload.replace(/^workload\//, "")), el("td", "", p.container), el("td", "", p.action + (p.owner_review ? " (review)" : "")),
        el("td", "n", mib(p.current_bytes)), el("td", "n", mib(p.proposed_bytes)), el("td", "n", mib(p.target_bytes)),
        el("td", "n", mib(p.stats.p99) + " / " + mib(p.stats.max)), el("td", "n", Math.round(p.stats.coverage * 100) + "%"), el("td", "why", p.reasons.join("; ")));
      t.append(tr);
    }
    const wrap = el("div", "tscroll"); wrap.append(t); page.append(wrap);
  }
  const pt = await api("GET", "/api/resources/patches");
  page.append(el("h2", "", "Patches (" + pt.patches.length + ", rendered from the report; nothing applies them)"));
  for (const p of pt.patches) {
    const d = el("details", "box"); d.append(el("summary", "", p.workload.replace(/^workload\//, "") + " · " + p.container + ": " + (p.current || "unset") + " → " + p.request + (p.app ? " · app " + p.app : "")));
    for (const n of p.notes || []) d.append(el("p", "muted", n));
    d.append(el("pre", "out", p.yaml)); page.append(d);
  }
  if (pt.skipped.length) page.append(el("p", "muted", "Not rendered: " + pt.skipped.join("; ")));
}

// ---------- waiting for you: everything that needs the owner ----------

// A next step GIDEON proposed in a conversation (ADR-0021 §4–§5).
function stepCard(p) {
  const changes = p.kind === "changes";
  const c = reviewCard(changes ? "Changes" : (p.kind === "tag" ? "Release tag" : "Your action"), reveal(p.title), "suggested " + when(nsDate(p.created_ns)) + " in " + p.conversation);
  if (p.why) c.append(el("p", "rwhy", reveal(p.why)));
  // GIDEON's text, shown as it is (red-team 2026-12-20, as for diffs: F-3).
  const hidden = hiddenCount(p.title) + hiddenCount(p.why) + hiddenCount(p.body);
  if (hidden) c.append(el("div", "cutnote", "This contains " + hidden + " invisible or text-reordering characters, marked ⟦U+…⟧. Check what they do before you act on it."));
  if (p.kind === "tag") {
    const facts = el("ul", "dfacts"), li = el("li"), a = el("a", "", p.build); a.href = "#c=" + encodeURIComponent(p.build);
    li.append("Creates the tag " + p.body + " on commit " + String(p.commit || "").slice(0, 12) + ", the merge of build ", a, "'s pull request.");
    facts.append(li, el("li", "", "Nothing else: no other tag or branch changes. The repository's release (its image) starts from the tag."));
    c.append(facts);
    c.append(actions(["Create the tag", async () => { const out = await api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "approve" }); say("tagged: " + out.build); }, "amber"],
      ["Reject", () => api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "reject" })]));
    return c;
  }
  if (changes) {
    const to = el("p", "muted small"); const a = el("a", "", p.build); a.href = "#c=" + encodeURIComponent(p.build);
    to.append("To the pull request of build ", a, ". A follow-up build makes these changes on the same branch:"); c.append(to);
    const text = el("textarea"); text.rows = 5; text.value = p.body; c.append(text);
    const budget = el("input"); budget.type = "number"; budget.step = "0.5"; budget.min = "0.5"; budget.value = "3"; budget.className = "narrow";
    const lab = el("label", "rbudget", "Spend limit (USD) "); lab.append(budget);
    const acts = actions(["Start the changes", async () => {
      const out = await api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "approve", body: text.value, budget_usd: parseFloat(budget.value) });
      say("changes started: " + out.build);
    }, "amber"], ["Reject", () => api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "reject" })]);
    acts.prepend(lab); c.append(acts);
  } else {
    c.append(el("pre", "mono", reveal(p.body)));
    c.append(actions(["I've done it", () => api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "done" }), "primary"],
      ["Dismiss", () => api("POST", "/api/thread-proposals/" + p.id + "/decide", { decision: "reject" })]));
  }
  return c;
}

// endedWords: how a finished assignment ended, in the owner's terms. A
// conversation the owner ended is ended, not cancelled (2026-12-19); one
// closed after the approval's lifetime says so.
function endedWords(st, reason, conversation) {
  const r = reason || "";
  if (st === "completed") return { word: "Done", ok: true };
  if (st === "cancelled" && conversation && /^(ended by the owner|cancelled by owner)$/.test(r)) return { word: "Ended by you", ok: true, quiet: true };
  if (st === "cancelled" && r.startsWith("expired: ")) return { word: "Closed after " + r.replace(/^expired: no owner action for /, "") + " without your input", ok: true, quiet: true };
  if (st === "cancelled") return { word: "Cancelled", ok: false };
  return { word: "Ended: " + (STATE_WORDS[st] || st), ok: false };
}

// threadChanges groups a thread's builds into changes (ADR-0023 §3): a build
// with its follow-ups and retries, oldest first. A change's stage is the
// furthest it got: deployed, released, merged (by any of its builds), or its
// newest build's stage.
function threadChanges(builds, forge) {
  const byId = new Map(builds.map((b) => [b.assignment, b]));
  const root = (b) => { let r = b; for (let i = 0; i < 50; i++) { const p = byId.get(r.follows || r.retry_of); if (!p) break; r = p; } return r; };
  const groups = new Map();
  for (const b of builds) { const r = root(b).assignment; if (!groups.has(r)) groups.set(r, []); groups.get(r).push(b); }
  const out = [];
  for (const [r, bs] of groups) {
    const kinds = new Set(bs.flatMap((b) => [...(forge.get(b.assignment) || [])]));
    const merged = new Set(bs.filter((b) => b.merged && b.pr_url).map((b) => b.pr_url));
    const mb = bs.filter((b) => b.merged).pop(), last = bs[bs.length - 1];
    let stage;
    if (kinds.has("deploy_unhealthy")) stage = { word: "deployed · not healthy", tone: "bad" };
    else if (kinds.has("deployed")) stage = { word: "deployed · healthy", tone: "ok", done: true };
    else if (kinds.has("release_failed")) stage = { word: "release failed", tone: "bad" };
    else if (kinds.has("released")) stage = { word: "released", tone: "ok", done: true }; // its deploy is a change of its own
    else if (mb) stage = prStage(mb);
    else stage = threadStage(last);
    // Merged with its checks passing after the merge, and nothing after it in
    // the thread: done, unless a release was expected and never seen.
    const later = builds.some((b) => b.follows === mb?.assignment || b.retry_of === mb?.assignment);
    if (!stage.done && mb && mb.base_verdict === "passed" && !later && !kinds.has("release_not_seen")) stage = { ...stage, done: true };
    out.push({ title: firstSentence(byId.get(r).objective).slice(0, 90), builds: bs, stage, merged });
  }
  return out;
}

// threadStage says where a build of a conversation's thread is (ADR-0021 §1).
function threadStage(b) {
  if (b.state !== "completed") return { word: STATE_WORDS[b.state] || b.state, tone: ["failed", "cancelled"].includes(b.state) ? "bad" : "wait" };
  if (!b.pr_url) return { word: "done", tone: "ok" };
  return prStage(b);
}

// prStage: a completed build's pull request as the watcher last saw it.
function prStage(b) {
  if (b.merged) return b.base_verdict === "failed" ? { word: "merged · checks failed", tone: "bad" } : { word: b.base_verdict === "passed" ? "merged · checks passed" : "merged", tone: "ok" };
  if (b.head_verdict === "failed") return { word: "pull request · checks failed", tone: "bad" };
  return { word: b.head_verdict === "passed" ? "pull request · checks passed" : "pull request open", tone: b.head_verdict === "passed" ? "ok" : "wait" };
}

// touches: what deploying an app touches (ADR-0024 §4, owner: on the cards
// from the start), worked out by the control plane from the inventory, not
// from GIDEON's description. Filled in when it arrives.
function impactText(im) {
  const n = (k, one, many) => { const c = im.counts[k] || 0; return c ? c + " " + (c > 1 ? many : one) : ""; };
  const parts = [n("workload", "workload", "workloads"), n("pvc", "volume", "volumes"), n("service", "service", "services"), n("ingress", "ingress", "ingresses")].filter(Boolean);
  const lines = ["Namespace" + (im.namespaces.length > 1 ? "s " : " ") + im.namespaces.join(", ") + ": " + (parts.join(", ") || "nothing else listed") +
    (im.workloads.length ? " (" + im.workloads.map((w) => w.split("/").pop()).slice(0, 6).join(", ") + (im.workloads.length > 6 ? ", …" : "") + ")" : "") + "."];
  lines.push(im.dependents.length ? "Outside it, these may reach in, so they may depend on it: " + im.dependents.slice(0, 8).join(", ") + (im.dependents.length > 8 ? ", …" : "") + "."
    : "No network policy lets anything outside it reach in. That isn't proof nothing does: without a policy limiting who reaches in, anything in the cluster can.");
  if (im.reaches.length) lines.push("It may reach: " + im.reaches.slice(0, 8).join(", ") + (im.reaches.length > 8 ? ", …" : "") + ".");
  return lines;
}
function touches(query) {
  const box = el("div", "touches"); box.append(el("strong", "small", "What deploying this touches"), el("p", "muted small", "…"));
  api("GET", "/api/inventory/impact?" + query).then(({ impact, why }) => {
    if (!impact) { box.replaceChildren(el("strong", "small", "What deploying this touches"), el("p", "muted small", "Not known: " + (why || "no inventory for it") + ".")); return; }
    const ul = el("ul", "small"); for (const l of impactText(impact)) ul.append(el("li", "", l));
    const a = el("a", "small", "Open " + impact.app + "'s map →"); a.href = "#e=" + encodeURIComponent("namespace/" + (impact.namespaces[0] || ""));
    box.replaceChildren(el("strong", "small", "What deploying this touches"), ul, el("span", "muted small", "From the inventory collected " + when(impact.collected) + ". "), a);
  }).catch(() => box.remove());
  return box;
}

function reviewCard(kind, title, meta) {
  const c = el("section", "rcard"); const h = el("div", "rhead");
  h.append(el("span", "rkind", kind)); if (title) h.append(el("strong", "", title)); if (meta) h.append(el("span", "muted small", meta));
  c.append(h); return c;
}
function actions(...pairs) {
  const row = el("div", "ractions");
  for (const [label, fn, cls] of pairs) { const b = el("button", cls || "", label); b.type = "button"; b.onclick = async () => { b.disabled = true; try { await fn(); } catch (e) { say(e.message); } await refreshAll(); route(); }; row.append(b); }
  return row;
}
// accessCard: a request to see another project (ADR-0025), pending (decide)
// or approved (remove). side: the conversation's own column, which doesn't
// link back to it.
function accessCard(r, side) {
  const pending = r.status === "pending";
  const c = side ? el("div", "change") : reviewCard("Access", "May GIDEON see " + pname(r.project) + "?", "asked " + when(nsDate(r.created_ns)));
  if (side) { const hd = el("div", "chead"); hd.append(el("strong", "", pname(r.project) + " "), pill(pending ? "waiting for you" : "can see", pending ? "wait" : "ok")); c.append(hd); }
  if (pending && r.why) { const p = el("p", "small"); p.append(el("strong", "", "Why: "), reveal(r.why)); c.append(p); }
  if (pending && hiddenCount(r.why)) c.append(el("div", "cutnote", "GIDEON's reason contains " + hiddenCount(r.why) + " invisible or text-reordering characters, marked ⟦U+…⟧."));
  if (pending && r.detail) c.append(el("p", "small pre", r.detail));
  if (!side) { const a = el("a", "small", "Open the conversation →"); a.href = "#c=" + encodeURIComponent(r.conversation); c.append(a); }
  const go = (path, body) => api("POST", "/api/access-requests/" + encodeURIComponent(r.id) + path, body);
  c.append(pending
    ? actions(["Approve", () => go("/decide", { approve: true }), "primary"], ["Decline", () => go("/decide", { approve: false })])
    : actions(["Remove access", () => go("/remove", {}), "danger"]));
  return c;
}
function explain(...ps) { const ex = el("div", "rexplain"); for (const p of ps) ex.append(el("p", "", p)); return ex; }

// A build GIDEON proposed, to edit and approve: on Home and in its conversation.
function buildProposalCard(p) {
  const repo = repos.find((r) => r.id === p.repo);
  const pub = repo && repo.context_class === "public";
  const c = reviewCard("Build", p.repo + (pub ? " (public)" : ""), "suggested " + when(nsDate(p.created_ns)) + " in " + p.conversation);
  const obj = el("textarea"); obj.rows = 3; obj.value = p.objective;
  const crit = el("textarea"); crit.rows = 4; crit.value = p.criteria;
  const cmds = el("textarea", "mono"); cmds.rows = Math.max(2, p.verify.length); cmds.value = p.verify.join("\n");
  const budget = el("input"); budget.type = "number"; budget.step = "0.5"; budget.min = "0.5"; budget.value = "3"; budget.className = "narrow";
  const cost = el("p", "small muted"); cost.hidden = true;
  api("GET", "/api/spend").then((s) => {
    const e = estimateOf(s, p.repo, p.objective); if (!e.text) return;
    if (budget.value === "3") budget.value = String(e.limit); // not if the owner already typed one
    cost.textContent = e.text; cost.hidden = false;
  }).catch(() => {});
  // Proposed in a higher class than the build's (red-team 2026-12-20, C2):
  // approving releases the text, and the card says so before the text.
  const rank = { public: 0, "internal-shareable": 1, "internal-private": 2 };
  if (repo && rank[p.conversation_class] > rank[repo.context_class]) {
    c.append(el("div", "cutnote", "Proposed in a " + CLASS_SHORT[p.conversation_class] + " conversation. This build is " + CLASS_SHORT[repo.context_class]
      + ": approving releases the text below into it" + (pub ? " and its public pull request" : "") + ". Check it holds no site details."));
  }
  c.append(el("label", "", "What to change (the first sentence titles the pull request)"), obj, el("label", "", "Success criteria"), crit,
    el("label", "", "Checks the independent verifier runs, one per line, in order"), cmds);
  if (repo && repo.watch_app) {
    c.append(touches("repo=" + encodeURIComponent(p.repo)));
    // A deploy that runs a migration can't be undone without a backup (2026-12-20: none was raised).
    c.append(el("p", "small muted", "If this release changes the database (a migration), take a backup before you merge the deploy: going back afterwards means restoring it."));
  }
  const lab = el("label", "rbudget", "Spend limit (USD) "); lab.append(budget);
  const acts = actions(["Approve and build", async () => {
    const out = await api("POST", "/api/build-proposals/" + p.id + "/decide", { approve: true, objective: obj.value, criteria: crit.value,
      verify: cmds.value.split("\n").map((x) => x.trim()).filter(Boolean), budget_usd: parseFloat(budget.value) });
    say("build started: " + out.build);
  }, "amber"], ["Reject", () => api("POST", "/api/build-proposals/" + p.id + "/decide", { approve: false })]);
  acts.prepend(lab); c.append(cost, acts);
  return c;
}

// estimateOf: what builds like this one have cost, the limit that leaves room
// for the dearest of them, and whether the month's budget has room.
const RELEASE_RE = /^\s*(prepare (the )?)?(release|deploy)\b/i; // as the control plane's IsRelease
function estimateOf(s, repo, objective) {
  const release = RELEASE_RE.test(objective || "");
  const c = (s.builds || []).find((b) => b.repo === repo && b.release === release);
  const left = s.budget_usd > 0 ? Math.max(0, s.budget_usd - s.spent_usd) : null;
  const month = left === null ? "" : " " + money(left) + " of this month's " + money(s.budget_usd) + " is left.";
  if (!c) return { text: month ? "No finished build like this to estimate from yet." + month : "", limit: 3 };
  const what = release ? "release and deploy builds" : "changes";
  const seen = c.builds === 1 ? "The last build like this here cost " + money(c.typical_usd) + "."
    : "The last " + c.builds + " " + what + " here cost " + money(c.low_usd) + " to " + money(c.high_usd) + ", usually about " + money(c.typical_usd) + ".";
  const over = left !== null && c.typical_usd > left ? " This one would probably go over." : "";
  return { text: seen + month + over, limit: Math.min(100, Math.max(3, Math.ceil(c.high_usd * 1.25))) };
}

// monthLine: this month's spending for Home.
function monthLine(s) {
  if (!(s.budget_usd > 0)) return s.spent_usd > 0 ? { text: money(s.spent_usd) + " spent on models this month", frac: 0 } : null;
  const left = s.budget_usd - s.spent_usd, frac = Math.min(1, s.spent_usd / s.budget_usd);
  const day = new Date(s.resets).toLocaleDateString(undefined, { month: "long", day: "numeric", timeZone: "UTC" });
  return { frac, text: left > 0 ? money(left) + " of " + money(s.budget_usd) + " left for models until " + day
    : "This month's " + money(s.budget_usd) + " for models is used up (" + money(s.spent_usd) + " spent). It starts over on " + day };
}

// renderReview draws the sections that wait for the owner (all, or those in
// only); quiet: no "nothing waiting" line when a section is empty.
async function renderReview(body, only, quiet) {
  const want = (s) => !only || only.has(s);
  const [{ releases }, { approvals }, { knowledge }, { endorsements }, { endorsements: accepted }, { proposals }, { deployments }, { skills }, { proposals: steps }] = await Promise.all([
    api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending"), api("GET", "/api/knowledge?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=proposed"), api("GET", "/api/inventory/endorsements?status=accepted"),
    api("GET", "/api/build-proposals?status=pending"), api("GET", "/api/deployments?status=proposed"), api("GET", "/api/skills?status=proposed"),
    api("GET", "/api/thread-proposals?status=pending")]);
  const { requests: access } = await api("GET", "/api/access-requests?status=pending").catch(() => ({ requests: [] }));
  const offers = modelClasses.filter((c) => c.offer);
  body.replaceChildren();
  const n = [want("models") && offers.length, want("access") && access.length, want("skills") && skills.length, want("deployments") && deployments.length, want("proposals") && proposals.length, want("steps") && steps.length, want("releases") && releases.length,
    want("approvals") && (approvals || []).length, want("knowledge") && knowledge.length, want("endorsements") && endorsements.length].filter(Boolean).length;
  if (!n) { if (!quiet) body.append(el("p", "empty", "Nothing is waiting for you.")); return; }

  if (want("models") && offers.length) {
    body.append(el("h2", "", "New models"), explain("A newer version of a model GIDEON uses is ready here. Nothing changes until you choose."));
    for (const c of offers) body.append(modelCard(c));
  }

  if (want("deployments") && deployments.length) {
    body.append(el("h2", "", "Deployments to approve"), explain("A change GIDEON built has passed its independent check. Approving lets Familiar merge exactly this pull request and update the running app to it: nothing more, and only if nothing has changed since you looked.",
      "If the app isn't healthy afterwards, Familiar puts the previous version back on its own, stops deploying to this app until you resume, and opens a pull request undoing the change for you to review."));
    for (const d of deployments) {
      const c = reviewCard("Deployment", d.repo + " → " + d.app, "verified " + when(nsDate(d.created_ns)) + " · expires " + when(nsDate(d.expires_ns)));
      const facts = el("ul", "dfacts");
      const pr = el("a", "", "pull request #" + d.pr_number); pr.href = d.pr_url; pr.target = "_blank"; pr.rel = "noopener";
      const li = el("li"); li.append("Merges ", pr, " into " + d.base_branch + " (now at " + d.base_head.slice(0, 7) + "), only at the checked commit " + d.head.slice(0, 7) + ".");
      facts.append(li, el("li", "", "Updates the app " + d.app + " to the merged commit (nothing is deleted)."),
        el("li", "", "Counts as done only after " + Math.round(d.observe_ns / 6e10) + " minutes healthy at that commit."));
      c.append(facts, touches("app=" + encodeURIComponent(d.app)));
      const dinfo = diffInfo(d.diff_info);
      const det = el("details"); det.open = d.diff.length < 4000;
      det.append(el("summary", "", changeSummary(d, dinfo)), el("pre", "diff", reveal(d.diff) || "(no diff available)"));
      const note = cutNotice(dinfo, diffFiles(d.diff, dinfo), d.pr_url);
      if (note) c.append(note);
      if (hiddenCount(d.diff)) c.append(el("div", "cutnote", "This change contains " + hiddenCount(d.diff) + " invisible or text-reordering characters, marked ⟦U+…⟧ in it."));
      c.append(det, el("p", "muted small", "Approval covers exactly this: " + d.fingerprint.slice(0, 19) + "…"));
      const open = el("a", "", "Open the build and its deployment panel →"); open.href = "#c=" + encodeURIComponent(d.build); c.append(open);
      c.append(actions(["Approve and deploy", () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: true, fingerprint: d.fingerprint }), "primary"],
        ["Reject", () => api("POST", "/api/deployments/" + d.id + "/decide", { approve: false, fingerprint: d.fingerprint }), "danger"]));
      body.append(c);
    }
  }

  if (want("proposals") && proposals.length) {
    body.append(el("h2", "", "Builds to approve"), explain("GIDEON suggests a code change it could make for you. If you approve, a builder works on it alone in a sandbox, an independent check runs the commands below on its result, and if they pass you get a pull request to review. Nothing is merged without you.",
      "Edit anything before approving. For a public repository the objective and success criteria appear in the public pull request, so check they hold nothing private. Rejecting is safe: nothing runs."));
    for (const p of proposals) body.append(buildProposalCard(p));
  }

  if (want("access") && access.length) {
    body.append(el("h2", "", "Requests to see another project"), explain("GIDEON asks to read another of your projects in one conversation, usually because you referred to work done there.",
      "Approving lets that conversation alone read what the card lists until it ends; you can remove it sooner from the conversation's side column. It can't change anything in that project."));
    for (const r of access) body.append(accessCard(r));
  }

  if (want("steps") && steps.length) {
    body.append(el("h2", "", "Next steps GIDEON proposes"), explain("Something happened to a pull request one of GIDEON's builds opened, and it suggests what to do next.",
      "Changes: approving starts a follow-up build on the same pull request, and the same checks run again; edit the text first if you like. Your actions: a change only you can make, written out exactly; mark it done once you have made it."));
    for (const p of steps) body.append(stepCard(p));
  }

  if (want("skills") && skills.length) {
    body.append(el("h2", "", "Skills to review"), explain("GIDEON noticed work that recurs and wrote down how to do it. Approved, this exact version is available to every later conversation and run in the project, without asking you each time.",
      "A skill is guidance, not permission: it can only narrow what a task may do (to the actions listed), never add to it. You can revoke a version at any time; work using it then stops taking new actions."));
    for (const k of skills) {
      const c = reviewCard(k.kind, k.name + " v" + k.version, pname(k.project) + " · proposed " + when(nsDate(k.created_ns)));
      c.append(el("p", "", k.summary));
      const t = el("div", "rtext"); t.append(mdRender(k.content)); c.append(t);
      c.append(el("p", "rwhy", "May use: " + (k.capabilities.length ? k.capabilities.join(", ") : "anything its task allows (no narrowing)")));
      if (k.tests) { const d = el("details"); d.append(el("summary", "", "How to judge it"), el("p", "", k.tests)); c.append(d); }
      c.append(el("p", "muted small", "Approval covers exactly this text: " + k.digest.slice(0, 19) + "…"));
      c.append(actions(["Approve this version", () => api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/decide", { approve: true, digest: k.digest }), "primary"],
        ["Reject", () => api("POST", "/api/skills/" + encodeURIComponent(k.name) + "/" + k.version + "/decide", { approve: false })]));
      body.append(c);
    }
  }

  if (want("releases") && releases.length) {
    body.append(el("h2", "", "Research to release"), explain("GIDEON wants to look something up on the public internet. Work on your private site can't search the web, so GIDEON wrote down what it wants to know.",
      "If you release it, a separate search helper sends this exact text to a public search engine and reads public web pages. Only its findings come back to GIDEON.",
      "Before releasing, check the text holds nothing you wouldn't type into a public search engine yourself: names, internal hostnames, private details. Rejecting is safe: GIDEON carries on without it."));
    for (const r of releases) {
      const c = reviewCard("Research request", "", "asked " + when(r.Created) + " during " + r.Origin.replace(/^assignment:/, ""));
      const brief = el("div", "rtext"); brief.append(mdRender(layoutBrief(r.Brief))); c.append(brief);
      const budget = el("input"); budget.type = "number"; budget.step = "0.05"; budget.min = "0.05"; budget.value = "0.50"; budget.className = "narrow";
      const lab = el("label", "rbudget", "Spend limit (USD) "); lab.title = "the most this lookup may spend"; lab.append(budget);
      const acts = actions(["Release", () => decideRelease(r, true, parseFloat(budget.value)), "primary"], ["Reject", () => decideRelease(r, false, 0)]);
      acts.prepend(lab); c.append(acts); body.append(c);
    }
  }

  if (want("approvals") && (approvals || []).length) {
    body.append(el("h2", "", "Approvals"));
    for (const a of approvals) {
      const c = reviewCard("Approval", a.Assignment, "");
      c.append(el("div", "rtext", a.Summary));
      c.append(actions(["Approve", () => api("POST", "/api/approvals/" + a.ID + "/decide", { approve: true, fingerprint: a.Fingerprint }), "primary"],
        ["Reject", () => api("POST", "/api/approvals/" + a.ID + "/decide", { approve: false, fingerprint: a.Fingerprint })]));
      body.append(c);
    }
  }

  if (want("knowledge") && knowledge.length) {
    body.append(el("h2", "", "Notes to confirm"), el("p", "muted small", "Notes GIDEON proposed. Confirmed, they're in every later conversation of the project (General ones: of every project)."));
    for (const k of knowledge) {
      const c = reviewCard(k.Kind + " · " + pname(k.Project), k.Title, "proposed " + when(k.Created) + " · " + (CLASS_WORDS[k.Class] || k.Class));
      const t = el("div", "rtext"); t.append(mdRender(k.Body)); c.append(t);
      if (k.Rationale) c.append(el("p", "rwhy", "Why: " + k.Rationale));
      c.append(actions(["Confirm", () => api("POST", "/api/knowledge/" + k.ID + "/decide", { action: "accept" }), "primary"],
        ["Reject", () => api("POST", "/api/knowledge/" + k.ID + "/decide", { action: "reject" })]));
      body.append(c);
    }
  }

  if (want("endorsements") && endorsements.length) {
    body.append(el("h2", "", "Classifications to confirm"));
    const confirmed = {}; for (const x of accepted) confirmed[x.subject + "\u0000" + x.key] = x.value;
    const factsOf = (subject) => ({ criticality: confirmed[subject + "\u0000criticality"], management: confirmed[subject + "\u0000management"],
      protected: confirmed[subject + "\u0000protected"] });
    const before = (x) => outcome(factsOf(x.subject)), after = (x) => outcome({ ...factsOf(x.subject), [x.key]: x.value });
    const changes = (x) => before(x) !== after(x);
    const nChange = endorsements.filter(changes).length, nSame = endorsements.length - nChange;
    const ex = explain("GIDEON suggests how carefully the weekly right-sizing review should treat each namespace. A classification only changes how the review flags its proposals: it applies nothing and grants GIDEON nothing.");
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
        if (x.assignment) { const link = el("a", "plink", "Open the review run that suggested it"); link.href = "#c=" + encodeURIComponent(x.assignment); mid.append(link); }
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
// settings together (as the control plane's criticality() combines them).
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

async function decideRelease(r, approve, budget) {
  const body = { approve, brief_sha256: r.BriefSHA256 };
  if (approve) Object.assign(body, { budget_usd: budget, deadline_hours: 2 });
  await api("POST", "/api/releases/" + r.ID + "/decide", body);
  say(approve ? "released: the research runs and its findings come back to the conversation" : "rejected");
}

// ---------- composer ----------

function updateStartButton() {
  const b = $("start-build-btn"); if (!b) return;
  b.replaceChildren(icon("play", "s"), composeMode === "discuss" && proposedHere ? "Review proposed build" : "Start build");
}

function setMode(m) {
  composeMode = m;
  for (const b of document.querySelectorAll(".ctabs [data-mode]")) b.classList.toggle("on", b.dataset.mode === m);
  $("build-fields").hidden = m !== "build";
  $("send-btn").hidden = m === "build";
  $("text").placeholder = m === "build" ? "What should change, and why. Start with one sentence that could title the pull request."
    : (touch() ? "Message GIDEON…" : "Message GIDEON… (Enter to send, Shift+Enter for a new line)");
  $("composer-hint").textContent = m === "build" ? "Starts a separate build; this conversation carries on." : "";
  updateStartButton();
  if (m === "build") {
    const sel = $("b-repo"); sel.replaceChildren();
    const mine = repos.filter((r) => current && r.project === current.Project);
    for (const r of (mine.length ? mine : repos)) sel.append(el("option", "", r.id));
    fillBuildDefaults();
  }
}
function fillBuildDefaults() {
  const r = repos.find((x) => x.id === $("b-repo").value); if (!r) { $("b-note").textContent = "No repositories are set up for builds (they're listed in the policy)."; return; }
  $("b-checks").value = (r.default_verify || []).join("\n");
  $("b-note").textContent = r.upstream.replace(/^github:/, "GitHub ").replace(/^gitea:/, "Gitea ") + ", from " + r.default_branch + (r.context_class === "public" ? ". Public: the objective and criteria appear in the pull request." : ".");
}

async function send(text) {
  if (!text.trim() || !current) return;
  try {
    await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/messages", { text }); $("text").value = "";
    // A dead stream would hide the message and the reply: reopen it now.
    if (!stream || stream.readyState === EventSource.CLOSED) { streamRetry = 0; connectStream(current.ID, streamSeq); }
  } catch (e) { say(e.message); }
}

// ---------- models: classes and their versions (ADR-0026) ----------
// The owner picks a class; each has a current version, which new work uses.
// A newer one is there to try; an older one only where work already uses it.
const modelVersions = () => modelClasses.flatMap((c) => c.versions);
const modelName = (id) => (modelVersions().find((v) => v.id === id) || { label: id || "" }).label;
function modelOptions(classes, ids, using) {
  if (!classes.length) return ids.map((id) => ({ id, text: id }));
  const out = [];
  for (const c of classes) {
    const at = c.versions.findIndex((v) => v.id === c.active);
    out.push({ id: c.active, text: c.versions[at].label });
    c.versions.forEach((v, i) => {
      if (i > at) out.push({ id: v.id, text: v.label + " (newer, to try)" });
      else if (i < at && v.id === using) out.push({ id: v.id, text: v.label + " (earlier)" });
    });
  }
  if (using && !out.some((o) => o.id === using)) out.push({ id: using, text: using + " (no longer offered)" });
  return out;
}
function fillModels(sel, using) {
  const opts = modelOptions(modelClasses, models, using), key = JSON.stringify(opts);
  if (sel.dataset.key !== key) { // not under an open list
    sel.dataset.key = key;
    sel.replaceChildren(...opts.map((o) => { const x = el("option", "", o.text); x.value = o.id; return x; }));
  }
  sel.value = using || (opts[0] ? opts[0].id : "");
}
async function chooseModel(c, version) {
  await api("POST", "/api/models/" + encodeURIComponent(c.class), { version, newest: c.versions[c.versions.length - 1].id });
  await loadModels();
  say("new work uses " + modelName(version));
}
async function loadModels() { const m = await api("GET", "/api/models"); models = m.models; modelClasses = m.classes || []; }

// modelCard offers a newer version once: use it, or keep the current one.
function modelCard(c) {
  const v = c.versions.find((x) => x.id === c.offer), now = modelName(c.active);
  const card = reviewCard("Model", v.label + " is available", "you're using " + now);
  if (v.about) card.append(el("p", "rwhy", v.about));
  const ul = el("ul", "dfacts");
  ul.append(el("li", "", "Switching applies to new conversations, builds and scheduled work. Anything already started stays on the version it has."),
    el("li", "", "To try it first, start one conversation with " + v.label + ": the builds it proposes use it too."),
    el("li", "", "You can switch either way at any time, on the Site page under Models."));
  card.append(ul, actions(["Use " + v.label + " for new work", () => chooseModel(c, v.id), "amber"], ["Keep " + now, () => chooseModel(c, c.active)]));
  return card;
}
// modelsBox: the Site page's section, where the choice can be changed.
function modelsBox() {
  const box = el("div", "rows");
  for (const c of modelClasses) for (const v of [...c.versions].reverse()) {
    const row = el("div", "rcard"); const on = v.id === c.active;
    const h = el("div", "rhead"); h.append(el("strong", "", v.label), el("span", "muted small mono", v.id)); if (on) h.append(pill("new work uses this", "ok"));
    row.append(h); if (v.about) row.append(el("p", "muted small", v.about));
    if (!on) row.append(actions(["Use " + v.label + " for new work", () => chooseModel(c, v.id)]));
    box.append(row);
  }
  return box;
}

// webNote says, before a conversation starts, when the policy gives its
// project no web research: neither privacy choice can search there (owner,
// 2026-12-23). webProjects null: an older control plane, which doesn't say.
let webProjects = null;
function webNote() {
  const p = $("new-project").value, n = $("new-web-note"), none = !!webProjects && !webProjects.includes(p);
  n.hidden = !none;
  if (!none) return;
  n.textContent = "GIDEON can't search the web in " + pname(p) + ", whichever you choose: your policy doesn't allow it there."
    + (webProjects.length ? " For research, choose " + webProjects.map(pname).join(" or ") + ", or add web research to " + pname(p) + " in the policy." : " Add web research to " + pname(p) + " in the policy first.");
}

function openNew() { if (project) $("new-project").value = project; webNote(); fillModels($("new-model"), ""); $("new-dialog").showModal(); }

async function startConversation() {
  const text = $("new-text").value.trim(); if (!text) return;
  const cls = $("new-class").value;
  const id = "c-" + new Date().toISOString().replace(/[^0-9]/g, "").slice(0, 14);
  try {
    await api("POST", "/api/assignments", {
      id, project: $("new-project").value, responsibility: "conversation", context_class: cls, objective: firstLine(text),
      deadline_hours: 168, budget_usd: parseFloat($("new-budget-usd").value), model: $("new-model").value,
      // The control plane sets a conversation's scope from its class.
    });
    await api("POST", "/api/assignments/" + id + "/messages", { text });
    $("new-text").value = "";
    location.hash = "c=" + encodeURIComponent(id);
  } catch (e) { say(e.message); }
}

// ---------- start ----------

async function start() {
  hydrateIcons(document);
  csrf = (await api("GET", "/api/csrf")).token;
  const [{ projects: ps, web }, m, rp] = await Promise.all([api("GET", "/api/projects"), api("GET", "/api/models"), api("GET", "/api/repos").catch(() => ({ repos: [] }))]);
  webProjects = web || null; projects = ps; models = m.models; modelClasses = m.classes || []; repos = rp.repos || [];
  if (project && !projects.includes(project)) project = "";
  renderProjects();
  for (const p of projects) $("new-project").append(popt(p));
  fillModels($("new-model"), ""); fillModels($("model-pick"), "");
  $("project-btn").onclick = () => { const l = $("project-list"); l.hidden = !l.hidden; $("project-btn").setAttribute("aria-expanded", String(!l.hidden)); };
  $("log").addEventListener("scroll", () => { const l = $("log"); atBottom = l.scrollTop + l.clientHeight >= l.scrollHeight - 80; });
  $("new-btn").onclick = openNew;
  $("new-project").onchange = webNote;
  $("new-cancel").onclick = () => $("new-dialog").close();
  $("new-form").onsubmit = (ev) => { if (ev.submitter && ev.submitter.value === "start") startConversation(); };
  $("composer").onsubmit = (ev) => { ev.preventDefault(); if (composeMode === "discuss") send($("text").value); };
  $("text").addEventListener("keydown", (ev) => { if (composeMode === "discuss" && ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); send($("text").value); } });
  for (const b of document.querySelectorAll(".ctabs [data-mode]")) b.onclick = () => setMode(b.dataset.mode);
  $("b-repo").onchange = fillBuildDefaults;
  $("start-build-btn").onclick = async () => {
    if (composeMode !== "build" && proposedHere) { showAsks(); return; }
    if (composeMode !== "build") { setMode("build"); $("text").focus(); return; }
    const b = $("start-build-btn"); b.disabled = true;
    try {
      const id = await startBuild($("b-repo").value, $("text").value, $("b-criteria").value, $("b-checks").value, parseFloat($("b-budget").value));
      $("text").value = ""; $("b-criteria").value = ""; location.hash = "c=" + encodeURIComponent(id);
    } catch (e) { say(e.message); }
    b.disabled = false;
  };
  $("more-btn").onclick = () => {
    // On a build's page the same action cancels the build (2026-12-18: the
    // owner had to ask whether "End this conversation" was the way).
    if (current) $("end-label").textContent = endLabel(current.ID, buildIds.has(current.ID));
    $("more-menu").hidden = !$("more-menu").hidden;
  };
  applyRail(localStorage.getItem("familiar.rail") === "on");
  const toggleRail = () => { const on = !$("shell").classList.contains("rail"); applyRail(on); localStorage.setItem("familiar.rail", on ? "on" : "off"); };
  $("rail-btn").onclick = toggleRail;
  // Back, in the installed app only: it has no browser bar (owner,
  // 2026-12-19). Pages are hash routes, so history.back() moves between
  // them; before any move in this session it goes Home.
  if (standalone()) {
    $("back-btn").hidden = false;
    $("back-btn").onclick = () => { if (sessionStorage.getItem("familiar.nav")) history.back(); else location.hash = "home"; };
    window.addEventListener("hashchange", () => sessionStorage.setItem("familiar.nav", "1"));
  }
  $("notify-btn").onclick = () => toggleNotify().catch((e) => { say(e.message); renderNotify(); });
  renderNotify().catch(() => {});
  // ADR-0023 §5: small screens. More opens the navigation as a sheet; the
  // header's side-column button opens the side column as one. Either closes
  // when a link in it is followed.
  const small = () => matchMedia("(max-width: 960px)").matches;
  $("bb-more").onclick = () => { $("shell").classList.remove("ctxsheet"); $("shell").classList.toggle("navsheet"); };
  $("nav-close").onclick = () => $("shell").classList.remove("navsheet");
  $("nav").addEventListener("click", (ev) => { if (ev.target.closest("a, #new-btn")) $("shell").classList.remove("navsheet"); });
  $("ctx").addEventListener("click", (ev) => { if (ev.target.closest("a")) $("shell").classList.remove("ctxsheet"); });
  window.addEventListener("hashchange", () => $("shell").classList.remove("navsheet", "ctxsheet"));
  document.addEventListener("keydown", (ev) => {
    if (ev.key !== "[" || ev.ctrlKey || ev.metaKey || ev.altKey || /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName || "") || document.activeElement?.isContentEditable) return;
    toggleRail();
  });
  // ADR-0023 §4: the side column's toggle is in the header, remembered per device.
  $("page-ctx").onclick = () => {
    if (small()) { $("shell").classList.remove("navsheet"); $("shell").classList.toggle("ctxsheet"); return; }
    const off = !$("shell").classList.contains("noctx"); applyCtx(off); localStorage.setItem("familiar.ctx", off ? "off" : "on");
  };
  $("ctx-toggle").onclick = () => {
    if (small()) { $("shell").classList.remove("navsheet"); $("shell").classList.toggle("ctxsheet"); return; } // a sheet, not the desktop column
    const off = !$("shell").classList.contains("noctx"); applyCtx(off); localStorage.setItem("familiar.ctx", off ? "off" : "on");
  };
  $("end-btn").onclick = async () => {
    $("more-menu").hidden = true;
    if (!current || !confirm(endConfirm(current.ID, buildIds.has(current.ID)))) return;
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/cancel", {}); } catch (e) { say(e.message); }
  };
  $("star-btn").onclick = () => {
    if (!current) return;
    if (stars.has(current.ID)) stars.delete(current.ID); else stars.add(current.ID);
    localStorage.setItem("familiar.stars", JSON.stringify([...stars])); renderHeader(); say(stars.has(current.ID) ? "pinned to Home" : "unpinned");
  };
  $("link-btn").onclick = () => { navigator.clipboard.writeText(location.href).then(() => say("link copied")).catch(() => say(location.href)); };
  $("raise-form").onsubmit = async (ev) => {
    if (!ev.submitter || ev.submitter.value !== "raise") return;
    ev.preventDefault();
    const usd = parseFloat($("raise-usd").value), id = $("raise-dialog").dataset.id;
    try {
      const out = await api("POST", "/api/assignments/" + encodeURIComponent(id) + "/budget", { budget_usd: usd });
      $("raise-dialog").close();
      say((out.resumed ? "limit raised to " : "limit is now ") + money(usd) + (out.resumed ? "; continuing" : ""));
    } catch (e) { $("raise-note").textContent = "Not raised: " + e.message; }
  };
  $("time-form").onsubmit = async (ev) => {
    if (!ev.submitter || ev.submitter.value !== "raise") return;
    ev.preventDefault();
    const hours = parseFloat($("time-hours").value), id = $("time-dialog").dataset.id;
    try {
      const out = await api("POST", "/api/assignments/" + encodeURIComponent(id) + "/worktime", { hours });
      $("time-dialog").close();
      say("work time is now " + hours + "h" + (out.resumed ? "; continuing" : ""));
    } catch (e) { $("time-note").textContent = "Not changed: " + e.message; }
  };
  $("more-time-btn").onclick = () => openMoreTime(state.work_limit_min || 0);
  $("changes-form").onsubmit = async (ev) => {
    if (!ev.submitter || ev.submitter.value !== "ask") return;
    ev.preventDefault();
    try {
      const id = await askChanges($("changes-dialog").dataset.id, $("changes-text").value, parseFloat($("changes-usd").value));
      $("changes-dialog").close(); $("changes-text").value = "";
      say("changes started: " + id);
      location.hash = "c=" + encodeURIComponent(id);
    } catch (e) { $("changes-note").textContent = "Not started: " + e.message; }
  };
  $("resume-btn").onclick = async () => {
    try {
      await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/resume", {});
      say("resumed: it's your turn");
      openConvo(current.ID);
    } catch (e) { say(e.message); }
  };
  $("raise-btn").onclick = async () => {
    try {
      const out = await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/budget", { budget_usd: parseFloat($("new-budget").value) });
      say(out.resumed ? "limit raised; continuing" : "limit raised");
    } catch (e) { say(e.message); }
  };
  $("model-pick").onchange = async () => {
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/model", { model: $("model-pick").value }); say("the next turn uses " + modelName($("model-pick").value)); }
    catch (e) { say(e.message); }
  };
  $("doc-close").onclick = () => $("doc-dialog").close();
  window.addEventListener("hashchange", route);
  await Promise.all([loadWaiting(), loadHealth(), loadBuildIds()]).catch((e) => say(e.message));
  route();
  setInterval(refreshAll, 15000);
}
start().catch((e) => say(e.message));
