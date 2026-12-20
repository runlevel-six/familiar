# ADR-0025: Asking to see another project

- Status: accepted (owner, 2026-12-20; decisions in §4)
- Settles / affects: ADR-0011 (project knowledge), ADR-0020 (repository reads in conversations), ADR-0021
  (next-step proposals); design §4.1 (data classes)

## Context

In the second blind test (2026-12-19 and 20) the owner asked for single sign-on in one app "similar to how you
and I added it to" another. GIDEON couldn't see the other app: a conversation reads only its own project's
repositories (ADR-0020) and searches only its own project's notes (ADR-0011). It said so and designed from
the first app's code alone, and the owner had to confirm the pattern from memory.

The owner's view (2026-12-20): GIDEON should have said "I can't access `<app>` and `<app>-deploy` in this
conversation; can I have access?", and the owner would approve or reject it.

Today the boundary is fixed: no path exists, even with the owner's yes.

## Decision

**GIDEON may ask to see another project, and the owner decides, per conversation.** Nothing widens without
an approval, and an approval widens only that conversation.

### 1. The request

- A new tool, `request_project_access(project, why)`, puts a next-step card in the conversation (ADR-0021 §4),
  of a new kind, `access`. The card says which project and why. It also lists exactly what approving would let
  GIDEON read, and what it still couldn't, with the reason.
- GIDEON is told to use it when a request refers to another project's work ("like we did for X"), and not to
  guess at what that project contains.
- Its `repositories` list and its notes say which projects it has access to in this conversation.

### 2. What an approval gives

For this conversation only, until it ends:

- **The other project's repositories**, read under the same rules as the conversation's own: GitHub only, the
  policy's `repo.read` decision, and the data class rules. Reading raises the conversation's class to the
  repository's, as today. A private deploy repository on Gitea stays unreadable in any conversation, and the
  card says so before the owner decides.
- **The other project's confirmed notes** (decisions and facts the owner accepted), searchable alongside the
  conversation's own and labelled with their project. Proposed notes stay with their project.

Nothing else: no builds on the other project's repositories (a build is proposed in that project's own
conversation), and no access for other conversations.

### 3. Records and revocation

- A table `project_access(conversation, project, decided_by, decided_ns)` holds approvals. A rejection is
  recorded on the card, and GIDEON is told the outcome as for any proposal.
- The approval ends with the conversation. The owner can also end it from the conversation's side column
  ("Access to `<project>` · remove").
- Every read under an approval is audited, as every repository read is, with the approval noted.

### 4. Open decisions for the owner

1. **Scope:** per conversation, ending with it (recommended), or per project pair, lasting until removed?
   Decided (owner, 2026-12-20): **per conversation only.**
2. **Notes too,** or repositories only? (Recommended: both; the notes often say more about how something was
   done than the code.) Decided (owner, 2026-12-20): **notes as well as repositories.**
3. **May GIDEON ask without being prompted,** whenever it notices a reference to another project
   (recommended), or only when the owner names one? Decided (owner, 2026-12-20): **whenever it notices one.**

## Alternatives considered

- **Let every conversation read every project.** Simplest, but a conversation would carry another project's
  context, and possibly a higher data class, without the owner choosing it.
- **The owner pastes what's needed.** It works today, but it's the round trip the owner wants to remove, and
  pasted text loses where it came from.
- **A standing link between projects in the policy** ("project A may read project B"). Durable and reviewed
  in the deploy repository, but it's set ahead of time, and the need shows up in a conversation. It could be
  added later for pairs that come up often.

## Trade-offs and security / operational impact

- **No new credential, broker or egress.** The repository-read broker and policy decide every read as today;
  the decision gains the approval as an input.
- **Data classes hold.** A conversation's class rises to the highest class it reads, so a public conversation
  that reads a private note becomes private, as with its own project's.
- **Audit:** the approval, every read under it, and its removal are recorded.
- **Operator burden:** one card per conversation that needs it.

## Rollback / migration

One new table. Without it, conversations are back to their own project, as today. Cards of kind `access`
that were pending are left as decided "expired".

## Order of work

1. The table, the card kind and the tool, with the repositories list saying what is granted.
2. Repository reads under an approval: listing and read decisions for the other project's repositories.
3. Notes under an approval: search across the granted projects, labelled.
4. Removing an approval from the side column.
