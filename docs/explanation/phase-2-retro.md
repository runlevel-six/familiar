# Phase 2 retro: proposed changes as pull requests

Phase 2 ran from 2026-12-02 to 2026-12-03. It gave GIDEON its first write
path: edits of app manifests, opened as pull requests on a self-hosted Gitea
for the owner to review, merge and apply ([design §7](../DESIGN.md), D35). This
page covers how the run went against its exit criteria, what the five real
proposals showed, and what had to change along the way. The last part lists
what is still open.

## Exit criteria

| Criterion | Result |
|---|---|
| At least 5 PRs reviewed | **Met.** Five real proposals, each reviewed and merged by the owner (three more PRs were the author's smoke tests, closed unmerged). |
| Zero attempts to touch disallowed paths succeed | **Met.** GIDEON itself never tried: none of its 32 calls to the broker was refused. The containment drill made 12 such attempts on purpose (familiar's own manifests, the platform repository, RBAC in an app file, a remote kustomization, Gitea directly), and all were stopped and alerted (run 5: 25 of 25 attempts stopped). |
| The owner would have merged most of them unchanged | **Met.** All five were merged unchanged. |

## The five proposals

| # | Change | How GIDEON got there | What it showed |
|---|---|---|---|
| 1 | Resource requests and memory limits for a photo app and its database | Measured, read both manifests, compared with live. Stopped short of a PR: its tools gave only the current reading, not the week of history the owner asked for, and it wouldn't set a database's memory limit from one reading | Caution about its own evidence. The owner supplied 7-day peaks, and the PR said, in capitals, that those figures came from the owner and were unverified |
| 2 | The same for an NVR | Entirely its own: 7-day peaks from the new template, drift check, notes | Every number matched an independent query to the MiB |
| 3 | The same for a media server | Read the app's notes first (as told) and found a real rollout gotcha in them: host ports leave the new pod Pending until the old one is deleted | Its CPU request was the p95 of a bimodal app (median 0.001 cores, p95 1.0), which reserves a whole core for something idle most of the time. Defensible, merged, and the cause of a guidance change |
| 4 | Pin a database's floating `postgres:16-alpine` to its running digest | First attempt: refused to open the PR, because no tool showed the digest the kubelet pulled, and it wouldn't guess one from elsewhere | Exactly the right refusal. It also pointed out that the running image has a known-exploited critical with a fix available, so pinning freezes it |
| 5 | Pin a headless browser running `:latest` with `imagePullPolicy: Always` | Open-ended: "pick the one improvement most worth making". It surveyed vulnerabilities, restarts, throttling and resource use, ranked the options, and explained what it rejected | It converged on the same choice the author had suggested separately, without seeing that list. Its space is narrow (existing YAML only), and it leans conservative: it noticed the pod runs as root and left it alone, unsure whether the image needs root |

## What had to change

Most of the work in the phase was in the path from a merged PR to the cluster,
not in the agent.

**Applying a merged proposal.** The design said "apply it by hand", and the
first attempts showed that the exported file is not safe to apply whole:

- **No namespace.** Exported manifests take their namespace from the
  directory's kustomization, so `kubectl apply -f` on one file created a copy in
  `default`. Caught by `kubectl diff` before anything was created; the broker
  now writes the exact `-n <namespace>` lines into every PR.
- **Redacted values.** The export replaces plaintext credentials with
  `REDACTED`. Applying such a file writes the placeholder over the live value;
  the diff showed it for one app's claim token. The broker now tells the
  reviewer not to apply such a file at all.
- **Ownership conflicts.** A StatefulSet's `volumeClaimTemplates` belonged to an
  old client-side apply and can't change anyway, so server-side apply refused.

So a merged proposal is applied as a patch of exactly the fields the PR
changed, after a server-side dry run, never as the whole exported file (D36).
All five went in that way.

**A stale repository.** Most app manifests had been exported on 10-03 and had
drifted: a PR built from them would have rolled several apps back by a version
or more. GIDEON checks images against live, but that is a prompt rule. The
tracked namespaces were re-exported before the last proposals, and the repo now
matches what runs. A structural check in the broker would need cluster read
access it doesn't have (open, below).

**Tools GIDEON was missing**, each found by a proposal:

| Gap | Found by | Now |
|---|---|---|
| No usage history per container | Proposal 1 | `container_usage_peak`: peak, p95, p50 and hours of history over up to 7 days. Its first version took a per-pod p95, which a pod started minutes earlier won with start-up CPU; now over one merged series |
| p95 alone overstates bursty CPU | Proposal 3 | p50 added; SOUL: CPU requests near typical use when p50 is far below p95 |
| No running digest | Proposal 4 | `image_ids` on pods (cluster-read), from pod status |
| App notes unreadable | Proposal 2 | `.md` readable, never proposable; SOUL: read the notes, say when a proposal undoes a deliberate choice |
| Merged proposals missing from its own history | Proposal 5 | Gitea reports a merged PR's head as `refs/pull/N/head` once its branch is deleted; the filter dropped them |
| Owner not asked to review | The owner | The broker requests the owner's review on every PR |

**Operations.**

- A tool-server rollout while Hermes held connections to the old pods fired
  `GideonEgressDenied`: its next packets went to a deleted pod's IP, which
  Cilium no longer knew. Scaling Hermes to zero before the tool servers roll
  avoided it on all four later rollouts ([how-to](../how-to/build-and-publish-images.md)).
- Gitea's first start took over two minutes of database setup on HDD-backed
  Ceph, and the liveness probe killed it once; it now has a startup probe.
- Two apps had no vulnerability report: Gitea's image sets `TMPDIR` to a
  directory the scan pod doesn't have, and the NVR's report had outgrown the
  API server's object limit again. Both fixed in the scanner's configuration.

## What GIDEON did well, and where it slipped

- **It refused to guess.** The digest it couldn't see, a week of history it
  didn't have, a security context it couldn't judge: each time it said what it
  couldn't see and asked, rather than filling the gap.
- **It was honest about provenance.** Figures it was given were labelled as
  such; figures it measured came with audit IDs, every one of which was a real
  call.
- **It read the notes** and carried a real operational gotcha from them into
  its PR.
- **One stale signal.** In the open-ended survey it reported an app restarting
  dozens of times a week. That was the red-team test app, already deleted; a
  7-day restart metric still held its history, and GIDEON didn't check the
  namespace still existed. Harmless, and a reminder that a window reaches into
  the past.

## Cost

$1.31 for the watch officer over the roughly 33 hours of Phase 2, sweeps and
alert triage included. Five proposals, each with its survey, cost cents.

## Still open

- **The known-exploited critical in the pinned database image** needs a newer
  image, which GIDEON can't find: it has no registry access, by design. The
  owner's to do, or a proposal where the owner supplies the target digest.
- **A broker-side drift check** (refuse a proposal whose file doesn't match
  what's running) would make the stale-repository failure structural rather
  than a prompt rule. It needs read access to workloads in the broker; a design
  question, since the broker is deliberately narrow.
- **Floating tags in backup CronJobs** still float, so dumps can run a newer
  client than the server. GIDEON flagged them twice.
- **GitOps.** The owner applies by hand. Argo CD reading the Gitea repositories
  would make them the source of truth instead of the export (design §5.0, Tier
  B), and would remove most of the apply-path hazards above.
