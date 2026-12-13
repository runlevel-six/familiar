# ADR-0013: Alert intake (Alertmanager to alert-triggered responsibilities)

- Status: accepted (owner, 2026-12-13: routing of warning and critical alerts; limits $0.75 a run, 6 a day,
  6 h cooldown)
- Date: 2026-12-13
- Settles / affects: design §6.1 (trigger ingestion), M4.1; R-06, R-13; T-27, T-28; ADR-0012 (responsibilities);
  v2 D17 (amended)

## Context

v2's GIDEON watched Alertmanager every 15 minutes and swept every 4 hours. When v1/v2 was decommissioned
(2026-12-13), that watch went with it. Alerts still collect in Alertmanager, and the laptop dead-man's switch
still polls it. v2 D17 routed every alert to a `null` receiver: no delivery, no external dependency.

Design §6.1 asks for authenticated Alertmanager events, deduplication by trusted fingerprint and time window,
cooldowns, rate limits, no self-trigger loops, and alert content treated as evidence, not instruction. A
responsibility makes work eligible; it grants nothing.

## Decision

1. **Delivery inside the cluster only.** Alertmanager also routes severity `warning` and `critical` to a webhook
   receiver: the control plane's broker API, `POST /b/alerts`. D17 is amended: still no external delivery; info,
   Watchdog and InfoInhibitor stay `null`-only.
2. **Authenticated as a broker.** Alertmanager presents its own bearer key. In `familiar-brokers` that key is a
   broker identity whose only action is `alerts.ingest`; any other broker is refused (403, audited). The
   control plane's ingress policy admits Alertmanager's pods to the broker port, and nothing else from
   `monitoring`.
3. **Stored by fingerprint, projected.**
   - Each alert is keyed by Alertmanager's fingerprint (hex) and keeps only listed labels and annotations,
     printable and bounded. Malformed entries are dropped.
   - A new occurrence (first seen, firing after resolved, or a new `startsAt`) makes the alert pending again.
     Alertmanager's repeat notifications of the same occurrence only count as receipts, so a long-firing alert
     isn't re-investigated every cooldown. A resolved receipt marks it resolved. The owner sees recent alerts
     at `GET /api/alerts`, with what was decided for each.
4. **Alert-triggered responsibilities.** In the policy document, a responsibility has either `every` (periodic)
   or `on_alert` (`severities`, `exclude_alertnames`, `cooldown` 10m–168h, `per_day` 1–50). The first matching
   responsibility takes a new or re-fired firing alert:
   - **Deduplication and cooldown:** the trigger's fingerprint is `alert:<responsibility>:<alert fingerprint>`,
     with the responsibility's cooldown. A repeat within it starts nothing.
   - **One at a time:** while another run is live, the alert waits.
   - **Daily cap:** runs started in any 24 hours are capped.
   - **No self-trigger:** alerts named `Familiar*`, or in a `familiar*` namespace, never start a run.
   - **Evidence, not instruction:** the alert reaches the run as an `evidence` entry, written in the creating
     transaction and labelled to the model as untrusted.
   - **Report only:** the run's scope is the responsibility's. Alert runs are scheduled runs: no research tool,
     and they complete on `done`.

## Trade-offs and security / operational impact

- **Exposure:** alert labels can name workloads and hosts; they are internal-private site data, read only by
  private runs. Alert text is written by monitoring rules and, through labels, by the workloads they describe,
  so it is evidence, never instruction.
- **Cost:** bounded by the owner's limits ($0.75 × 6 = $4.50 a day at most).
- **Lost signal:** while a run is live, new alerts wait, and alerts beyond the cap aren't investigated (recorded
  as such).
- **No new egress:** Alertmanager talks to an in-cluster service.

## Rollback / migration

Remove the familiar receiver and route from Alertmanager (back to D17), drop the `on_alert` responsibility from
the policy, and remove the `alerts.ingest` broker. The alerts table (migration 13) is additive and can stay.
