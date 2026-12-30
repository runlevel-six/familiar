# ADR-0027: A review of each change, and what work costs

- Status: proposed (direction from the owner, 2026-12-30; accepted when merged)
- Settles / affects: ADR-0014 (builds), ADR-0003 (the model gateway), ADR-0022 (park, don't fail), ADR-0023 (Home)

## Context

A build's "verified" meant that the owner's commands passed in a clean environment. Nothing read the change for bugs
those commands miss, or for security problems, and nothing said so: the owner found out by asking. Separately, a
month's model budget ran out without a warning, and holds larger than any real cost paused work that had room left.

## Decision

1. **A second reader reviews each change before it is offered.** `submit_candidate` starts a separate agent with the
   objective, the criteria and the diff, and read-only access to the repository as committed. It doesn't see the
   builder's conversation. It looks for bugs and security problems only.
2. **Serious findings go back to the builder once.** The changed commit is reviewed again, and then goes to the
   verifier with whatever is still reported. The builder isn't sent round a second time: the owner decides.
3. **No review where there is nothing to read:** a change to documentation only, or to version numbers only.
4. **The owner sees the review apart from the checks:** its findings on the build's page, or that it was skipped,
   didn't finish or never ran. The pull request carries only the count. A finding is text from the sandbox, and an
   unfixed hole doesn't belong on a public page.
5. **It advises.** No policy decision, verdict or approval reads it. A review that breaks doesn't stop a build.
6. **The month's budget and an estimate are shown.** Home shows what is left of `-monthly-usd`. A proposed build's
   card shows what finished builds like it have cost, and suggests a limit with room for the dearest.
7. **A hold is closer to the cost.** While an execution's last prompt is still in the provider's cache, the part the
   next prompt repeats is held at the cache-read price. The gateway compares hashes of the prompt's parts, by
   execution, and keeps no text.

## Alternatives considered

- **The reviewer in its own pod, like the verifier.** Stronger isolation from the code it reads, but a second
  sandbox start, another credential and another state for every build, for a result that authorizes nothing.
- **Blocking a build on its findings.** A model's opinion would then decide what the owner may see.
- **The builder reviewing itself.** It defends what it just decided; a reader without its conversation doesn't.
- **A one-hour cache.** Its writes cost more on every call. Repeating the last request with no output, only while a
  long command runs, costs one cache read.

## Trade-offs and security / operational impact

- The reviewer runs in the builder's sandbox, and reads untrusted code that could mislead it or tamper with its
  result. The owner's review of the diff stays the control (S-10); the page says a clean review isn't proof.
- It costs model calls, on the build's own limit.
- A hold is an estimate. If the provider drops its cache early, a call costs more than was held: it is charged in
  full when it settles and the next call is refused, so work can pass its limit by about one prompt's write.
- The monthly budget informs. The gateway's hourly and daily caps and each assignment's limit are what stop spending.

## Rollback / migration

One new table (migration 32). An older control plane refuses the newer database, so going back means restoring the
copy made before the migration. A builder image from before this offers no review, and the page says none ran.
`FAMILIAR_BUILD_REVIEW=0` in the builder turns reviews off.
