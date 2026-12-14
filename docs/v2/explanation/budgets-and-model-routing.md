# Budgets and model routing

An agent that runs on a schedule, unattended, can spend money in a loop. familiar
limits that in three layers, gives every role its own budget so one can never
use up another's, and keeps the normal cost low by sending each kind of work to
the cheapest model that does it well.

## One budget per role

Each member has its own model-gate role: its own port, API key, model allowlist
and budget ([model-gate reference](../../reference/model-gate.md)).

| Role | Models | Per request | Per hour / day | What it has cost |
|---|---|---|---|---|
| `watch-officer` (GIDEON) | Sonnet, Haiku | 32,000 tokens | $1 / $3 | $5.47 over its first week; quiet days $0.02–0.16 |
| `reader` (the reader) | Haiku, no tools | 4,000 tokens | $0.25 / $1 | about $0.02 for a run of 40 items |
| `builder` | Sonnet, Haiku | 64,000 tokens | $5 / $10 | $0.61 (stormkeep History) and $1.02 (the almanac) per build |
| `designer` (JETHRO, retired; now `design`) | Opus, Haiku | 64,000 tokens | $5 / $15 | $0.34 for a first conversation; about $9.30 for the almanac's design, most of it reading a library's source |

Opus is reserved for the designer, where design quality matters most and the
work is interactive and occasional. Routine and unattended work stays on Haiku
and Sonnet.

## Three layers of spend limits

1. **Per request:** model-gate caps `max_tokens` per role (above), so one
   request can't overshoot a budget by more than that. Hermes v0.23
   always asks for the model's maximum and can't be configured otherwise, so the
   role uses `clamp_max_tokens`: the gate lowers the value instead of rejecting
   the request. Billing is per token actually produced, so this changes nothing
   for normal replies.
2. **Per hour and per day:** model-gate meters every response in USD and refuses
   further requests (with a 429, like a rate limit) once a window is spent. The
   watch officer, for example, gets **$1 an hour and $3 a day**: a normal day is
   well under $1, and a runaway loop is stopped within the hour. An alert fires at
   80% of any role's daily budget.
3. **Per month:** the API workspace has its own spend limit in the Anthropic
   Console, as the outer cap that holds even if model-gate is wrong. It was $42
   when the watch officer was alone, and is about **$75** since 2026-12-06 (D50):
   much more and familiar would cost more than a standard Claude or ChatGPT
   subscription. The roles' daily budgets add up to more than that over a month,
   but they are runaway guards, not expected spend. If a heavy month ever nears
   the cap, the fix is a separate workspace for the design and build roles, so
   the watch officer can't be stopped by them.

Budgets are in dollars, not tokens, because tokens aren't equal: a cache read
costs a twentieth of fresh input on Sonnet 5.5, and Haiku 5.5 charges five times
more for a prompt over 100,000 tokens. model-gate prices each response from a
table of per-model rates, including both of those details; see
[model-gate reference](../../reference/model-gate.md#metering).

## Routing the watch officer's work to models

| Work | How often | Model | Why |
|---|---|---|---|
| Alert check | every 15 min | none, unless an alert is newly firing | A script asks metrics-query for firing alerts and wakes the agent only for a new non-info alert |
| Health sweep | every 4 hours | Haiku 5.5 | Routine checks; Haiku found the same real issue Sonnet did in testing, at about a twentieth of the cost |
| Alert triage | when woken | Sonnet 5.5 | Diagnosis benefits from the stronger model |
| Vulnerability report | daily at 15:00 UTC, only if there are P1 or P2 findings | Haiku 5.5 | A script asks vuln-read for priority findings and wakes the agent only when there are some; the model only words a list that is already ranked (design §6.1) |
| Conversation | when asked | Sonnet 5.5 | The default model |

Opus isn't in the watch officer's model allowlist at all. Each cron job is pinned
to its model, the agent can't change a job's model, and model-gate's allowlist
enforces it regardless. Design and coding work, planned for after Phases 2 and 4
(design D29), would use Opus under a separate role with its own key and budget,
so it can never spend the watch officer's.

## What it costs

Measured in the local test (2026-11-22), same prompt and cluster state:

| | Haiku 5.5 | Sonnet 5.5 |
|---|---|---|
| Cost per sweep | $0.004 | $0.09 |
| Model calls / tool calls | 4 / 13 | 6 / 19 |

Expected per month:

| Item | Expected |
|---|---|
| Haiku sweeps (about 180) | $1–1.50 |
| Sonnet alert triage (5–15 at $0.15–0.40) | $1–6 |
| Conversations (a few a week at $0.30–1.00) | $5–15 |
| Haiku vulnerability reports (up to 30, about $0.01 each) | under $0.50 |
| **Total** | **$7–23** |

Context compression also runs on Haiku and fires when a session nears Hermes'
200,000-token context limit, so those calls land in Haiku's higher price tier at
roughly $0.05–0.10 each. They're rare enough not to move the estimate.

## What it cost in the first week

From model-gate's audit log, 2026-11-23 to 2026-11-28 (deployment day to the
review):

| | |
|---|---|
| Total | $3.89 |
| Busiest day | $1.72 (57% of the daily budget) |
| Budget refusals | none |
| Model calls | 148 on Haiku, 113 on Sonnet, none on Opus |

That's about $0.65–0.80 a day, or roughly $20–24 a month: near the top of the
estimate, in a week of heavy building (new tools, many restarts, long
conversations while testing them). Quiet days cost cents. The requests that
model-gate refused were Hermes' own discovery probes and, before a config fix,
its title generator using an endpoint the gate doesn't serve; none were the
agent reaching for something it shouldn't.

Over the whole run, 2026-11-23 to 11-30, it came to **$5.47**, with no budget
refusals. The busiest hour used $0.50 (half the hourly budget). Once the
building stopped, a day cost $0.02–0.16, so a quiet month runs $3–5. The
estimate above holds for a month with building and conversations in it
([retro](phase-1-retro.md)).
