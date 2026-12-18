# ADR-0019: Node.js and Python toolchains for builds

- Status: accepted (owner, 2026-12-14). Deployed (familiar-deploy #54, policy site-13 in #55); Node.js verified
  live, Node.js and Python both verified end to end (see Evidence).
- Settles / affects: ADR-0014 (builds), ADR-0015 (sandboxes: builders reach no internet host); design §7.3; items
  X-1 and X-2 in the ledger

## Context

Builds support the `go` and `kustomize` toolchains. The owner wants builds on a TypeScript repository (npm,
lockfile, Node ≥ 24) and a Python one (`requirements.txt`, its own test runner).

Builders and verifiers reach no internet host. Go modules come through `go-proxy`, an in-cluster pass-through
cache. It can't substitute content, because the go command checks every module against the checksum database.

## Decision

1. **The module proxy also serves npm and PyPI**, each only when its `ECOSYSTEMS` setting lists it (default: `go`):
   - `/npm/<package>`: metadata, passed through. `/npm/<package>/-/<file>.tgz`: tarballs, cached.
   - `/pypi/simple/<project>/`: index pages, passed through, with file links rewritten to the proxy.
     `/pypi/files/packages/...`: files, cached.

   Go module paths can't collide with these, because a module path's first element always contains a dot. GET only.
   Search, the registries' other APIs, the whole PyPI index and npm's audit endpoint are all refused. No new pod:
   the proxy only gains three egress hosts (`registry.npmjs.org`, `pypi.org`, `files.pythonhosted.org`).
2. **The proxy can't substitute packages any more than modules:**
   - npm checks every tarball against the lockfile's integrity hash.
   - pip checks every file against the hash on the index page, which comes from PyPI over TLS, or against a
     hash-locked requirements file when the repository has one.
3. **Builder and verifier pods are set up for both** (`toolchainEnv`):
   - npm: registry at the proxy, cache on the workspace, install scripts off, no audit, fund messages or update
     checks.
   - pip: index at the proxy, cache on the workspace.
   - `PATH`: `/work/venv/bin` first, so once a command makes the venv, its `python` and `pip` are the ones found.

   The builder passes these settings, and no others besides `PATH`, to the agent's shell.
4. **One builder image for every toolchain.** Node.js v26.15.0 (active LTS, pinned by checksum) joins Go,
   kustomize and Python 3.13 in the existing image, so builds stay on one approved, digest-pinned image. The image
   keeps its name, `familiar-builder-go`, which saves a new GHCR package.
5. **Default checks:**
   - `node`: `npm ci`, then the repository's `typecheck`, `lint`, `build` and `test` scripts, each only if it
     exists.
   - `python`: make the venv, install `requirements.txt` or the project (`pyproject.toml`) if present, then
     `python -m pytest`.

   A repository's policy entry may name its own default checks (`verify`), because Python projects differ: for
   example, a repository whose tests run as `python tests/run_all.py`. The owner still edits them per build.

## Alternatives considered

- **Verdaccio and devpi (or similar) as separate services.** Lost: two more pods to run, update and fit in the
  memory envelope, and more trusted code. They'd add publishing, which nothing needs.
- **Open egress to the registries from builders.** Lost: it breaks ADR-0015's rule that sandboxes reach no
  internet host. The repository's own code runs in the builder.
- **An image per toolchain.** Lost for now: it means more images to pin, scan and keep public, and the control
  plane would have to route builds to images. Worth revisiting if the image grows too large, or if repositories
  need Python versions other than 3.13.
- **Install scripts on by default.** Lost: they run registry code at install time. They're still available when a
  repository needs them (`npm ci --ignore-scripts=false`, as an explicit command the owner sees).

## Evidence

- Tests:
  - `tools/cmd/go-proxy`: `TestPackageEcosystems` covers each ecosystem off by default, scoped npm names and
    `Accept` passed on, tarballs and files cached, index links rewritten, PyPI's own redirect followed, and 10
    refused paths plus npm's audit POST.
  - Control plane: `TestRepoValidation` (toolchains, `verify` limits), `TestRepoDefaultVerify`, and the builder
    pod's environment (`verify_test.go`).
  - Worker: the shell allowlist carries npm and pip but no secrets.
- Live check against the real registries (2026-12-14, the proxy on a laptop with `ECOSYSTEMS=go,npm,pypi`):
  - The owner's TypeScript repository: `npm ci` installed 363 packages. All 363 tarballs came through the proxy:
    npm's default `replace-registry-host` sends lockfile URLs to the configured registry.
  - The owner's Python repository: `pip install -r requirements.txt` (18 index pages, 36 files through the proxy),
    then its own tests: 7 of 7 test files passed.
- Live in the cluster (2026-12-14):
  - Node.js: a build on the owner's TypeScript repository ran `npm ci`, typecheck, build and tests through the
    proxy in the builder, then again in the clean-room verifier; its pull request opened ($0.62).
  - Python: a build on the owner's Python repository installed through the proxy, and the clean-room verifier
    passed all 8 of its test files; its pull request opened ($0.38, builder x-6b279b4). Earlier attempts failed
    on a missing fork and on the builder's output cap (a builder fault, fixed in 6b279b4).
- The builder image, built locally for arm64, runs the worker's unit tests in the build, then `node --version`,
  `npm --version` and the venv module. The first build found that Node needs `libatomic1`, which the slim base
  lacks; it was added.

## Trade-offs and security / operational impact

- Three new egress hosts for the proxy (not for builders). The cache is shared with Go modules under the same
  size cap.
- An index page is rewritten in memory, capped at 24 MiB (the proxy's pod limit is 128 Mi).
- The repository's code (tests, build scripts) runs in the Kata builder and verifier, as Go tests already do. Only
  install scripts are off by default.
- The image grows by Node.js, about 190 MB unpacked.
- Not covered: pnpm and yarn (npm only), Python versions other than 3.13, and native builds that need system
  libraries the image lacks.

## Rollback / migration

Leave `ECOSYSTEMS` at `go` (the default), or remove the egress hosts: npm and pip then fail inside builds and
nothing else changes. Builds on `go` and `kustomize` repositories are unaffected. A policy naming `node` or
`python` loads only on a control plane that knows them; on an older one it is refused at load, and the previous
policy stays active.

## Amendment (2026-12-18, owner)
Builders and verifiers may reach one internet host: `vuln.go.dev`, Go's public read-only vulnerability database,
over HTTPS, so repositories whose checks run `govulncheck` can be checked. Nothing else changes; requests to it reveal
only which advisories a check looks up. The build image also carries `gcc` and `libc6-dev`, for cgo (`go test -race`).
