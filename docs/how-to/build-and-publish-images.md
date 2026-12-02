# Build and publish the images

Two images: `ghcr.io/runlevel-six/model-gate` and
`ghcr.io/runlevel-six/familiar-tools` (one image holding the six tool servers and
`vuln-intel`, the daily KEV/EPSS fetch that runs outside familiar).
Both are static Go binaries on distroless, built for amd64 and arm64. Each build
runs `go vet` and the tests first, so a failing test fails the build.

The manifests pin images by digest, never by tag alone.

## Build

With Podman (Docker's `buildx` works the same way):

```sh
TAG=0.2.1-$(git rev-parse --short HEAD)
for img in model-gate:model-gate familiar-tools:tools; do
  name=${img%%:*}; dir=${img##*:}
  podman build --platform linux/amd64,linux/arm64 --build-arg VERSION=$TAG \
    --manifest ghcr.io/runlevel-six/$name:$TAG $dir
done
```

Tags are `<version>-<commit>`. Bump the minor version when a configuration
change is incompatible (model-gate 0.2.0 made `allowed_betas` required).

## Push and pin

```sh
podman manifest push --all --digestfile model-gate.digest \
  ghcr.io/runlevel-six/model-gate:$TAG docker://ghcr.io/runlevel-six/model-gate:$TAG
```

Then put the digest in the manifests, with the tag as a comment:

```yaml
image: ghcr.io/runlevel-six/model-gate@sha256:… # 0.2.1-abc1234
```

model-gate is pinned in `deploy/familiar/10-model-gate.yaml`, the tool servers in
`deploy/familiar/20-tool-servers.yaml` (five places) and
`deploy/familiar/21-host-read.yaml`, plus the `vuln-intel` CronJob wherever your
site applies it (the author's is in `local/`).

The packages are public, so the cluster pulls without credentials. Check a new
digest pulls anonymously before applying.

Hermes reads each MCP server's tool list once, at start, so after a new
tool-servers image it must restart too, or it keeps the old tools and
descriptions and can't call new templates. Stop it before the tool servers
roll, not after: a running Hermes holds connections to the old tool-server
pods, and its next packet to a deleted pod's IP is refused by policy and fires
`GideonEgressDenied` (seen 2026-12-02). So:

```sh
kubectl -n familiar-agents scale deploy/hermes --replicas=0
kubectl -n familiar-agents wait --for=delete pod -l app.kubernetes.io/name=hermes --timeout=180s
kubectl apply -k <overlay>      # sets Hermes back to one replica
```

## Check what you ship

The images are public. Before pushing, make sure no site-specific string was
compiled in: build from a clean checkout and look through the binaries' strings
for your denylisted terms (see
[Keep site details out of the repository](keep-site-details-private.md)).
