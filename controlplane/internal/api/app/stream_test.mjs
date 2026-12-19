// SPDX-License-Identifier: Apache-2.0
// The front door's live-event reconnect (connectStream in app.js), against a
// fake EventSource: a stream the browser closed is reopened with backoff,
// after the last entry shown, and never for a conversation left behind.
//
//   node controlplane/internal/api/app/stream_test.mjs controlplane/internal/api/app/app.js

import fs from "node:fs";
const src = fs.readFileSync(process.argv[2], "utf8");
const start = src.indexOf("let streamSeq = 0");
const end = src.indexOf("async function openDoc(d)");
const fn = src.slice(start, end);
const made = [], said = [], rendered = [], timers = [];
class ES { static CLOSED = 2; constructor(url) { this.url = url; this.readyState = 0; this.h = {}; made.push(this); }
  addEventListener(k, f) { this.h[k] = f; } close() { this.readyState = 2; }
  emit(k, data, id) { this.h[k]({ data: JSON.stringify(data), lastEventId: id }); } }
const ctx = { EventSource: ES, say: (t) => said.push(t), renderEntry: (e) => rendered.push(e.seq), renderState() {}, renderDraft() {}, noteForRecap() {},
  setTimeout: (f, ms) => { timers.push([f, ms]); return timers.length; }, clearTimeout() {} };
const run = new Function(...Object.keys(ctx), "let stream = null, current = { ID: 'c1' };\n" + fn +
  "\nreturn { connectStream, get stream() { return stream; }, setCurrent(c) { current = c; } };");
const ui = run(...Object.values(ctx));
const ok = (c, m) => { if (!c) { console.log("FAIL", m); process.exitCode = 1; } else console.log("ok  ", m); };

ui.connectStream("c1", 0);
const a = made[0]; ok(a.url.endsWith("/events"), "first stream from the start");
a.emit("entry", { seq: 1 }); a.emit("entry", { seq: 2 });
a.readyState = 0; a.onerror(); ok(timers.length === 0 && said.at(-1) === "reconnecting…", "a transient error lets the browser retry");
a.readyState = 2; a.onerror(); ok(timers.length === 1 && timers[0][1] === 1000, "a closed stream schedules a reopen (1 s)");
timers[0][0](); const b = made[1]; ok(b && b.url.endsWith("?after=2"), "reopened after the last entry shown");
b.emit("entry", { seq: 2 }); b.emit("entry", { seq: 3 }); ok(JSON.stringify(rendered) === "[1,2,3]", "no entry shown twice");
b.readyState = 2; b.onerror(); ok(timers[1][1] === 2000, "a reopen that never opened backs off (2 s)");
timers[1][0](); const c = made[2]; c.onopen(); ok(said.at(-1) === "reconnected", "a successful reopen says so");
c.readyState = 2; c.onerror(); ok(timers[2][1] === 1000, "backoff resets after a successful open");
ui.setCurrent({ ID: "c2" }); timers[2][0](); ok(made.length === 3, "a timer from a conversation left behind opens nothing");
if (process.exitCode) console.log("stream_test: FAILED");
