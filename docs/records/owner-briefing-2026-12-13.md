# Owner briefing: autonomous session of 2026-12-13

You authorized v3 work while you were away: the admin kubeconfig, v3 deploys and tests, and merging deploy PRs.
Everything is recorded in [progress.md](progress.md); the rollout details (what was deployed when, the deploy and
policy changes, the spend) are in the private ledger. This page is the short version.

## Live now (deployed from PR branches; you merge)

| What | Where to look |
|---|---|
| M1.3/M1.4: project knowledge, site profile, references, model choice, live replies, documents, the front door at `/app/` | [m1-verification.md](m1-verification.md), [m1-exit.md](m1-exit.md) |
| M2.1: responsibilities, i.e. scheduled work declared in the policy (none defined yet) | ADR-0012 §1 |
| M2.2: the living inventory, from your read-only credentials (`scripts/inventory-collect.py`) | Site view in the front door |
| M2.4: resource history collected from Prometheus by the control plane: a one-time backfill, then hourly | Site view; `/api/resources/*` |
| M2.4/M2.5: the deterministic right-sizing report (ADR-0006, your values), with physical risk kept apart from scheduling headroom | Site view |
| M2.3: endorsement. GIDEON proposes classifications, you confirm them; drift between them and the inventory | "Waiting for you"; Site view |

GIDEON's reads of the inventory and the history are **denied** until you decide the policy change that allows them.

## Your decisions, in order

1. **Merge the deploy PRs.** They are stacked; merging the last includes all of them. Each was deployed from its
   branch after checking its rendered diff (images, plus two ingress paths in the first). `main` requires your
   approval, and I didn't bypass that.
2. **Policy change (reads):** may GIDEON read the inventory and the resource history in private
   conversations of project `architecture`? The control plane still refuses shareable work, hides familiar's
   own namespaces, and audits every read.
3. **Policy change (weekly review, needs the reads change):** the first responsibility, a weekly right-sizing
   review (private, report only, with its own budget). You can also run it on demand from the front door.
4. **The read-only identity can't list Argo CD Applications**, so inventory collections are partial. Grant it
   `list` on `applications.argoproj.io`, or accept partial collections.
5. **M2.2: the in-cluster collector's read identity and the `ops.read` policy rule** (unchanged since M1, base
   `deploy/base/ops` not applied).
6. **Records to accept or amend:** ADR-0011 (project knowledge), ADR-0012 (site operations data) and the
   ADR-0007 amendment (UI served by the control plane).
7. **Still yours:** the M1 daily-use acceptance and the restore drill on real state (needs owner access).

## Worth knowing

- **Real model spend this session** was small (figures in the private ledger).
- **An independent code review of the session's range** found 7 issues (history facts, a rollout-day request,
  observe-only handling, a lost responsibility period, a budget loop). All were fixed with tests and deployed.
- **Bugs found by testing in the cluster and fixed:**
  - streamed tool arguments recorded as raw JSON;
  - the first history run deferred an hour;
  - history audit counts showing zero;
  - front-door parts that should have been hidden were shown.
- **Pinned migrations:** 7–10 (the frozen-migration test).
- **Test data:** one accepted decision in `architecture` (correct, from the M1.3 verification) and a few ended
  test conversations.


The afternoon update (after the owner merged everything) is in the private record.
