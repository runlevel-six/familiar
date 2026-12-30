# ADR-0028: Where models run, how hard they work, and which one summarizes

- Status: proposed (owner's direction, 2026-12-30; accepted when merged)
- Settles / affects: ADR-0003 (the model gateway), ADR-0010 (information flow), ADR-0026 (model classes), ADR-0027

## Context

The provider can process a request anywhere it operates, or only in the US at a higher price. Public code doesn't need
the second; a site's private details may. Separately, every build ran at the model's default effort, and a long
conversation was compacted by the same expensive model that holds it.

## Decision

1. **Public work may run anywhere; everything else stays in the US.** With `"inference_geo": "by_class"` on a gateway
   role, the gateway writes `inference_geo` into each request: `global` when the control plane says the work is
   public, `us` otherwise. The control plane says so only if the work's class is public now (a class only rises), and,
   for a build, its repository is public in the policy and not marked private.
2. **The gateway decides, not the sandbox.** Whatever a worker sends in that field is replaced. No answer, an older
   control plane or an unknown class means `us`.
3. **Costs follow.** A call the provider reports as US-only is charged at `us_inference_multiplier` (1.1). The hold
   assumes that price, because the gateway learns the class only as the call is authorized.
4. **A build's effort is a setting.** `-build-effort` sets the first try; after a failed verification the build
   continues at `-build-retry-effort` if that is higher. A build can be created with its own `effort`, to compare
   levels on finished work.
5. **Summaries may use another model** (`-summary-model`). If it can't be used, the conversation's own model does it.
6. **Nothing changes until it is set.** Each default is the behaviour before this.

## Alternatives considered

- **One location for everything.** Either private details may be processed anywhere, or public builds, most of the
  spending, pay for a protection they don't need.
- **The worker choosing the location.** A builder runs untrusted code; it could send private context anywhere.
- **Raising effort inside a run.** It restarts the prompt cache. A failed verification starts a new run anyway.

## Trade-offs and security / operational impact

- The provider's workspace must allow both locations. Keep its default at US-only, so a request without the field
  stays there. If `global` isn't allowed, public work is refused with a 400.
- "Public" is only as right as the repository's entry in the policy.
- Lower effort can pass weak verification commands with worse work. The review (ADR-0027) is a second signal.
- A summary is what a conversation remembers. Compare a cheaper model's summaries before setting one.

## Rollback / migration

Remove the settings. One new column (migration 33, with ADR-0027's 32): going back past it means restoring the copy
made before the migration.
