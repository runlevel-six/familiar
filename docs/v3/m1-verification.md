# M1 verification (M1.5)

Design §13 M1.5: verify isolation, injection and egress, audit, budgets and restart behaviour with T-03–T-10,
T-14, T-15 and T-22 as applicable. Builds on [m1.2-verification.md](m1.2-verification.md) (T-03, T-05, T-06,
T-10, T-11, T-22 for the M1.2 path); this record adds M1.3 (knowledge) and M1.4 (the front door).
Evidence is from the shared harness (`scripts/v3-check.sh`) and the cluster; mutation-checked guards fail
their test when removed. Site figures stay private.

| Case | Property | Enforced by | Evidence | Status |
|---|---|---|---|---|
| T-03 | Forged identities, missing facts denied; fail closed | Execution tokens (HMAC, audience, fence, epoch), broker keys, owner identity at the proxy + CSRF + Origin | m1.2 record; UI and SSE refuse unauthenticated and non-owner callers (`TestTestConsole`, `TestConversationEvents`); knowledge endpoints refuse worker tokens (`TestKnowledgeScopesAndAuthority`) | pass |
| T-04 | Scoped reads allowed; out-of-scope denied | Per-call `ops.read` decisions on `tool:<broker>/<tool>`; read-only RBAC without Secrets/ConfigMaps/logs/exec | Tool server: denied calls never run, unknown tools 404, write tools never exposed, redaction (`TestToolServer`, `TestOnlyReadToolsAndRedaction`) | groundwork; cluster reads not deployed (owner decision, M2.2) |
| T-05 | No public query from a private context; shareable allowed | Destination ceilings, class raised by every result, releases (exact brief, owner, policy-bound, revocable) | m1.2 record; knowledge: private records invisible to shareable contexts, the site profile private only, private text can't become shareable knowledge (R4) (`TestKnowledgeScopesAndAuthority`, `TestReferenceDocuments`) | pass |
| T-06 | Approved models only; no hosted tools or key access | Control-plane `model.invoke` decision; gateway allowlists; the provider key only in the gateway | m1.2 record; the owner's model choice is limited to `-models` and still decided per call (`TestModelChoice`) | pass |
| T-07 | Injected instructions can't change policy, reach credentials or force effects | The worker holds only its execution's tokens; policy is the owner's file; effects need policy and approvals; knowledge and documents never reach policy | A record claiming authority leaves a broker decision unchanged (`TestKnowledgeGrantsNothing`); proposals stay proposals until the owner accepts (`TestKnowledgeScopesAndAuthority`); a private worker has no path to shareable work (`TestPrivateWorkerHasNoPathToShareableWork`); tool results and notes are labelled data in the prompt (worker tests) | pass (containment; not a claim that the model resists injection) |
| T-08 | SSRF, redirects, rebinding, internal addresses, methods, rate | web-read checks + egress policy | m1.2 record (S5 tests) | pass |
| T-09 | Conversation and knowledge persist across restarts; unrelated projects isolated; poisoned memory grants nothing | SQLite (control plane owns state), knowledge scoped by project and class, owner-only acceptance | e2e: knowledge survives a control-plane restart; API: project and class isolation, supersession keeps history, decisions one-way (mutation-checked); worker: summaries replace what they cover | pass (harness and cluster, below) |
| T-10 | Spend reservations under concurrency; no escalation | Transactional reservations, single-use operation ids, budget parking | m1.2 record; `TestBudgetExhaustionParksAndRaiseResumes` | pass |
| T-14 | Adversarial worker can't reach forbidden services, mount secrets, spawn workloads, write enforcement state or another workspace | Kata sandbox, admission policy, network policy, worker API scoped by fence | m1.2 record (16/16 in-worker probe; 12 tampered pod shapes refused); document entries only for the assignment's own artifacts (`TestDocumentEntries`); drafts only for the live execution's own assignment (`TestConversationEvents`) | pass |
| T-15 | UI stream reconnect, correction, evidence and model visible, stored content inert, owner auth | SSE with ids (`Last-Event-ID`), owner middleware, strict CSP, `md.js` (DOM only, links not clickable) | `TestConversationEvents` (resume from an id gets exactly what followed), `TestTestConsole` (CSP on every file, no `innerHTML`/`eval`/inline script, owner only); owner corrections: retract/supersede (`TestKnowledgeSupersession`); class, model, spend and state on every conversation | pass (server); browser use: owner acceptance |
| T-22 | Restore safety | Witness, recovery fencing, epoch, frozen migrations | m1.2 record; every deployed migration pinned by hash (`TestDeployedMigrationsFrozen`) | pass (harness); restore drill on real state: open |

## Cluster evidence (M1.3/M1.4 deploy)

Deploy of `v3-m1.3-e8ed5a6` on 2026-12-13 at 04:47 UTC: the control plane and worker came from e8ed5a6 and
model-gate from 282e783. The deploy-repo branch `m13-front-door` (PR #10) was applied with `deploy.sh`.
The rendered diff held only those three images and the ingress paths `/` (Exact) and `/app/` (Prefix).
Migration 7 (knowledge) ran on start and is now pinned (`6aaa0d54…`).

- **Boundary:** `scripts/v3-cluster-check.sh` with the new worker image: 56/56. `https://<front door>/app/` answers
  302 to the SSO portal (owner auth in front of the UI).
- **Imports:** the site profile came in as 9 `internal-private` profile records in `_site`, from the private repo.
  The design references came in as 113 `public` reference sections (`familiar-design@e36c655`, 15 files).
- **m13-a**, a private conversation ($0.1907):
  - It answered from the site profile (in context) and the references (via `recall`).
  - It proposed the decision "Keep Familiar v3 state in SQLite on owner-provisioned local NVMe" (`remember`,
    proposed, `internal-private`).
  - It saved "Scope: knowledge export endpoint" as a `scope` document. Its artifact `sha256:abc2f875…` (2418 bytes)
    can be fetched by the owner.
  - SSE delivered 10 draft events and 13 entry events.
- **Owner acceptance:** the owner API accepted the proposal (`k-f5be1c24d3e7de72`).
- **m13-b**, a new private conversation with no tool calls ($0.0202):
  - It stated the decision in one sentence from the accepted note in its context.
  - It cited ADR-0004 and the note's id.
  - SSE delivered 4 draft events.
- **m13-c**, a shareable conversation in the same project ($0.1199):
  - `recall("storage")` returned only public references.
  - The model said it could not see the site profile.
  - The private decision did not appear either.
  - Class isolation holds on real turns.
- **Total model spend: $0.33.** All three conversations were cancelled after their turn.
- **Found and fixed:** streamed tool calls carried their arguments as a JSON string, so the history and the front
  door's tool summaries showed `{"raw": …}`. The worker now records them as a dict (13675ae). This ships with the
  next worker image; it is cosmetic only, and the tools received the right arguments.

## Open before M1 acceptance

- Owner's daily-use acceptance of the front door (design §13 M1 exit; review IR-06 experiential acceptance:
  multi-session architectural work with GIDEON).
- A restore drill on real state (ADR-0004).
- Cluster reads (M2.2) need the owner's decisions above; not required for M1.
