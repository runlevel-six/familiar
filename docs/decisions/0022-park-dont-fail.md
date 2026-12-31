# ADR-0022: Park, don't fail: work that waits keeps its place

- Status: accepted (owner, 2026-12-19; decisions in §6)
- Settles / affects: ADR-0005 (durable execution: deadlines and the state diagram), ADR-0014 (builds), ADR-0015
  (sandbox lifecycle), ADR-0021 (change threads); design §6.1

## Context

The owner wants to hand GIDEON a task, walk away for hours, and come back to find it still knows where things
stand. The first blind test of change threads (ADR-0021, 2026-12-17 to 19) ran one request from conversation to
production. The work itself went well. The limits around it did not: four times, something ended work that
should only have waited.

| What happened | What ended it | Fixed since? |
|---|---|---|
| The conversation's first turn read a repository and ran out of steps | per-turn step limit: failed | yes, waits (4b8bcdf) |
| A turn's record was refused | an unexpected error: failed | yes, waits; failed conversations resume (dfbba5b) |
| A build sat in verifying with no verifier (a re-verify bug, 5b8c853), overnight | **the 6-hour deadline: failed** | the bug, not the class |
| Every build pod was refused (a memory cap mismatch, 92d7219) | **three sandbox start failures: failed** | the cap, not the class |

Earlier (2026-12-16), a build that hit its spend limit restarted from the base branch and lost its work so
far. That one is fixed: builds save their work to their branch every 5 minutes, and a limit can be
raised while work runs (e25d683).

Each fix so far turned one limit from "fail" into "wait". This ADR makes that the rule, for the limits that
remain:

- **A build's deadline is wall-clock time, fixed at submit** (6 hours; retries never extend it). It keeps
  running while the build is deferred by admission, waiting for a verifier, or waiting for the owner. A build
  that waits long enough dies, whatever it was waiting for.
- **Familiar's own faults fail the work.** Sandbox start failures and lost leases fail it after a few attempts.
  What failed was Familiar, not the work.
- **A conversation's deadline is 7 days**, so walking away for a week ends it (resumable since dfbba5b, but by
  hand, as a repair).
- **Resuming loses the run's in-flight state.** The saved branch carries the files, but the next run is not
  told what the last one was doing, which commands were cut off, or why it stopped.

### What other assistants do (survey, 2026-12-18 and 19)

We looked at general assistants (ChatGPT dots and scheduled tasks, Claude chat with Cowork, Gemini, Manus,
Copilot Tasks), coding agents (Claude Code on the web and Projects, Codex, the Copilot coding agent, Devin,
Factory, Grok Build) and operations agents (AWS DevOps Agent, Azure SRE Agent, Datadog, incident.io, Rootly).
The patterns that recur, all compatible with owner approval for every outward action:

- **Sleep, not end.** Claude's cloud sessions stop their environment when idle, keep the disk, and on return tell
  the agent which commands and sub-tasks were stopped. Devin sessions sleep instead of ending, wake when
  messaged, and say when the sleep was the platform's fault.
- **A limit pauses.** dots show "Paused • Tap to resume" and keep their state; ChatGPT scheduled tasks pause
  until an approval is given; Devin's budgets block new work rather than kill running work; AWS's cost guardrail
  stops at the budget and offers a cheaper next step.
- **A state file read at every start.** Claude Projects' memory file is read by every new thread; Azure's
  `overview.md` is loaded into every conversation, and a summary is written when a thread goes quiet.
- **A circuit breaker.** Manus pauses a trigger when the same failure repeats, and asks for a test run before it
  resumes.

What we don't copy: auto-merge, autonomous modes, and unattended runs that skip approval by default.

## Decision

**Only the work, or the owner, ends the work.** A build fails when its checks fail and its attempts are spent,
or its objective can't be met. A conversation or build ends when the owner ends it. Everything else (a limit, a
wait, a fault in Familiar) **parks** it.

### 1. Parked

- **Parked work holds no compute.** Its pod is stopped, as for a suspension today. It keeps its record: the
  conversation history, the build's saved branch and its record, the thread, the spend so far.
- **It says why, in words, and what would continue it.** One of three reasons:
  - **Needs you:** a limit the owner set was reached (spend, work time, steps), or a decision is pending.
    Continuing is an owner action: "Raise limit…", "Give it more time…", a reply, or an approval.
  - **Waiting:** on something outside Familiar that it watches (CI, a merge, a release, a deployment). It wakes by
    itself when that happens (ADR-0021's watcher), and costs nothing meanwhile.
  - **Familiar's fault:** a sandbox that wouldn't start, a lost lease, a verifier that never ran. It retries by
    itself with backoff, within the limits the owner already approved (§3).
- In the state diagram parked is the existing `suspended` and `blocked`, with the reason recorded (a limit
  suspends, as the spend limit already does; a pending decision blocks). No new state, and no new exit from a
  terminal state.

### 2. Two clocks instead of one deadline

A deadline today does two jobs: it bounds how long the work may run, and how long an approval stays good. They
split:

- **Work time** counts only while the work holds compute (admitted, running, verifying with a verifier). Parked
  time doesn't count. A build's default is 9 hours of work (§6.3); a conversation's turns are bounded by their step
  limit as now. Reaching it parks the work as **needs you**, with "Give it more time…" (like "Raise limit…"): the
  owner extends it, or ends it.
- **The approval's lifetime** is wall-clock time from the owner's last approval or message: 30 days by default,
  instead of a build's 6 hours and a conversation's 7 days. When it lapses, parked work is closed as
  **expired**: the existing `cancelled` state with the reason "expired", not a failure. An expired build can be retried
  in its thread (ADR-0021), and an expired conversation resumed (dfbba5b). Both are explicit owner actions, each
  a fresh approval.

The guardrail stays: the owner still bounds both how long the work may run and how long their approval holds.
What changes is that waiting no longer spends either.

### 3. Familiar's faults retry, then stop and say so

- **Sandbox start failures and lost leases** go back to the queue with backoff, as now, but don't count toward
  the build's attempts. Attempts are for the work's own failures.
- **A circuit breaker.** When the same fault repeats (the same reason three times in a row), the work parks as
  needs you, with the reason: "Familiar couldn't start this build three times: the admission policy refused the
  pod." It doesn't retry by itself after that. "Try again" is the owner's.
- **A watchdog for waits that nothing will end.** A build in verifying with no verifier execution, or queued
  past its backoff with nothing in admission, for 30 minutes, is reported as Familiar's fault and re-queued. Each
  of those is a bug; the watchdog makes it visible within half an hour and not a silent overnight death.
- Retrying within the approved limits adds no authority. Spend still counts, and work time counts only while a
  run holds compute.

### 4. The resume note

Whenever work parks, Familiar writes a **resume note** into its record. Most of it is facts the control plane
already has; one part is the model's own words:

- **Where it was:** the stage (building, verifying, PR open…), the saved branch and its commit, the last
  checkpoint's time.
- **What was cut off:** the commands and tool calls in flight when it stopped, and whether they finished. A
  builder stopped mid-test is told "your `go test ./...` was stopped; rerun it", not left to guess.
- **Why it parked**, and what continues it (§1).
- **The model's own note**, when the stop was orderly (a limit, a wait): two or three sentences on what it was
  doing and what it meant to do next. A crash has no note; the facts above stand alone.

The next run starts from the saved branch, the build's record and the resume note. Not a replay of the whole
transcript: that keeps resuming cheap. For a conversation, GIDEON's next turn gets the thread's resume notes
with its history; conversations already compact long histories into a summary.

### 5. What the owner sees

This ADR changes what is recorded and how work stops. How it's presented, a "where things stand" view grouped by
what needs the owner, a "since you were last here" recap, and phone notifications, is the front door's, in the
next ADR. The data it needs is fixed here: every parked item carries its reason class, its words, what continues
it, and its resume note.

### 6. Open decisions for the owner

1. **The approval lifetime:** 30 days (recommended, like Claude's idle sessions), or another length? Decided
   (owner, 2026-12-19): **30 days by default, as a site setting the operator can change** (the control plane's
   `-approval-lifetime`, set in the deploy repository, so a change is a reviewed merge). Cards show the lifetime
   that applies.
2. **Familiar's faults retry by themselves** within approved limits, up to the circuit breaker (recommended)? Or
   does every retry wait for the owner? Decided (owner, 2026-12-19): **retry by itself only when there is good
   reason to expect a different result, and stop early when a retry would spend model money on a likely repeat.**
   So each fault reason is classed:
   - **Transient** (admission deferred for memory, a node under pressure, a lost lease, a network error to a
     broker): retried with backoff, up to the circuit breaker.
   - **Deterministic** (a pod refused by admission policy, an image that can't be pulled, a configuration
     error): parks as needs you on the **first** occurrence. Trying again can't change it.
   - **Unknown:** treated as deterministic.
   - A retry that would repeat model work (a run lost after it started) is retried once from its last
     checkpoint, then parks. A retry before any model call (a sandbox that didn't start) costs nothing and may
     run up to the circuit breaker.
3. **A build's work time:** keep 6 hours (recommended: it was set for running time, and waiting no longer counts),
   or change it? Decided (owner, 2026-12-19): **9 hours**, a full night's work while the owner is away; the
   spend limit still bounds it.

## Alternatives considered

- **Longer deadlines.** One line each, and it would have saved the overnight build. It lost because it hides the
  cause (the build was waiting on a bug, and nothing said so) and lengthens every approval without the owner
  choosing to.
- **Keep the pod while waiting.** Instant resume, and nothing is cut off. It lost on memory: an idle builder
  would hold its full memory request for hours, which a small cluster can't spare.
- **Snapshot the sandbox's disk**, as Claude's cloud sessions do. Closer to "nothing lost" than a saved branch,
  but it needs storage for Kata pod disks and a restore path. The branch already carries the files that matter;
  build caches refill. Revisit if resumed builds spend much time rebuilding caches.
- **Make every limit a failure, and make retry easy.** That's where we started. Retry in the thread (ADR-0021)
  helps, but each failure still needs the owner to notice, understand and act, which is what walking away
  can't give.

## Trade-offs and security / operational impact

- **No new privilege, credential or dependency.** Every continuation that adds money, time or authority is the
  owner's, as now. Retries for Familiar's faults run inside limits the owner approved, under the same admission
  and policy checks.
- **Invariants:** S-04 holds, and approvals remain exact-effect (ADR-0016). An approval's lifetime grows from
  hours to days, but only for work the owner already approved; the owner ends parked work with one click, and
  the work time still bounds how long it may run.
- **Database:** two columns on assignments (work time used, approval expiry) and the resume note as a record
  entry. Parked work is a row, not a pod.
- **Operator burden:** less. The owner hears "needs you" once, with the reason, instead of finding a failure.

## Rollback / migration

- **Migration:** existing assignments get work time from their history and an approval expiry from their
  deadline. Nothing running changes state.
- **Rollback:** the scheduler can go back to the wall-clock deadline (`deadline_ns` stays), and parked work fails
  as before. The resume note is an extra record entry, harmless to an older reader.

## Order of work

1. **Two clocks** (§2) and expiry: the change that would have saved the overnight build.
2. **Faults don't spend attempts; circuit breaker; watchdog** (§3).
3. **The resume note** (§4), first for builds, then for conversations.
4. **The reason class and words on every parked item** (§1), for the front door ADR to show.

Then a second blind test from a fresh request, with the owner walking away at least once mid-build.

## Implementation record

- **Step 1, two clocks (2026-12-19).**
  - Migration 26: `work_limit_ns`, `work_used_ns`, `active_since_ns`. Work time accrues in every state change
    into or out of admitted or running.
  - The owner's builds and conversations get a deadline of at least `-approval-lifetime` (default 720h). Every
    owner action on one extends it: a message, an approval, a decided build or thread proposal, a raised limit,
    a resume. When it lapses they are cancelled with "expired: …", not failed. Scheduled and triggered work
    keeps its wall-clock deadline.
  - A build gets `-build-work-time` (default 9h). At it, a running build is suspended ("work time: …"), and
    `POST /api/assignments/{id}/worktime` (owner, at most 72 hours) raises it and resumes the build.
  - Front door: a Work time card with "Give it more time…", a paused banner, "stays open until …", and an
    expired conversation can be resumed.
  - Tests: six in `worktime_test.go` (one: work running before the migration is not charged), `TestWorkTimeEndpoint`, three checks in `composer_test.mjs`.
  - Known limit until step 2: a build pod still stops at the execution token's lifetime (2 hours), and that
    counts as a lost lease, which spends one of three attempts. Until faults stop spending attempts, a build gets
    about 6 hours of work, not 9.
- **Step 2, Familiar's faults (2026-12-19).**
  - A fault reason is transient when it carries a status of 408, 409, 429 or 5xx, or names a network error. Any
    other status (a 422 admission refusal, a 403) or an unknown reason is a refusal.
  - Sandbox start failures cost no model money. For the owner's work, a refusal waits for the owner at once, and
    a transient fault retries with backoff up to 3 times, then waits. Both wait as blocked, with a reason
    beginning "familiar: ". A reply tries again with a fresh count.
  - A lost run (its lease expired) that saved progress during the run continues from it, and the count starts
    again. Progress is the run's own record reaching the history, which the builder's 5-minute save sends along
    with its branch push, or a checkpoint. That covers the builder pod stopping at its 2-hour lifetime, which closes step 1's known
    limit. A run that saved nothing is tried once more, since it repeats model work, then waits.
  - Watchdog: a build in verifying with no verifier started for 30 minutes waits for the owner. The other half
    of §3's watchdog (queued with nothing in admission) isn't built: admission already reports its deferrals.
  - Scheduled and triggered work fails as before.
  - Front door: a banner says the work is waiting because of a problem in Familiar, not in the work.
  - Tests: seven in `faults_test.go`, one more check in `composer_test.mjs`.
- **Step 3, the resume note (2026-12-19).**
  - Whenever the owner's work stops part-way, the control plane appends an evidence entry
    `{"resume": true, "text": …}`. That covers a lost run (continuing, retried or waiting), the work-time limit,
    and the verifier watchdog.
  - The note gives the facts from its records: when the run started and stopped, and why. It says when its
    record (and for a build, its workspace) was last saved and how long before the stop; that anything after
    that, including a command in progress, didn't finish; the build's branch and last candidate; and what comes
    next.
  - The builder's brief and GIDEON's turns label it as Familiar's note, not verification or research. The front
    door shows it as "Where the last run stopped".
  - The model's own words come from its existing stop reports (step and spend limits), so no extra model call is
    made at a stop.
  - A history that is full goes without the note; the stop still happens.
  - Tests: `TestResumeNotes`, `TestResumeNoteAtWorkTime`, a builder and a worker test, a front-door check.
- **Step 4, reason classes (2026-12-19, with ADR-0023's Home).** Each assignment carries `Wait`: `needs_you`,
  `familiar`, `your_turn`, `working`, `waiting` or `done`. It is worked out from the state and the reason
  prefixes the earlier steps set: `budget: `, `work time: `, `familiar: `. Test: `TestWaitClass`.
- **Scheduled work waits too (2026-12-30, amends steps 1 and 2).** A run of a responsibility that reaches its spend
  limit, the gateway's cap, the provider's limit or its step limit waits for the owner instead of failing: its
  deadline moves to at most 72 hours after it stopped, never past half its period, so it is out of the way of the
  next one. An alert-triggered run keeps its own deadline. Phone notices cover both, stopped and failed.
  - Tests: `TestScheduledWorkParksAndIsAnnounced`, `TestParkTime`,
    `test_scheduled_work_that_is_refused_waits_and_keeps_what_it_read`.
