# ADR-0001: Where v3's records live, and how they relate to v2's

- Status: accepted (implementer, 2026-12-12, under design §0.1; the owner may revise)
- Date: 2026-12-12
- Settles / affects: §0.1, M0.2

## Context

Design §0.1 asks for a progress ledger, ADRs, evaluation records and a threat model under `docs/v3/`,
adapted to existing conventions without duplicate sources of truth. It also requires private
site-specific records to go to an owner-supplied private destination.

The repository already has:

- `docs/DESIGN.md`: v2's design, decision log (D1–D71) and milestones. It describes what is deployed.
- Diátaxis documentation (`docs/reference`, `docs/explanation`, `docs/how-to`, `docs/tutorials`),
  written from the code.
- `local/`: gitignored, its own git repository, never pushed, which holds every site- or
  person-specific record (overlay, runbooks, inventory, incidents, denylist). `scripts/check-private.sh`
  and the hooks in `.githooks` block denylisted terms in staged diffs and commit messages.
- A branch `v3`, created at main's head (2213e57) as v3's starting point.

## Decision

1. **Public v3 records** live where §0.1 says: `docs/v3/design.md`, `progress.md`, `decisions/`,
   `evaluation/`, `threat-model.md`. They hold generic text only.
2. **Private v3 records** live in `local/docs/v3/` (committed to the `local/` repository).
   Public records refer to them by file name only, e.g. "private: `baseline-2026-12-12.md`".
3. **`docs/DESIGN.md` remains the record of v2 as deployed**, until v3 replaces each part. v3 does not
   edit v2's decision log. Where v3 supersedes a v2 decision, the v3 ADR says so, and a one-line pointer
   is added to the v2 entry once the owner accepts the ADR.
4. **Reference docs** (`docs/reference/*`) keep describing the code that exists. When v3 changes a
   component, its reference page changes with it, in the same commit.
5. **Work happens on the `v3` branch**, and is merged into `main` (and pushed) only when the owner says
   so. v2 fixes that still need deploying continue on `main`.

## Alternatives considered

- Fold v3 into `docs/DESIGN.md`: one file, but it would mix a deployed system's record with a
  proposal that hasn't been verified, which §0 forbids ("not a claim that the implementation exists").
- A separate private repository for v3 records: `local/` already is one, with the denylist alongside.

## Evidence

`git branch -vv` on 2026-12-12: `v3` and `main` both at 2213e57; `main` two commits ahead of
`origin/main` (the unpushed sanctum start-form fix and its pin).

## Trade-offs and security / operational impact

Two decision namespaces (v2 `D1`–`D71`, v3 `D-01`… and ADRs) exist side by side; the naming rule in
[README.md](README.md) keeps them apart. Private records depend on `local/` being Syncthing-replicated
(it is the off-laptop copy), not on GitHub.

## Rollback / migration

Moving the records is a file move plus link updates; nothing deployed depends on them.
