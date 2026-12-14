# SPDX-License-Identifier: Apache-2.0
# All six read-only MCP tool servers in one static, distroless, non-root
# image (design §4.1, T8), propose-change (Phase 2's PR broker, §7), work-repo (the front door's work-repo broker, §9.6), web-search and web-read (its search and fetch brokers, M6 milestone 3,
# §9.6), plus vuln-intel, the daily KEV/EPSS fetch that
# runs as a CronJob outside familiar (design §6.1; not an MCP server). Base images pinned by multi-arch index digest
# (resolved 2026-11-22; golang bumped to 1.27.4 on 2026-12-03 for GO-2026-6859; see model-gate/Dockerfile for the tags).
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY go.mod ./
COPY internal ./internal
COPY cmd ./cmd
ARG TARGETOS TARGETARCH VERSION=dev
RUN go vet ./... && go test ./... && \
    for c in cluster-read metrics-query ceph-health cert-probe host-read vuln-read propose-change vuln-intel feed-reader forge-broker dispatcher repo-read drafts work-repo web-search web-read inventory-collect go-proxy canary; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/$c ./cmd/$c || exit 1; \
    done

FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/ /
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-tools" \
      org.opencontainers.image.description="MCP tool servers for familiar: cluster-read, metrics-query, ceph-health, cert-probe, host-read, vuln-read (read-only); propose-change (PRs to the app repo); vuln-intel (KEV/EPSS fetch); forge-broker (git proxy for Phase 4 builds); dispatcher (runs Phase 4 builds); repo-read (the designer's read-only view of the owner's repositories); and drafts (design drafts the owner reviews and publishes)" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
