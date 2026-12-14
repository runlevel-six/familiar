# familiar-builder

The toolbox image for Phase 4's prefetch, build and verify Jobs (DESIGN §9.1a).
It holds no credentials, and it runs only in Kata pods in `familiar-build`.

- **One image per Go version.** The build step has no network, so the Go in the
  image must be the version in the target repo's `go.mod`. This Dockerfile builds
  Go 1.26.5. Change both `golang@sha256` digests together.
- **Claude Code** is pinned in `claude-code/package-lock.json`, and `npm ci`
  checks every tarball's sha512. To upgrade:
  1. Update `package.json`.
  2. Run `npm install --package-lock-only --ignore-scripts`.
  3. Record the new version's betas against a fake upstream, and update the
     model-gate `builder` role to match (`docs/reference/model-gate.md`).
- **The build check** runs `claude --version` only on a native build. Under qemu
  emulation, the amd64 Claude Code binary (Bun) crashes, so a cross-built image
  only checks that the binary is in place.

Build it as in [Build and publish images](../docs/v2/how-to/build-and-publish-images.md):

```sh
podman build --platform linux/amd64,linux/arm64 --build-arg VERSION=$TAG \
  --manifest ghcr.io/runlevel-six/familiar-builder:$TAG builder
```
