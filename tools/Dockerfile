# SPDX-License-Identifier: Apache-2.0
# familiar's brokers (tools/README.md) in one static, distroless, non-root
# image, plus the v2 binaries 1.0 doesn't deploy. Base images pinned by multi-arch index digest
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
      org.opencontainers.image.description="familiar's brokers: each holds one credential and asks the control plane about every call (forge, repository reads, Go module proxy, web search and fetch, cluster, metrics, vulnerability and Ceph reads, inventory collection)" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
