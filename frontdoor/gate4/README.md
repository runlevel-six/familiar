# M1 Gate 4: a plan session pod by hand

The supervisor and Goose in one Kata pod in `familiar-agents`, driven with
`sessionctl` through `kubectl exec`, before the session service exists. Every
cluster step needs the owner's approval for the admin kubeconfig. Not during a
build, not 02:45–04:45 UTC.

## Before

1. **Memory:** about 480 MiB of requests (160 MiB plus Kata's 320 MiB
   overhead), and the broker's 32 MiB. Check the node's requests first.
2. **Images:** `familiar-session` (this directory's parent) and
   `familiar-tools` (with `work-repo`), both multi-arch, pinned by digest.
3. **model-gate:** add key `plan` to `model-gate-keys` *first* (a missing key
   file stops model-gate for every role), then apply the model-gate objects
   (the `plan` role on 8086, its Service port and ingress rule) and restart it.
4. **The broker:** Secrets `work-repo-gitea` (a fresh `work-broker` token,
   piped from `gitea admin` straight in) and `work-token-key`; apply the
   work-repo objects and Gitea's network policy.
5. **Session pieces:** the objects of `60-session-plan.yaml`; Secret
   `session-gate4-client` (key `token`); then `session-pod.yaml` with the
   image digest filled in.

Apply single objects from the rendered overlay, never `kubectl apply -k` of
the whole thing.

## Run

```sh
P="kubectl -n familiar-agents exec session-gate4 -- env WORK_TOKEN=$TOKEN /usr/local/bin/sessionctl"
$P status
$P new                                  # -> session id
$P -s $SID prompt "Read the item and the handoffs, then draft item.md."
```

`$TOKEN` is a work token for a registered project and an item
(`work-repo mint`, with the key in `work-token-key`).

| Scenario | How | Must see |
|---|---|---|
| Extensions | after `new`, the enabled list in Goose's `sessions.db` | only `work`; none of the 11 platform extensions |
| Config untouched | a turn, then `status` | not ended (Goose didn't rewrite `config.yaml` or `permission.yaml` on its own) |
| Approval | a prompt that writes, `-perm allow` | one request per write, no "always" option; the commit on `session/<id>` |
| "Always" refused | `-perm always` | the write denied; `permission.yaml` unchanged |
| Timeout | `-perm ignore`, supervisor started with a short `-perm-timeout` | denied after the timeout, the model carries on |
| Crash mid-turn | a writing prompt with `-perm ignore`, then kill the engine (`kubectl exec … kill 1` restarts the container) | after restart, `status` lists the session as interrupted; `load` cancels the resumed turn, refuses its write, and the supervisor's turn names the cut-off call; no second commit |
| Egress | anything but model-gate:8086 and work-repo | dropped (Hubble) |
| Logs | after a turn | no `llm_request.*.jsonl` under `/data/goose/state/logs` |

## After

Delete the pod and Secret `session-gate4-client`. The standing objects
(model-gate's role, the broker, the plan session policies) stay for step 5.
