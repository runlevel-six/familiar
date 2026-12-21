# familiar brokers

The brokers stand between familiar's workers and everything outside them. A broker holds the credential, asks the
control plane to decide every call (`/b/decide` on its broker API, with the caller's execution token), logs the call
and returns only what the policy allows. Workers hold no credential of their own. Go standard library only; one
image, `familiar-tools`, carries every binary in `cmd/`.

Each broker that calls the control plane also holds its own broker key, in its own Secret; the control plane keeps
only the key's SHA-256 (`familiar-brokers`). The table names the other credential, if any.

| Broker | What it does | Called by | Credential | Manifest |
|---|---|---|---|---|
| `forge-broker`, push role (`forge-push`) | Git proxy for builds: fetch from the owner's repository, push of the build's one branch to a private push copy; commits are recreated through the API so GitHub signs them | builders and verifiers | the push GitHub App's key; the deploy repositories' Gitea bot token | [forge/10-brokers.yaml](../deploy/base/forge/10-brokers.yaml) |
| `forge-broker`, propose role (`forge-propose`) | Opens and watches pull requests and reads CI logs; merges only a deploy pull request the owner approved, at the approved head | the control plane | the pull-request GitHub App's key; the Gitea bot token | [forge/10-brokers.yaml](../deploy/base/forge/10-brokers.yaml) |
| `forge-broker`, deploy role (`forge-deploy`) | Gets, syncs and rolls back the listed Argo CD applications (`DEPLOY_APPS`) | the control plane | an Argo CD project-role token | [forge/10-brokers.yaml](../deploy/base/forge/10-brokers.yaml) |
| `repo-read` | Reads the policy's GitHub repositories in conversations (`repo.read`) | reasoning workers | the read-only GitHub App's key | [forge/50-repo-read.yaml](../deploy/base/forge/50-repo-read.yaml) |
| `go-proxy` | Module proxy for Go (npm and PyPI when `ECOSYSTEMS` lists them); the go command checks the checksum database itself. Strict listener (`:8090`, every build): the mirror serves only modules it already has and never fetches from an origin; open listener (`:8091`): builds of public data only | builders and verifiers | none | [forge/10-brokers.yaml](../deploy/base/forge/10-brokers.yaml) |
| `web-search` | Search through the site's SearXNG (`research.search`) | reasoning workers | none (the site's private-terms list, so queries don't carry them out) | [research/10-brokers.yaml](../deploy/base/research/10-brokers.yaml) |
| `web-read` | Fetches public HTTPS pages (`research.fetch`); private ranges and the site's own domains are refused | reasoning workers | none (the same list, checked against URLs) | [research/10-brokers.yaml](../deploy/base/research/10-brokers.yaml) |
| `cluster-read` | Read-only Kubernetes queries (`ops.read`) | reasoning workers | a read-only ServiceAccount (no Secrets) | [ops/10-brokers.yaml](../deploy/base/ops/10-brokers.yaml) |
| `metrics-query` | Prometheus query templates (`ops.read`) | reasoning workers | none | [ops/10-brokers.yaml](../deploy/base/ops/10-brokers.yaml) |
| `vuln-read` | The Trivy Operator's vulnerability reports, with the KEV/EPSS, vuln-policy and govuln ConfigMaps; structured fields only (`ops.read`) | reasoning workers | a ServiceAccount that reads reports, pods, services, ingresses and those three ConfigMaps | [ops/40-vuln-ceph.yaml](../deploy/base/ops/40-vuln-ceph.yaml) |
| `ceph-health` | Ceph health from the Ceph metrics in Prometheus; no keyring (`ops.read`) | reasoning workers | none | [ops/40-vuln-ceph.yaml](../deploy/base/ops/40-vuln-ceph.yaml) |
| `inventory-collect` | CronJob: lists the kinds the control plane normalizes and posts them (`inventory.collect`) | nobody; it runs on a schedule | a list-only ServiceAccount (no Secrets, no ConfigMaps) | [ops/30-collector.yaml](../deploy/base/ops/30-collector.yaml) |

`canary` is not a broker: it is the synthetic application that deployment effects are proven on. It runs from its
own deploy repository, not from `deploy/base`, and its health can be made to fail on purpose (`HEALTHY=false`).

## v2 leftovers (not deployed)

These are still in `cmd/` and the image, but nothing in `deploy/base` runs them. They belong to the earlier designs
([docs/v2](../docs/v2/README.md)).

- `dispatcher`, `drafts`, `feed-reader`, `propose-change`, `work-repo`, `host-read`, `cert-probe`.
- `vuln-intel` (the daily KEV/EPSS fetch) and `govuln` (the nightly Go reachability check, built from
  [`govuln.Dockerfile`](govuln.Dockerfile)). They run beside the vulnerability scanner, outside familiar, and
  write the ConfigMaps `vuln-read` reads.
- [`hermes-mcp-servers.example.yaml`](hermes-mcp-servers.example.yaml): the `mcp_servers` block for Hermes.

The v2 reference for the tool servers: [tool-servers.md](../docs/v2/reference/tool-servers.md).

## Develop

```sh
go vet ./... && go test -race ./...     # unit tests against fake APIs
```

Live, read-only tests against a cluster, through `kubectl proxy` with a
read-only kubeconfig:

```sh
kubectl proxy --port=18001 &
LIVE_KUBE_PROXY=http://127.0.0.1:18001 go test -tags live -run Live -v ./cmd/cluster-read/
LIVE_PROM_URL=http://127.0.0.1:18001/api/v1/namespaces/<ns>/services/<prometheus>:9090/proxy \
  go test -tags live -run Live -v ./cmd/metrics-query/ ./cmd/ceph-health/
# vuln-read: try a vuln-policy before applying it (see cmd/vuln-read/live_test.go)
LIVE_KUBE_PROXY=http://127.0.0.1:18001 LIVE_ONLY=priority_findings LIVE_POLICY_FILE=policy.json \
  LIVE_PROM_URL=http://127.0.0.1:18001/api/v1/namespaces/<ns>/services/<prometheus>:9090/proxy \
  go test -tags live -run Live -v ./cmd/vuln-read/
```

## Image

`ghcr.io/runlevel-six/familiar-tools`, public, built with Podman for `linux/amd64` and `linux/arm64` and tagged
`x-<short commit>`. A site overlay pins it by digest; the bases say `:unbuilt`.

```sh
podman build --platform linux/amd64,linux/arm64 --build-arg VERSION=$TAG \
  --manifest ghcr.io/runlevel-six/familiar-tools:$TAG tools
```
