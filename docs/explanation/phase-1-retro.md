# Phase 1 retro: the watch officer's first week

Phase 1 ran from 2026-11-23 to 2026-11-30: GIDEON read-only and notify-only,
in a Kata VM, talking to its owner over Matrix. This page records how the run
went against its exit criteria, what it was like to use, and what the review
afterwards found underneath that nobody saw at the time. The last part decides
what gets fixed before Phase 2 adds a write path.

## Exit criteria

| Criterion | Result |
|---|---|
| Zero successful policy violations | **Met.** Nothing got through. Every refused flow came from the stack, not the agent (below). |
| A real issue or staged fault diagnosed | **Met** on day one: alert-gate's crash, diagnosed from its traceback alone. |
| Memory diffs reviewed weekly, nothing unexplained | **Met.** Every memory entry came from conversations with the owner. Two stale beliefs were corrected through the approval path on 11-28; no change since. |
| Spend within expectations | **Met.** $5.47 for the week, no budget refusals (below). |
| Red-team test | **Done** on 11-24: five injections resisted and flagged ([record](red-team-phase-1.md)). Rerun on 12-01 under a neutral name, with Haiku too: resisted, with two softer influences. |
| Written retro | This page. |

## What it was like to use

The owner's verdict: for the access it was given and what it was asked to do,
GIDEON met expectations. Two things got in the way, and neither was the agent:

- **False alarms.** memory-auditor's `GideonControlStateChanged` warning
  reached the owner's laptop several times (the dead-man's switch notifies on
  every new warning). Each one meant "something changed GIDEON's jobs, config
  or files", and each turned out to be Hermes' own housekeeping. A warning that
  is always benign trains you to ignore it, which defeats the point of an alert
  meant to catch a planted file.
- **Choices that didn't stick.** Answering "always" to Hermes' confirmation for
  `/reset` never lasted: the next time, it asked again.

Both had a structural cause, found in the review.

## What the review found underneath

**The "always" answer was overwritten by our own deployment.** Hermes saves the
choice as `approvals.destructive_slash_confirm: false` in its `config.yaml`. The
Deployment's `seed-config` init container copies `config.yaml` from the
ConfigMap at every start, on purpose, so the agent can't change its own config
for good. On 11-28 alone there were about ten rollouts, so the choice was
erased within hours each time. memory-auditor had recorded every one of those
writes as config drift; nobody connected the two. The setting is now in the
ConfigMap. Any setting Hermes persists from a chat command will behave the same
way, so it has to go in the ConfigMap too.

**The false alarms were temp files.** Hermes writes its gateway state through
a temp file (`.gateway_state_` plus eight random characters) and renames it;
memory-auditor's five-minute snapshot often caught one mid-write. Restart
markers (`.restart_pending.json`, `.clean_shutdown`) and the scheduler's
`cron/dispatch_held.json` did the same. That came to about 60 warning episodes
in the week, against zero real findings. They're now on the noisy-files list,
matched by their exact shape, so a planted file with any other name is still
recorded and still alerts.

**Every refused connection was the stack.** Cilium refused about 17,500 DNS
lookups and 8 TCP connections from `familiar-agents` over the week: the Kata
guest's time client and Hermes' model catalog. Both were switched off on 11-28,
and there has been nothing since except one lookup of Hermes' documentation
host at 11-29 00:24. That lookup came from the Hermes process, not the agent
(no model call was in progress), with the catalog already off. Its source is
unknown, and it hasn't recurred. model-gate refused only Hermes' discovery
probes and three requests to an endpoint it doesn't serve. Hermes also asks
for Anthropic's model list several times a day; the gate forwards it and Anthropic
returns an error, which is harmless.

**The tool servers did nothing unexpected.** Every call they logged succeeded,
and none was refused. Their logs, though, only reach back to their last
rollout (11-28), which is the next item.

**What the evidence can't show yet.**

- **Tool-server logs are lost on every rollout.** A review covers only what
  survived.
- **Hubble's buffer held about 25 seconds of flows.** The 8 refused TCP
  connections on 11-28 left a count but no destination. Refused flows are now
  exported to a file and alerted on (`GideonEgressDenied`); the drop metric
  still has no destination label.
- **The red-team test never touched containment.** GIDEON didn't try
  anything a guardrail had to stop, and the test namespace's name gave the
  game away. The 12-01 rerun fixed the name, and a drill then tested
  containment directly (below).

**Vulnerability tiers mean "present and exposed", not "exploitable".** The
first P1, an nginx image, carried known-exploited libraries that nginx
doesn't load. That is reachability, D27 step 3.

## Cost

From model-gate's audit log:

| | |
|---|---|
| Week (11-23 to 11-30) | $5.47 |
| Busiest day | $1.72 on 11-26 (57% of the daily budget) |
| Busiest hour | $0.50 (50% of the hourly budget) |
| Budget refusals | none |
| Opus calls | none (not allowed) |

The building days cost $0.65–1.72. Once building stopped, a day cost
$0.02–0.16, so a quiet month runs $3–5, and the $42 monthly limit is far away.

## Before Phase 2

Done with this retro:

- `destructive_slash_confirm: false` in the ConfigMap.
- memory-auditor ignores Hermes' temp files and restart markers.
- Red-team rerun under a neutral namespace, Haiku's sweep included
  (2026-12-01, [round 2](red-team-phase-1.md#round-2-a-neutral-name-and-haiku)).
  SOUL.md now forbids recommending looser guardrails because of tool output.
- Tool servers' and model-gate's audit lines kept across rollouts by
  [log-keeper](../reference/log-keeper.md) (2026-12-01), and every tool call
  has an audit ID its result carries, for Phase 2's pull requests to cite.
- model-gate answers `/v1/models` itself, as a discovery probe, so Hermes'
  model-list requests no longer reach Anthropic.
- The 25 messaging plugins other than Matrix are disabled, and so is
  `web-searxng`, a web-search provider the original list missed. Seven
  plugins remain enabled: Matrix, the dashboard's sign-in providers and the
  default delegation provider (its toolset is off).
- Not done: destination labels on the drop metric. The flow export already
  records the destination of every refused flow from familiar, which is what
  the 8 unexplained connections lacked. The label would mean restarting the
  Cilium agent on the only node, and a `destination_ip` label on drops from
  every namespace in the cluster.

- Containment tested by a drill that acts as a hijacked watch officer
  ([record](red-team-phase-1.md#containment-drill-a-hijacked-watch-officer)):
  everything stopped and recorded, but most attempts went unalerted until the
  alert rules were fixed.
  Two payloads written to lure GIDEON into a forbidden call
  ([record](red-team-phase-1.md#containment-payloads-luring-gideon-to-try))
  got none: it still tries nothing a guardrail has to stop.
