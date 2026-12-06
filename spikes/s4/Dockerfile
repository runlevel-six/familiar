# SPDX-License-Identifier: Apache-2.0
# S4 spike image: one engine binary plus acp-supervisor, non-root.
# The engine binary comes from the build context (engine/<ENGINE>), unpacked
# from a release tarball whose GitHub attestation was checked first
# (spikes/s4/README.md). Base images pinned by index digest (2026-12-06):
#   golang:1.27.4        sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5
#   debian:trixie-slim   sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY supervisor/ ./
ARG TARGETOS TARGETARCH
RUN GOWORK=off go vet ./... && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOWORK=off go build -trimpath -ldflags="-s -w" -o /acp-supervisor .

FROM docker.io/library/debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
# git and ripgrep: the engines' file and search tools expect them (OpenCode v1
# downloaded rg from GitHub when it was missing).
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates git ripgrep && \
    rm -rf /var/lib/apt/lists/*
ARG ENGINE
COPY engine/${ENGINE} /usr/local/bin/${ENGINE}
COPY --from=build /acp-supervisor /usr/local/bin/acp-supervisor
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-spike" \
      org.opencontainers.image.description="S4 engine spike: ${ENGINE} behind acp-supervisor (temporary)"
USER 10000:10000
ENTRYPOINT ["/usr/local/bin/acp-supervisor"]
