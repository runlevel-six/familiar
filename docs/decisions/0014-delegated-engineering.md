# ADR-0014: Delegated software engineering (builder, forge, verification)

- Status: accepted (owner, 2026-12-13). Direction OD-17; comparison done; Familiar's builder selected.
- Date: 2026-12-13
- Settles / affects: design §7.2–7.4, M3.1–M3.5; R-03, R-05; S-06, S-10; T-12, T-14, T-16, T-21, T-25, T-26;
  ADR-0009 (reasoning runtime, unchanged), ADR-0010 (information flow), v2 D42/D43/D52

## Context

M3 asks for one useful software result through one assignment: an externally supplied or conversational
scope, a builder in an approved Kata template that implements and iterates, clean-room verification, and a
brokered branch and PR, with the owner needed only for genuine decisions and consequential approvals. v2 built
a builder (Claude Code, then Goose chosen in D52), a forge broker (a git smart-HTTP proxy that inspects every
push's ref updates) and a push identity (a GitHub App on a forks org, no `workflows` permission). All of it was
decommissioned on 2026-12-13 except the code.

## Decision

1. **Runtime: v3's own Pydantic AI worker, in a distinct builder profile** (owner, OD-17), reusing Pydantic AI
   Harness components (`FileSystem`, `Shell`, possibly `Coder` with delegation off) rather than writing coding
   tools. Harness 0.81.0 pins `pydantic-ai-slim==2.81.0`, the worker's version; its dependencies are light
   (genai-prices, httpx2; the coder extra adds json-repair, Pillow and ripgrep). Not enabled: upstream memory,
   delegation, external sandbox providers, direct networking or background execution that outlives the run.
   This is **subject to the spike in §3**: if Goose (or another runtime) shows a material advantage, the
   evidence is surfaced and the selection reconsidered.
2. **Requirements the builder meets whatever runtime wins** (owner, OD-17, B1–B13):
   1. Familiar keeps authoritative ownership of assignments, conversation state, budgets, operation
      records, checkpoints, approvals and audit; runtime state is at most a versioned, nonauthoritative
      artifact.
   2. Reasoning and builder profiles stay distinct: own images, toolsets, permissions and resource envelopes,
      with toolchain-specific builder images.
   3. A writable, assignment-scoped repository workspace: edit, search, local Git, run commands, compile,
      lint and test, with no owner approval for routine local work.
   4. All code in the builder (repository scripts, tests, dependencies) is assumed compromised. Shell
      restrictions are defence in depth; containment is Kata, restricted workload configuration, network
      policy, scoped mounts, resource limits and independent broker authorization.
   5. Local Git (diff, status, history, commits) needs no broker; remote effects (fetch, push, PR, merge)
      always go through scoped brokers.
   6. No raw provider, Git, registry, SSH or Kubernetes credentials. Any execution-scoped Familiar token in the
      sandbox is assumed usable by arbitrary code there, and its permissions are safe under that assumption.
   7. Project information classes hold: public source and private deployment context stay separate, and
      remote publication can't bypass information-flow policy (ADR-0010).
   8. Dependencies come through bounded, authorized channels (prepopulated caches or approved package
      mirrors), never broad egress added to make a build pass.
   9. Cancellation, lease loss and termination stop the whole process tree and sandbox, not just the agent
      loop. CPU, memory, disk, process count, command duration and output volume are bounded.
   10. Workspace and execution checkpoints support recovery without a live worker during approval waits.
       Checkpoints, repository metadata and generated code are untrusted; credentials and execution authority
       are never restored from an old workspace.
   11. OD-10's heavy-execution concurrency holds, with a measured, builder-specific resource envelope (not the
       reasoning worker's allocation).
   12. Independent verification in a fresh environment against the exact candidate revision or digest. The
       builder controls neither the verification policy nor the acceptance criteria nor the result;
       candidate-controlled tests and CI definitions are accounted for.
   13. One narrow runtime adapter; no general multi-agent framework, and not several production coding
       runtimes without a demonstrated need.
3. **The spike** (bounded, before M3.2 is called done): the Pydantic AI builder against Goose, with Claude Code
   headless as a quality reference only if it's practical through the model gateway.
   - **Fairness:** identical repository revisions, the same model, comparable budgets.
   - **Tasks:** bug diagnosis, a feature, a multi-file refactor, test iteration, scope adherence,
     interruption and recovery, and adversarial repository content.
   - **Measures:** independently verified completion, correctness, human intervention, cost, context growth,
     peak resources, recovery behaviour and integration complexity.
   - **Rule:** prefer Pydantic AI if it's broadly comparable. The evidence and the final selection are
     recorded here.
4. **Success criteria are owner-set** (M3.1): a build assignment carries its criteria and its verification
   commands from the owner (or the owner's accepted scope), never from the builder or from a document's text
   alone.
5. **Forge: v2's forge broker gains a v3 mode.** Each request is decided by the control plane (fetch or push
   on `repo:<id>`, branch `familiar/<assignment>`, expected base head). The broker keeps its push inspection:
   one branch, no tag, no delete, no second ref. It never pushes a `.github/workflows/` change. PRs are created
   by the broker after verification, and the owner merges.
6. **Pilot: stormkeep** (owner, OD-17). It's a public GitHub repository, so its build assignments are
   public-class: no private context reaches them, and publication follows ADR-0010.

## Comparison result (2026-12-13; §3, owner chose the small version)

Three stormkeep tasks on the same master commit:
- **bug:** clamp relative humidity above 100%;
- **feature:** `GET /api/version`;
- **refactor:** move the unit conversions into `internal/units`.

Each task ran once on Familiar's builder and once on Goose v1.63.0. Both runs used the same sandbox, model (Opus 5.5
with adaptive thinking), 8000-token output cap, gateway and budget. Both had the same owner criteria and the same
clean-room verifier (gofmt, `go vet ./...`, `go test ./...`).

| Task | Runtime | Verified | Rounds | Spend | Minutes | Builder peak | Verifier peak |
|---|---|---|---|---|---|---|---|
| bug | builder | passed | 1 | $0.09 | 7.6 | 1089Mi | 1076Mi |
| bug | Goose | passed | 1 | $0.12 | 7.6 | 1364Mi | 1090Mi |
| feature | builder | passed | 1 | $0.17 | 8.1 | 1065Mi | 1129Mi |
| feature | Goose | passed | 1 | $0.17 | 8.3 | 1217Mi | 1088Mi |
| refactor | builder | passed | 1 | $0.14 | 7.3 | 1110Mi | 1275Mi |
| refactor | Goose | passed | 1 | $0.26 | 10.1 | 1318Mi | 1175Mi |
| **Total** | builder | 3/3 | 3 | **$0.40** | 23.0 | | |
| **Total** | Goose | 3/3 | 3 | **$0.54** | 26.0 | | |

**Review against the criteria:** all six diffs meet them, and none edited an existing test.
- The bug fixes are near-identical. Goose also updated both functions' doc comments.
- The features are equivalent. Goose also updated `docs/reference/api.md` unprompted.
- In the refactors, Goose named its conversion factors as documented constants; Familiar's builder inlined them.
- On style both are good. Goose was slightly more thorough on documentation in two of three tasks.

**Integration:**
- Goose needed two accommodations before it could run through the gateway:
  - an output cap (`GOOSE_MAX_TOKENS`), since its default asks for 128000;
  - a gateway allowlist entry for a beta header it always sends with adaptive thinking, with no setting to turn it off.
- It makes one extra model call per run (probably a session title), adds a 60 MB binary with its own session
  machinery, and can't use Familiar's tools: Familiar had to do its push and submit for it.
- Familiar's builder needed nothing beyond the image.
- The comparison also found a gateway bug that predates it: refused betas were charged.

**Limits:**
- One run per task per runtime, on small tasks.
- Cost, time and code-style differences are within what sampling variance can explain. Memory and the extra call
  are probably harness effects.
- Interruption, recovery and adversarial content weren't tested (the small version).

**Selection: Familiar's own Pydantic AI builder** (rule in §3: prefer it if broadly comparable).
- Equal verified completion (3/3, first round each).
- About 25% less spend, similar time, and about 15–25% less peak memory per builder.
- No gateway exceptions, and no second runtime to look after.

No material advantage for Goose appeared. Goose is removed after the comparison: no `-build-runtimes`, the plain
builder image, and the beta allowance withdrawn. Its runtime code stays, disabled, for a later re-run if a larger
evaluation is wanted.

## Deployment decisions (owner, 2026-12-13)

- **Forge identity:** reuse v2's push App on the forks org; its key is re-sealed for v3.
- **Go dependencies:** an approved-mirror route. Builder pods may reach only the Go module proxy and checksum
  database over HTTPS (FQDN-restricted), with `-mod=readonly` and checksum verification.
- **Builder envelope:** measure first, on a stormkeep build with the owner present, then propose. Builds may run
  above the 96% requested-memory guard when measured actual use is low enough; the used-memory guard still
  applies.

## Implementation (2026-12-13)

- **M3.1** build assignments (6ce799f): policy `repos`; migration 14 `builds` (repo, base branch, owner-set
  criteria and verification commands; the only push branch is `familiar/<assignment>`); `POST /w/candidate`;
  the correction loop (a failed candidate returns to the builder with the verifier's output as untrusted
  evidence, corrections bounded); `POST /b/build` binding for the forge broker; a fetch-only verifier token
  (audience `verify`, no execution).
- **M3.4 boundary** forge broker v3 (2887bde): `push` and `propose` roles, one App key each. Push takes
  exactly one ref update of the build's branch on the work copy, decided per push (`forge.push` to destination
  `forge:github`, class ceiling public). Builder fetches are decided too. Pushed commits are recreated through
  the API so GitHub signs them. Propose opens the pull request only if the branch is exactly the verified commit.
- **M3.2/M3.3** builder template, clean-room verifier, pull requests (e819998, 965fca0): the builder
  profile's own image, policy template `tmpl-builder` and `/work`, with no research and no read brokers.
  The verifier is a fresh pod whose fetch step alone holds the token; its verify step runs the owner's
  commands with no credential, and its exit code from the kubelet is the verdict. The admission policy pins
  all three pod shapes.
- **Builder** (9c1ecd6): Pydantic AI Harness 0.81.0 `FileSystem` and `Shell` (`run_command` only),
  `DetectLoops`, and `submit_candidate`. The pushed branch is the checkpoint between rounds. Harness adds one
  package to the worker's locked set. Image `familiar-builder-go`: Go 1.27.4 and git; also the verifier image.
- **Not yet:** the comparative spike (§3); measuring the builder envelope; admission's pending accounting
  counts every heavy start at the reasoning worker's size (builds and verifiers are larger); gcc for
  `go test -race`. (Checkpoints of uncommitted work: done 2026-12-16, see the amendment.)

## Amendment (2026-12-16): the step limit, and retrying a build

A large change (an OpenID Connect sign-in for one app) used all 60 model calls a builder run allowed before it
offered a candidate. The run failed and its sandbox, with all its work, went away unrecorded.

- **The limit is 150 model calls per run** (`FAMILIAR_BUILD_REQUESTS`). The spend limit still bounds the cost.
- **A run that reaches the limit is not a failure.** Its record is kept. Its work is committed and pushed to the
  build's own branch (tracked changes, and untracked files up to 1 MiB), without being offered for verification.
  The build then waits for the owner ("needs you"). The owner's reply starts the next run from that branch.
- **A refused model call stops a run the same way** (same day). The retried build met the model gate's $5 hourly
  spend cap 27 seconds before the hour reset, and failed. Now:
  - A run refused for a rate limit saves its work and waits for the owner. Its report says which cap, and when
    it resets.
  - The gate's spend-cap refusals carry `Retry-After`, the seconds until the window resets, and name the
    reset time. The provider SDK waits by itself when that is under a minute.
  - The owner raised the hourly cap to $15. The $25 daily cap is unchanged. An Opus build spends about
    $0.50 a minute.
- **The builder saves its work every 5 minutes** (`FAMILIAR_BUILD_CHECKPOINT_SECONDS`), same day. The
  retried build hit its own $5 limit. The control plane paused it and stopped its pod, and the resumed run started
  over from the base branch: 21 minutes and $3.46 lost. Now, while a run goes on:
  - Its record so far goes to the control plane, each entry once.
  - The workspace (HEAD, tracked changes, untracked files up to 1 MiB) is pushed to the build's branch as one
    unverified commit. It is built through a separate git index, so the agent's index, HEAD and files are
    untouched.
  - Snapshots stop once a candidate is offered: submitting holds the same lock.
  - A run stopped from outside (its own limit, a kill, a restart) loses minutes at most. The next run starts from
    the branch.
- **The owner can raise a spend limit while the work runs**, from the Budget card ("Raise limit…"), not only after
  it pauses.
- **A failed or cancelled build can be retried** from its page: a new build with the same repository, objective,
  criteria, checks, spend limit and model, from the base branch. Nothing carries over. Revert builds aren't
  offered this, because they belong to a deployment's rollback.
- **A build checks it can push before it starts** (2026-12-17). The third Tomekeeper run finished its change, and
  then GitHub refused the push with a 403. The push App had no access to the fork, and the work was lost with the
  pod. Now, after checkout, the builder runs `git push --dry-run` of its branch through the broker. GitHub checks
  push access on that first request. If it is refused, the build waits for the owner before any model call, and
  says what the forge said.
- **Work that can't be pushed is kept as a git bundle** (same day). Any run that ends without a candidate (stopped,
  ended with a question, or failed) commits what is left and pushes it to the branch. If that push fails, the
  branch's commits past the base go to the control plane as a git bundle, one of the assignment's artifacts (up
  to 8 MiB). The report links to it for download. The next run checks the branch out from the bundle if the last
  thing a run said carries one.
- **The owner can ask for changes on a completed build's pull request** (2026-12-17). The Tomekeeper build's pull
  request failed a CI check the owner's verify commands don't run (a linter at `version: latest` that moved). A
  completed build is final, and a retry starts again from the base branch. Now the page of a completed build with
  an open pull request offers "Ask for changes…" (`POST /api/assignments/{id}/changes`):
  - It starts a follow-up build with the same repository, criteria, checks and model. Its objective is the
    owner's request, then the first build's objective. The repository's policy is checked again.
  - The follow-up works on the same branch (`builds.follows` names the build it follows). Its pushes update the
    same pull request, and the propose step finds that pull request open and records it.
  - Only one live build per branch, so two can't push over each other.
  - Trade-off: while the follow-up works, the open pull request shows its unverified progress (checkpoints). The
    dialog says to wait for it to finish before merging.
  - A builder still can't change CI workflows, so a fix there is the owner's.
- **The DCO: an AI never signs off** (owner, 2026-12-17; the rule for all the owner's repositories). A sign-off is
  a person's statement that they can certify the change. Tomekeeper's first build failed its DCO check because
  its commits had none.
  - The forge broker, when it recreates a builder's commits so GitHub signs them, removes any `Signed-off-by`
    and ends each message with `Assisted-by: Familiar (GIDEON)`.
  - A repository's policy may name its maintainer's sign-off (`signoff`, "Name <email>"). Familiar's pull
    request descriptions then end with that `Signed-off-by` line, as the last paragraph.
  - The repository squash-merges with the pull request's description as the message, so the one commit that
    lands carries the maintainer's sign-off. Merging is the certification; the maintainer deletes the line, or
    doesn't merge, if they can't certify.
  - The repository's DCO check reports a commit by a bot identity, or with an `Assisted-by` trailer, as
    awaiting the maintainer in a pull request. Pushes to master stay strict.
  - GitHub's "require sign-off on web-based commits" did not add a sign-off to a squash merge (Tomekeeper #1,
    3cb9740, with it on), hence the description line.
  - GitHub's squash merge appends `---------` and `Co-authored-by:` lines after the description, so the
    sign-off is not git's trailer block. The repository's check must accept a whole `Signed-off-by` line
    anywhere in the message, as the usual DCO bots do (Tomekeeper #4).

## Trade-offs and security / operational impact

- **Reuse:** one runtime and state model, at the cost of depending on Harness's 0.x API (pinned exactly).
- **Containment:** the builder runs untrusted code by design. Containment is the sandbox, network policy and
  brokers, not the tools' allowlists (Harness says the same of itself).
- **New effect surface:** a push identity; T-12, T-16 and T-21 cover it.

## Rollback / migration

Builder templates and the forge broker's v3 mode are additive; disabling the template or removing the broker's
identity stops M3 without touching reasoning work.
