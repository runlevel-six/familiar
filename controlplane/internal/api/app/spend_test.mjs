// SPDX-License-Identifier: Apache-2.0
// The build estimate, the month's line and the review's words (app.js).
//   node controlplane/internal/api/app/spend_test.mjs controlplane/internal/api/app/app.js
import fs from "node:fs";
const src = fs.readFileSync(process.argv[2], "utf8");
const cut = (a, b) => { const i = src.indexOf(a), j = src.indexOf(b, i); if (i < 0 || j < i) { console.log("FAIL not found: " + a); process.exit(1); } return src.slice(i, j); };
const { estimateOf, monthLine, reviewWords } = new Function("money", cut("const RELEASE_RE", "// renderReview draws") + cut("function reviewWords", "function reviewedCard")
  + "return { estimateOf, monthLine, reviewWords };")((n) => "$" + n.toFixed(2));
let bad = 0; const ok = (what, v) => { console.log((v ? "ok   " : "FAIL ") + what); if (!v) bad++; };
const s = { spent_usd: 90, budget_usd: 100, resets: "2027-02-01T00:00:00Z", builds: [
  { repo: "a", release: false, builds: 4, low_usd: 1, typical_usd: 12, high_usd: 15 }, { repo: "a", release: true, builds: 1, low_usd: .2, typical_usd: .2, high_usd: .2 }] };
const big = estimateOf(s, "a", "Add tags"), rel = estimateOf(s, "a", "Release v1.2.0: tags"), none = estimateOf(s, "b", "Add tags");
ok("a change is estimated from changes", big.text.includes("$1.00 to $15.00") && big.limit === 19);
ok("it says when the month has no room", big.text.includes("$10.00 of this month's $100.00 is left") && big.text.includes("go over"));
ok("a release from releases", rel.text.includes("$0.20") && rel.limit === 3 && !rel.text.includes("go over"));
ok("nothing to go by", none.limit === 3 && none.text.startsWith("No finished build"));
ok("the month", monthLine(s).text === "$10.00 of $100.00 left for models until February 1");
ok("the month is used up", monthLine({ ...s, spent_usd: 104 }).text.includes("used up"));
ok("no budget set", monthLine({ spent_usd: 0, budget_usd: 0 }) === null);
ok("unreviewed is said", reviewWords(undefined).word === "Not reviewed");
ok("a clean review isn't proof", reviewWords({ status: "done", findings: [] }).text.includes("isn't proof"));
ok("findings are counted", reviewWords({ status: "done", findings: [{ severity: "high" }, { severity: "low" }] }).word === "2 findings");
process.exit(bad ? 1 : 0);
