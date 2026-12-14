# E-08 results: the owner UI

- Date: 2026-12-12. Desk evaluation and code review of `frontdoor/cmd/session` (sanctum) against v3's
  front-door needs. No code built for this experiment; no cluster use.
- Question (design §12 E-08, §11): evolve sanctum or adopt another UI, judged on conversation-to-assignment
  and approval UX with authenticated owner actions, context/history classification, live updates and
  reconnect — choosing the least implementation effort without restoring phase handoffs.
- Outcome: **evolve sanctum** (ADR-0007).

## What sanctum already has (verified in code, 2026-12-12)

| Property | Evidence |
|---|---|
| Owner-only access: Authelia two-factor sets `Remote-User`; sanctum requires it to equal the owner | `web.go` (owner check before every handler) |
| POSTs need same-site `Origin` and an HMAC CSRF token scoped to the object (session, path) | `web.go` |
| Strict CSP: `default-src 'none'`, scripts and styles self only, no inline, `connect-src 'self'`, `frame-ancestors 'none'` | `web.go` |
| Untrusted content inert: Markdown rendered by building DOM nodes with `textContent`; links shown as text plus address, never clickable; no `innerHTML` anywhere | `static/md.js`, `static/app.js` (grep) |
| Live updates with reconnect: SSE with `Last-Event-ID` replay from a durable event index | `web.go` events handler |
| Repeat-submit safety: one-time form tokens, merge lock, "already merged at head" = success | `web.go`, tests |
| Image uploads re-encoded (metadata stripped), size and pixel caps | `images.go` |
| Exact-commit effects: merge at the reviewed head, Promote at the reviewed commit | `web.go`, `gitea.go` |
| Mobile-usable server-rendered pages, ~5.4k lines incl. 1.5k of tests, stdlib only | `templates/`, `static/` |

## What v3 needs that sanctum lacks

| v3 need | Gap today | Change |
|---|---|---|
| One conversation, no phase picker (R-01, D-01) | Start form picks a phase/profile per session (v2 D57/D58); a session is a pod | Conversation records in the control plane DB; a turn goes to the control plane, which builds the context and runs the reasoning worker; "delegate" creates an assignment |
| Assignments, duties, inventory, audit, resource health views (§11) | None | Server-rendered list/detail pages over control plane APIs |
| Approvals as authenticated control-plane objects bound to an effect fingerprint, diff, digest, expiry (S-05, ADR-0002/0005) | Approval cards bind only to the engine's request id; card content comes from the same model-driven message | Approval pages render the control plane's approval record (fingerprint, exact diff, digest, preconditions, expiry, risks, rollback); POST carries approval id + fingerprint + CSRF scoped to that approval; model text can't create or alter one |
| Context classification visible (S-07) | None | Show the conversation's class and destination; label assistant turns with the model role and endpoint used |
| Durable history across pod/model restarts (R-09) | Transcripts as JSONL files on a PVC, 90 days, not backed up | Conversations and events in SQLite (ADR-0004), backed up; events keep their SSE ids |
| Notifications as data destinations (§11) | Matrix bot + none for sessions | Push of approved summaries + authenticated links (later) |
| Engine coupling | `manager.go`/`pods.go`/`kube.go` create and drive session pods over the supervisor's TCP stream | Replaced by the control plane's runtime adapter; the UI never talks to workers |

## Alternatives

| Option | Verdict |
|---|---|
| **Evolve sanctum** | Keeps proven owner auth, CSRF, CSP, inert rendering, SSE replay, upload sanitizing; ~1,400 lines (web layer, templates, JS, images) carry over; the engine-coupled ~1,100 lines (manager, pods, kube, worktoken, webtoken) are replaced by control plane calls. Stdlib only |
| Off-the-shelf chat UIs (e.g. Open WebUI, LibreChat) | Their own user database, auth, model connections, plugin/tool systems and storage: they would hold or route model access, duplicate state, and need hardening to keep model output inert; approval objects bound to effects don't fit their model. Large dependency surface. Rejected |
| New SPA framework | More code and a JS build chain for no security or UX gain over server-rendered pages + small JS; rejected |
| Matrix/Element as the front door | v2 history (GIDEON over Matrix): good for notifications, poor for exact-diff approvals and structured views; keep only as an optional notification destination |

## Findings

1. Sanctum's security-relevant parts are exactly the ones v3 keeps; what changes is the backend it talks to.
2. The v2 approval card is the main thing to replace, not to extend: binding to an engine request id is the
   S-05 gap noted at M0.1.
3. Removing the phase picker is mostly deletion: the start form, profile ports and per-phase prerequisites go;
   "delegate this" becomes an assignment request that the control plane authorizes (ADR-0002) and schedules
   (ADR-0005).
4. Not evaluated here: daily usability (an M1 exit criterion requiring owner acceptance).
