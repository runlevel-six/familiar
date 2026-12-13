# M1 exit (for owner acceptance)

M1 exit (design §13): *the owner can use GIDEON for real architectural discussion and research, without
manually switching agents or approving routine safe work. Private context cannot leak via public research.
Owner acceptance of daily usability required.*

## What M1 delivers

| Item | Delivered | Where |
|---|---|---|
| M1.1 trusted foundation | Control plane (identity, policy, scoped storage, audit, admission), model gateway, owner and worker APIs | [m1.1-exit.md](m1.1-exit.md) |
| M1.2 reasoning runtime, research, context separation | Kata workers (Pydantic AI), v3 gateway with per-call spend, research brokers, owner releases | [m1.2-verification.md](m1.2-verification.md) (accepted 2026-12-13) |
| M1.3 knowledge, profile, model choice, context selection | Knowledge records (proposed by GIDEON, confirmed by the owner; scoped by project and class; never policy), the site profile (private only), reference documents (design docs and ADRs, searched on demand), conversation summaries, the model per conversation | ledger, M1.3 session |
| M1.4 front door | `/app/`: conversations by project, live replies, documents (designs, scopes of work) to read and export, briefs/approvals/notes waiting, budget and model controls | ADR-0007 amendment 1 |
| M1.5 verification | T-03–T-10, T-14, T-15, T-22 | [m1-verification.md](m1-verification.md) |

Deployed 2026-12-13 04:47 UTC (`v3-m1.3-e8ed5a6`). The cluster evidence is in [m1-verification.md](m1-verification.md):
real conversations covered the profile and references, a decision carried across conversations, class
isolation and a saved document.

## How to try it

1. Open the front door (the familiar host, `/`; it redirects to `/app/`).
2. **New conversation** → project, *Private* (your site's details are fine) → ask an architectural question.
   GIDEON sees the site profile, the project's confirmed notes and the list of design references; it searches
   the references when it needs them.
3. When you agree something, say so: GIDEON records it as a note *to confirm* (right panel, **Notes &
   documents** → Confirm). Confirmed notes are in every later conversation of the project.
4. Ask for a design or a scope of work: it appears as a document card; read it, download the Markdown.
5. For public research from a private conversation, GIDEON writes a brief; you release it (right panel);
   the findings come back as evidence. A *Shareable* conversation searches directly.
6. Close the conversation, start another a day later: the decisions and notes are there; the old
   conversation is under **show ended**.

## Open items (not blocking unless the owner decides otherwise)

- Restore drill on real state (ADR-0004): the nightly backup is root-only on the node; needs the owner.
- Cluster reads for GIDEON (M2.2): code and base ready, not applied; owner decisions on the read identity
  and the `ops.read` policy rule.
- The M1.2 test console (`/api/ui/`) stays until the front door is accepted, then goes.
- Test data left on the site:
  - project `architecture` holds one accepted decision from the verification run, "Keep Familiar v3 state in
    SQLite on owner-provisioned local NVMe". It is correct (ADR-0004); retract it in the notes panel if you
    prefer to start clean;
  - conversations m13-a, m13-b and m13-c have ended.
- v2 sanctum keeps running until the owner retires it (migration rule).
