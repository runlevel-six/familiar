# ADR-0026: Model classes, with versions the owner switches

- Status: accepted (owner, 2026-12-23)
- Settles / affects: ADR-0003 (the model gateway), ADR-0002 (policy as data); design §4 (exact effects)

## Context

Familiar was locked to one exact model, written in every grant, the gateway's price and model lists, the control
plane's `-models` flag and a default in the worker. A new version of the same model came out, and the owner asked
how a version should be chosen: pinned, picked from a list, or always the latest of a class.

## Decision

**The owner picks a class. Each class has one current version, and only the owner changes it.**

1. **The policy lists the versions.** `models` names each class and its exact versions, oldest first, each with an
   optional `about` line. A grant's `model-class:opus` is written out to those exact models when the document
   loads. Every decision and audit line still names an exact model, and an unlisted version is never granted.
2. **The owner's choice is one click.** When a class lists a version newer than the current one, Home shows a card
   once: use it for new work, or keep the current one. The Site page changes the choice later, either way. The
   choice can only be a version the policy lists.
3. **Work keeps the version it started with.** An assignment with no model of its own is pinned at its first run.
   A build runs on the model of the conversation that proposed it.
4. **A version can be tried first**, by starting one conversation with it.
5. **The gateway stays the authority on price.** It refuses a model its role doesn't list and prices each by its
   exact id, so a version goes there first.

Without `models` in the policy, the `-models` flag's list applies as before.

## Alternatives considered

- **Always the latest.** A new model proposes, writes code and uses tools differently. Changing it unasked would
  change what every approval and test result was about, and could need a price the gateway doesn't have.
- **A list of versions.** It asks the owner a question they shouldn't need to answer for every conversation.
- **Choosing by editing the policy.** Exact and reviewed, but a switch, and a switch back, would each be a
  deployment.

## Trade-offs and security / operational impact

- **No new credential, broker or egress.** Familiar doesn't ask the provider what exists: someone adds a version to
  the gateway and the policy, and the card follows.
- **Two places to edit for a new version,** on purpose: the gateway prices it, the policy allows it.
- **A library can lag a model.** The worker maps a model its pinned library doesn't know to the one whose request
  rules it shares (`SAME_RULES_AS`); check this for each new version.

## Rollback / migration

One new table (migration 31). An older control plane refuses the newer database, so going back means restoring the
copy made before the migration, and a policy without `models`.
