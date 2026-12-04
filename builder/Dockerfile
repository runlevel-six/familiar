# SPDX-License-Identifier: Apache-2.0
# familiar-builder (DESIGN §9.1a): the toolbox for Phase 4's prefetch, build
# and verify steps. It runs only inside Kata Jobs in familiar-build, never with a
# credential. Everything is pinned:
#   - base images by digest;
#   - Claude Code by builder/claude-code/package-lock.json (npm ci checks the
#     sha512 of every tarball);
#   - Go tools by version, checked against the Go checksum database at build time.
# The build step has no network, so every tool a target repo's checks need
# must be in here: Go, a C toolchain (for `go test -race`), golangci-lint,
# misspell, betterleaks (verify's secret scan), node (for `node --check`), git and make.
#
# Go must be the version in the target repo's go.mod: the build step can't
# download another toolchain (GOTOOLCHAIN=local), and golangci-lint can't read
# the export data of a newer Go than it was released for (tested 2026-12-04:
# Go 1.27.4 with golangci-lint 2.12.2 fails every typecheck). One image per Go
# version; the dispatcher picks the one matching go.mod. This one is Go 1.26.5,
# for stormkeep. It is a toolbox, never shipped, so a Go patch release with a
# stdlib advisory matters less here than in our service images.
#
# Claude Code's version also fixes the betas model-gate's builder role allows
# (docs/reference/model-gate.md). Change them together.

# Go tools, through a throwaway module: go get checks every module against
# sum.golang.org, and go build cross-compiles. Same Go as the toolchain below.
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:705e964a93a2fd2e75c7d59bb7d781b57e30f12293ffde5175c69229e18fb678 AS gotools
ARG TARGETOS TARGETARCH GOLANGCI_LINT_VERSION=v2.12.2 MISSPELL_VERSION=v0.3.4 BETTERLEAKS_VERSION=v1.10.1
RUN mkdir /t && cd /t && go mod init builder.local/tools && \
    go get github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION} \
           github.com/client9/misspell/cmd/misspell@${MISSPELL_VERSION} \
           github.com/betterleaks/betterleaks@${BETTERLEAKS_VERSION} && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/ \
      github.com/golangci/golangci-lint/v2/cmd/golangci-lint github.com/client9/misspell/cmd/misspell github.com/betterleaks/betterleaks

# The Go toolchain for the target platform: golang 1.26.5.
FROM docker.io/library/golang@sha256:705e964a93a2fd2e75c7d59bb7d781b57e30f12293ffde5175c69229e18fb678 AS go

FROM docker.io/library/node@sha256:83079001d4ca6bf276035aa1c7b819b9542fc87a858a4fdc52ccc014bbf92143
RUN apt-get update && \
    apt-get install -y --no-install-recommends git make ca-certificates gcc libc6-dev && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 65532 builder && useradd -u 65532 -g 65532 -m -d /home/builder -s /bin/bash builder
COPY --from=go /usr/local/go /usr/local/go
COPY --from=gotools /out/golangci-lint /out/misspell /out/betterleaks /usr/local/bin/
# Claude Code: the postinstall script links the platform's native binary, which
# npm ci picked by os/cpu/libc from the lock file.
COPY claude-code/package.json claude-code/package-lock.json /opt/claude-code/
RUN cd /opt/claude-code && npm ci --omit=dev --no-audit --no-fund && \
    ln -s /opt/claude-code/node_modules/.bin/claude /usr/local/bin/claude && \
    npm cache clean --force && rm -rf /root/.npm
ENV PATH=/usr/local/go/bin:$PATH \
    GOTOOLCHAIN=local \
    DISABLE_AUTOUPDATER=1 \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \
    DISABLE_TELEMETRY=1 \
    DISABLE_ERROR_REPORTING=1
# A version check at build time, so a broken link fails the build, not a Job.
# Claude Code (a Bun binary) crashes under qemu emulation, so a cross-built
# image only checks that the binary resolves; a native build runs it.
ARG TARGETARCH BUILDARCH
RUN test -x "$(readlink -f /usr/local/bin/claude)" && \
    if [ "$TARGETARCH" = "$BUILDARCH" ]; then claude --version; else echo "claude: cross-built, not run"; fi && \
    go version && golangci-lint version && misspell -v && betterleaks version && node --version && git --version
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-builder" \
      org.opencontainers.image.description="Toolbox for familiar's Phase 4 build Jobs: Go, Claude Code, golangci-lint, misspell, node, git" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
WORKDIR /work
