# dispatcher reference

The deterministic part of Phase 4's builder ([design §9.1a](../DESIGN.md),
D41–D47): no model runs here. It turns an issue you approved into a pull
request, and revises its PRs when you ask, by running Kata Jobs in
`familiar-build`. Source: [`tools/cmd/dispatcher`](../../../tools/cmd/dispatcher).
Manifest: [`deploy/familiar/51-dispatcher.yaml`](../../../deploy/v2/familiar/51-dispatcher.yaml).

## One poll

Every `poll_seconds` (120), it does these in order:

1. **Reports CI on its open PRs.** Once GitHub CI has finished on a builder PR's head, it labels the PR `ci-passed` or `ci-failed`, and on a failure comments which checks failed. A PR with no runs, or only skipped ones, hasn't been approved for CI yet and is left alone.
2. **Advances the build in progress,** if its current Job has finished: it starts the next step, or finishes or fails the build.
3. **If nothing is in progress and it's outside the blackout window, starts one:**
   - the oldest builder PR you labelled `build-fix` (a revision), otherwise
   - the oldest approved issue (a new build).

One build runs at a time.

## Starting a build

An issue starts a build only when all of these hold:

| Check | Refused how |
|---|---|
| Opened by the owner, and labelled `build-approved` by the owner (from the issue's timeline) | Silently: logged and skipped |
| A line `Design: docs/designs/<name>.md` in the body | Comment, `build-failed` |
| The doc is on the default branch | Comment, `build-failed` |
| `go.mod` exists and asks for a Go version with a builder image | Comment, `build-failed` |
| The fork has upstream's `.github/workflows/` changes (D43) | Comment with the **Sync fork** link, `build-failed` |

It pins the default branch's head, picks the image by `go.mod`, and starts
prefetch. Labels on the issue: `build-running`, then `build-pr-open` or
`build-failed`. To retry, add `build-approved` again.

**Pod sizes.** Each step reserves only what it needs: prefetch 512 Mi, build
and verify 1 Gi (verify's secret-scan init container 512 Mi), with 1 CPU. Every
step keeps a 4 Gi and 2 CPU limit, which under Kata is the VM's size. **A step
whose pod finds no node for 15 minutes** (`PodScheduled` False, `Unschedulable`)
is stopped, and the build fails with the scheduler's message, rather than
waiting out the step's deadline. The wait was 2 minutes until 2026-12-10, when a
build failed that way while a design session pod and the hourly reader held the
memory; a retry a few minutes later ran fine. A Job's deadline counts the time
its pod is pending, so each Job is created with its step's deadline plus 15
minutes, and once a node takes the pod the dispatcher pins it to the time
waited plus the step's own deadline (annotation `familiar/deadline-pinned`).
The step's token lasts that long plus 5 minutes. A tight squeeze happened first on 2026-12-06: the node's memory
was 94% *reserved* (though 61% used), and a 2 Gi prefetch didn't fit. Build
was first lowered to 1.5 Gi, then 1 Gi: transient jobs (scans, the hourly
reader) swing the free reservation by a few hundred Mi.

**Priority.** Build Jobs use the `familiar-build` PriorityClass: value 0 with
`preemptionPolicy: Never`. They never evict anything, and since preemption only
evicts lower-priority pods, an ordinary pod (a scan, a CronJob) can't evict them
either; it waits for the build. They used `familiar-low` (-100) until a Trivy scan
evicted a build 30 seconds in, on 2026-12-06.

## Starting a revision (`build-fix`, D46)

A builder PR (from the forks org, on a `familiar/build-*` branch) labelled
`build-fix` **by the owner** starts a revision. It runs on the PR's branch from
its current head. The agent's feedback file holds:

- **The owner's own** PR comments, reviews and inline review comments since the builder's last `revision pushed` comment, oldest first, each capped at 6,000 characters. Everyone else's text is dropped.
- **CI failures on the head:** for up to 5 failed checks, the name and the last 50 lines of the log, with timestamps and terminal escapes removed. They're fenced and marked as untrusted output.

The file is capped at 40,000 characters. If there's nothing new, it refuses
with a comment. Afterwards it comments `revision pushed` with the new commits,
and updates the verify label. It removes `ci-approved`, `ci-passed` and
`ci-failed`, so CI on the new commits waits for the owner.

## The Jobs

| Step | Container | What runs | Network |
|---|---|---|---|
| prefetch | `prefetch` | clone (the upstream at the base, or the fork at the PR's head); `go mod download` | broker, Go proxy, checksum DB, `storage.googleapis.com` |
| build | `build` | Claude Code with the fixed prompt; the harness commits leftovers, scans, and pushes | broker, model-gate `:8083` |
| verify | `scan` (init), then `test` | betterleaks on the PR's commits, then the repo's `verify` command on a fresh clone | broker |

**Build step exit codes:**
- `3`: the agent wrote `FAMILIAR-BLOCKED.md`.
- `4`: there were no commits.
- `5`: the pre-push secret scan found something, so nothing was pushed.
- `6`: Claude Code failed before committing.

Each maps to a comment on the issue or PR.

**Tokens:** each step gets a per-step token for forge-broker in a Secret
`fb-<build>-<step>-token`, deleted when the step ends. The token's `base` is
where the agent's commits start, so the broker signs only those.

**Job lifetime:** finished Jobs are labelled `familiar/finished=true`, and
their TTL removes them a day later. log-keeper keeps their output beyond that.

## The diff check

After verify, through the compare API, without running anything:
- the branch must be only ahead of the base;
- at most `max_changed_files` and `max_changed_lines`;
- nothing under `deny_paths`, renames included.

A new build that fails the check opens no PR. A revision that fails it gets a
"don't merge" note.

## Configuration

`config.json` in the `dispatcher-config` ConfigMap (the site overlay replaces
it). Unknown fields are refused.

| Field | |
|---|---|
| `owner` | The GitHub login whose issues, labels and comments count |
| `namespace`, `workspace_pvc` | `familiar-build`, `build-work` |
| `broker_url`, `model_gate_url` | As the Jobs reach them |
| `images` | Go minor version → builder image **by digest** |
| `poll_seconds` | At least 30 |
| `blackout_utc` | `["02:45", "04:45"]`: no new builds in the backup window |
| `*_deadline_seconds` | Per step. `build` is at most 3600, inside the tokens' life |
| `max_changed_files`, `max_changed_lines`, `deny_paths` | The diff check |
| `repos` | `upstream`, `fork_owner` (the forks org, never the owner), and `verify`: the shell command that checks the repo, run by the agent and by verify |

**Environment:**
- `GITHUB_PR_APP_ID`, and the keys `GITHUB_PR_APP_KEY_FILE` and `BUILD_TOKEN_KEY_FILE`.
- `METRICS_LISTEN`, default `:9090`.
- `KUBE_DEV_PROXY_URL`, for local runs.
- `-once` runs one poll and exits.

## Access

- **GitHub:** the PR App (Pull requests and Issues write, Contents read) on the owner's account. It can't push. On public repositories it can read check runs and job logs without more permissions.
- **Kubernetes:** a Role in `familiar-build` only. Jobs: create, get, list, patch. Pods: get, list. Secrets: create, delete.
- **Network:** the API server, `api.github.com`, and `productionresultssa*.blob.core.windows.net` (job logs). Ingress from Prometheus only.

## Metrics and alerts

| Metric | |
|---|---|
| `dispatcher_ticks_total`, `dispatcher_tick_errors_total` | Polls, and failed polls |
| `dispatcher_last_success_timestamp_seconds` | When a poll last finished without an error |
| `dispatcher_builds_total{kind,result}` | `build` or `fix`; `pr`, `revised` or `failed` |
| `dispatcher_build_failures_total` | Failed builds and revisions |

Alerts: `DispatcherDown`, `DispatcherStale`, `DispatcherErrors`,
`BuilderBuildFailed` ([Alerts](alerts.md#builder)).
