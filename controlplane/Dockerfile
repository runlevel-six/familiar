# SPDX-License-Identifier: Apache-2.0
# familiar-control: static binary on distroless, non-root. Same pinned bases
# as model-gate (resolved 2026-11-22; golang 1.27.4 since 2026-12-03):
#   golang:1.27.4                      sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5
#   distroless/static-debian12:nonroot sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
# Build from the controlplane/ directory (GOWORK off: the module's own
# go.sum pins the SQLite driver, the only third-party dependency).
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
ENV GOWORK=off GOFLAGS=-mod=readonly
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN go vet ./... && go test ./... && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /familiar-control ./cmd/familiar-control

FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /familiar-control /familiar-control
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-control" \
      org.opencontainers.image.description="familiar v3 control plane: policy decisions, assignments, approvals, admission" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
ENTRYPOINT ["/familiar-control"]
