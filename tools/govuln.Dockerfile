# SPDX-License-Identifier: Apache-2.0
# govuln (design §6.1, D27 step 3): the nightly Go reachability check, which
# runs beside the vulnerability scanner, outside familiar. Our job (cmd/govuln,
# standard library only) plus govulncheck from golang.org/x/vuln, pinned by
# version and verified against the Go checksum database at build time. A
# separate image so the tool servers' image carries no third-party code.
# Base images as in Dockerfile (golang 1.27.4, distroless static nonroot).
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY go.mod ./
COPY internal ./internal
COPY cmd ./cmd
ARG TARGETOS TARGETARCH VERSION=dev GOVULNCHECK_VERSION=v1.10.0
RUN go vet ./internal/govuln ./internal/registry ./cmd/govuln && \
    go test ./internal/govuln ./internal/registry ./cmd/govuln && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/govuln ./cmd/govuln
# govulncheck through a throwaway module: go get checks every module against
# the Go checksum database (sum.golang.org), and go build cross-compiles.
RUN mkdir /gvc && cd /gvc && go mod init govuln.local/build && \
    go get golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION} && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/govulncheck golang.org/x/vuln/cmd/govulncheck

FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/govuln /govuln
COPY --from=build /out/govulncheck /govulncheck
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-govuln" \
      org.opencontainers.image.description="Nightly govulncheck of the Go binaries in running images, for familiar's vuln-read" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
ENTRYPOINT ["/govuln"]
