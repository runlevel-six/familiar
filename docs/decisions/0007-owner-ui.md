# ADR-0007: Evolve sanctum as v3's owner UI

- Status: accepted (implementer, 2026-12-12; no new dependency or privilege). Daily usability is accepted by
  the owner at M1's exit, not here.
- Date: 2026-12-12
- Settles / affects: E-08, R-01, R-15, M1.4, S-02, S-05, S-07, S-14, T-15

## Context

Design §11 and E-08: conversation-first UI with assignment, approval, inventory, audit and health views,
authenticated owner actions, classification, live updates and reconnect; least effort; no phase handoffs.
Evidence: [../evaluation/e08-ui.md](../records/evaluation/e08-ui.md).

## Decision

1. Keep sanctum's web layer (owner auth via Authelia `Remote-User`, Origin + scoped HMAC CSRF, strict CSP,
   DOM/`textContent` Markdown rendering, SSE with `Last-Event-ID`, upload re-encoding, repeat-submit guards).
2. Replace its backend: no pod management or supervisor stream in the UI; it calls the control plane API
   (conversation turns, assignments, approvals, inventory, audit) and streams control plane events.
3. Remove the phase/profile picker (supersedes v2 D57/D58 for v3); "delegate" creates an assignment request.
4. Approvals are pages over control-plane approval records (fingerprint, exact diff, digest, preconditions,
   expiry, risks, rollback); the POST binds approval id + fingerprint + CSRF; model output can't create one.
5. Show context class, destination and model role on conversation turns.
6. Stdlib + server-rendered templates + small vanilla JS, as now.

## Alternatives considered

Off-the-shelf chat UIs, a new SPA, Matrix as front door — see the evaluation.

## Trade-offs and security / operational impact

The UI stays a thin, owner-authenticated client of the control plane; workers never reach it and it never
reaches workers. v2 sanctum keeps running unchanged until the v3 UI replaces it (migration rule).

## Rollback / migration

v3 UI is a new build of the same code base; v2 sanctum stays deployable from `main` until retired.

## Amendment 1 (2026-12-13, implementer; for owner review at M1 exit)

The v3 front door is served **by the control plane's owner listener** (`/app/`, static files embedded in
the binary), not by a separate sanctum process calling the owner API. Decisions 1 and 3–6 stand (sanctum's
web layer: owner identity from the proxy, Origin + CSRF, strict CSP, `md.js` drawing through the DOM only,
SSE with `Last-Event-ID`; no profile picker; approvals bound to id + fingerprint; class and model shown).
Decision 2's intent stands too: the UI is a thin client of the control plane API.

Why: a separate process would have to assert the owner's identity to the control plane on every call (a
second trusted hop for `Remote-User`, or a new credential), and add a deployment, an image and a network
path, for static files. Served by the control plane, the page has the same origin and the same owner
check as the API, and nothing new is trusted. The files carry no server-side logic.

Reversible: the page uses only the public owner API; moving it into its own process later changes no API.
v2 sanctum keeps running until v3's page is accepted (migration rule).
