# S4 engine spike: harness

Temporary code for spike S4 (`docs/DESIGN.md` §10). The report is
`docs/spikes/engine-hands-on.md`. Nothing here is production code.

- `supervisor/`: `acp-supervisor`, a stand-in for the per-pod supervisor of
  the desk research (§5). It runs the engine as an ACP agent on stdio, exposes
  the stream on TCP :8090 for one client at a time, logs every message to
  `/data/acp/events.jsonl`, answers a repeated `initialize` from cache, holds
  permission requests while no client is attached (re-raised on attach), and
  answers `cancelled` after `-perm-timeout` (0 = never).
- `acpc/`: the test client (`acpc -h`).
- `Dockerfile`: one image per engine (`--build-arg ENGINE=goose|opencode`).
  The binary comes from `engine/` (gitignored), unpacked from a release
  tarball after `gh attestation verify`.
- `deploy.yaml`: the `familiar-spike` namespace (restricted PSS, quota,
  default-deny, egress to model-gate's spike port only, DNS open for the
  census), one Deployment per engine under Kata.

- `Dockerfile.builder`, `deploy-builder.yaml`: question 7. The engine on top
  of the exact `familiar-builder` image of an earlier build, in one idle Kata
  pod with egress to model-gate only. The workspace (the test repository at the base
  commit plus a `go mod download` module cache) is prepared on the laptop and
  copied in; the run is `goose run` or `opencode run --standalone --auto` with
  the dispatcher's prompt, started detached with `kubectl exec`, then the
  repository's verify command. Keep `TMPDIR` off slow network-backed storage:
  the test repository's web tests timed out there.

## Running

`kubectl port-forward` doesn't work into a Kata pod (it dials the sandbox's
host-side netns, not the guest), so the client runs inside the pod:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o acpc-linux ./acpc
kubectl -n familiar-spike cp acpc-linux <pod>:/data/acpc -c engine
kubectl -n familiar-spike exec <pod> -c engine -- /data/acpc new
kubectl -n familiar-spike exec <pod> -c engine -- /data/acpc -s <id> prompt "..."
```

## model-gate changes (revert at teardown)

- `model-gate-config`: role `spike` on :8085, Sonnet + Haiku, builder key file,
  `max_tokens` clamped at 32000, $1.50/h and $3/day.
- Service `model-gate`: port `spike` 8085.
- CNP `model-gate-ingress`: from `familiar-spike` pods labelled
  `familiar/role: spike` to 8085.

Revert by restoring the three objects from the backup taken before the change
(the ConfigMap's `data`, the Service's ports, the CNP's ingress rules), then
restarting model-gate and diffing live against the backup.

## Teardown

```sh
kubectl delete ns familiar-spike
# then revert model-gate as above
```
