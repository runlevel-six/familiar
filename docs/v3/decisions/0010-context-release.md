# ADR-0010: Releasing private context to public research

- Status: accepted (owner, 2026-12-12, OD-14, with requirements R1–R7 below)
- Date: 2026-12-12
- Settles / affects: design §4.2 and §16 ("public/private projection and data release schemas"), M1.2-S5,
  R-02, R-07, S-07, S-08, S-16, T-05

## Context

Design §4.2: a private reasoning context cannot submit arbitrary queries, URLs, identifiers or free text to a
public worker or service; use owner-authorized text releases bound to exact content and destination, or
trusted predefined projections. Public research must still be useful and must not recreate v2's
approval friction.

## Owner decision (OD-14), recorded as given

Approved, with these requirements:

| # | Requirement |
|---|---|
| R1 | Public and internal-shareable conversations do autonomous public research with no additional owner approvals |
| R2 | An owner release authorizes the exact research brief and destination scope, not individual queries or site visits; the isolated research assignment may research substantially, deriving everything only from the released brief and its own shareable results |
| R3 | Any additional private information needs a separate authorized release |
| R4 | Exact-content binding, authenticated owner approval, provenance, expiry, revocation and replay protection. Text originating from a private worker must not become shareable through an owner-message or assignment-creation API bypass |
| R5 | No automatic declassification; LLM redaction is never a security boundary |
| R6 | Predefined projections/templates deferred, but kept on the roadmap for recurring maintenance and diagnostic responsibilities |
| R7 | Measure research approval frequency during M1 experiential acceptance; avoid v2's operational friction |

## Decision

1. Public research runs only as its own assignment at class `internal-shareable` or lower, with no access to
   the originating conversation's history.
2. Its brief is either owner-authored (typed in the owner UI/API as a new research assignment; the owner
   labels it) or drafted in a private conversation and **released**: a release record bound to the brief's
   exact bytes (digest), the destination scope (`public-search`/`public-web` and limits), the originating
   assignment and the policy version; approved by the authenticated owner; single use (it creates exactly one
   research assignment); expiring; revocable until used. The owner sees the text verbatim; nothing is edited
   after approval.
3. **No bypass (R4):** an assignment's class is never lower than the class of any input it was built from.
   Text an owner API caller submits that matches (by digest) content produced by a private worker or present in
   a private assignment's history is refused as a shareable brief unless it carries a valid release. The owner
   API accepts shareable briefs only from the owner's own input path, and the control plane records the
   provenance of every brief. The digest index is defense in depth against verbatim copying only: an
   unmatched digest proves nothing (paraphrases, edits and short identifiers pass it). The boundary is
   authority: workers can't create assignments, write owner entries or choose a class; private text reaches
   shareable work only as an exact brief the owner approves (review IR-03).
4. Inside the research assignment, queries and URLs derive from the released brief and its own results;
   brokers (web-search, web-read) ask the control plane per call (`research.search`/`research.fetch`) under the
   assignment's class and destination ceilings.
5. Results return to the private conversation as untrusted evidence artifacts labelled `internal-shareable`
   (flowing up in class is always allowed).
6. Release requests and approvals are counted per day for R7 (owner metrics and the M1 acceptance review).

## Trade-offs and security / operational impact

The release is the one place a human vouches for private-to-public flow; everything else is mechanical. A
malicious or confused private worker can only propose text; it cannot release it. The owner can still choose to
release sensitive text: that is an authorized decision, recorded with provenance. Covert channels within an
approved brief (wording choices) are accepted residual risk (§4.2: no claim of complete noninterference).

## Rollback / migration

None needed: without releases, private conversations simply cannot start public research (fail closed).

## Amendment, 2026-12-13 (owner decision)

Research results return to the run that asked (decision 5), so a request outlives nothing:

- When a run ends (completed, failed or cancelled), its pending requests are withdrawn. The status set
  predates this, so they become `expired`, with the reason "withdrawn: the run that asked ended". Migration 12
  withdrew requests left pending by runs that had already ended.
- Scheduled runs (responsibilities) don't get the research tool: they end with their report, so nothing
  could come back. They list open questions in the report instead.

Found when releasing a request from a cancelled review run failed with "parent is cancelled". Alternatives
considered: deliver the findings as a proposed project note, or as a new conversation. Rejected for now: both
are simple to add later if research from ended runs proves worth keeping.
