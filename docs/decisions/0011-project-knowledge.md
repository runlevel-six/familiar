# ADR-0011: Project knowledge (what GIDEON carries between conversations)

- Status: proposed (implementer, 2026-12-13, during the owner's absence; implemented and deployed for the
  owner's review at M1 exit; reversible: records are plain rows, the API is additive)
- Date: 2026-12-13
- Settles / affects: design §8 (memory), M1.3, review IR-06, R-01, R-09, S-07, S-14, T-05, T-09

## Context

Design §8: persist conversations, summaries, facts, approved decisions and artifact references; the agent
writes working observations; formal decisions need owner endorsement; memory never becomes instructions or
grants; isolate projects and data classes; start with structured retrieval and conventional search, evaluate
embeddings only if needed. Review IR-06: an engineering partner must retain decisions, rationale, rejected
alternatives, preferences, open questions and evidence across sessions, and recognise stale knowledge;
favour SQLite and structured records over a vector store or knowledge graph.

## Decision

1. **Records, not a memory engine.** One `knowledge` table in the control plane database (migration 7):
   project, kind (decision, rejected, fact, preference, question, observation; `profile` and `reference`
   by import only), title, body, rationale, status, class, source, supersession, freshness (`observed`).
2. **GIDEON proposes, the owner decides.** Workers create `proposed` records (`remember`); only the owner
   accepts, rejects or retracts (one-way). Accepting a record that supersedes another marks the old one
   `superseded`; nothing is deleted. The owner's own records are accepted at once.
3. **Scope.** A context sees records of its project whose class is at most its own. The site profile
   (project `_site`, private classes only) is visible to every project's private contexts. Shareable work
   never sees private knowledge; text proposed from a private context is indexed for the release check
   (ADR-0010 R4).
4. **Never policy.** Knowledge reaches the model as a block marked as data; the policy engine never reads
   it. A record claiming authority changes no decision (tested).
5. **Context selection.** Every context carries the accepted and proposed records it may see (owner
   decisions first; at most 60 records / 48 KiB) and the list of reference document sets; references
   (design documents, ADRs: versioned imports) are searched with `recall` (all words must match), not
   loaded. Long conversations are compacted into a summary entry that keeps decisions, rationale, rejected
   alternatives, preferences and open questions.
6. **No embeddings yet.** Word search over a few hundred records is enough at this scale. Revisit with
   evidence: recall misses in real use, or knowledge past a few thousand records. Embeddings would add a
   destination for private text (classification and cost questions) and a dependency.

## Alternatives considered

- Engine-owned memory (Pydantic AI or another runtime's): rejected; Familiar owns state (ADR-0009 P1).
- A vector store or knowledge graph: rejected for now (IR-06; design §8).
- Free agent writes without owner confirmation: rejected; design §8 requires endorsement of formal
  decisions, and unconfirmed notes are visibly marked as such instead.

## Trade-offs and security / operational impact

The owner confirms notes (a small, batched review in the front door). Proposals are capped per assignment
(100). Records count against the control plane database (well under ADR-0004's bounds). Knowledge is part of
the nightly SQLite backup.

## Rollback / migration

Additive: an older binary ignores the table (forward-only migration). Exports are plain rows
(`GET /api/knowledge`).

## Amendment (owner request, 2026-12-16): general conversations and site-wide notes

The owner wanted to tell GIDEON things about the site as a whole (a disk's SMART result, the cluster it runs
in) without picking a project, and to hold conversations that aren't about one project. Before this, the site
scope (`_site`) only held the imported profile, and every note and conversation belonged to one project.

1. **The site scope takes notes.** The owner may record a note in `_site` directly (`POST /api/knowledge`,
   project `_site`, the front door's "General (every project)"). This needs no grant: a note grants nothing
   (decision 4). The profile itself still comes only from an import, and `profile` and `reference` kinds stay
   import-only.
2. **General conversations are conversations whose project is `_site`.** What GIDEON proposes there lands in
   `_site`, and once confirmed it is a site-wide note. The worker marks site-wide notes and tells the model
   when a conversation is general.
3. **Authority still comes only from policy.** `_site` is a conversation scope only if the policy grants it
   (grants with `"project": "_site"`), exactly like any project. With no grant, the front door doesn't offer
   it and the API refuses it (S-20). General conversations don't inherit any project's grants, and they don't
   see any project's notes.
4. **Visibility is unchanged.** Site notes reach every project's private contexts, and shareable contexts of
   `_site` itself when their class allows. Shareable work in other projects never sees them (decision 3).

Rollback: drop the grants and stop offering General. Records stay as plain rows in `_site`. The previous rule
("project required: the site profile is imported") can be restored without a migration.
