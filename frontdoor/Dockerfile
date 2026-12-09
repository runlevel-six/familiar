# SPDX-License-Identifier: Apache-2.0
# A session pod's image (DESIGN §9.6, D52, D56): the supervisor plus Goose
# (and sessionctl, a client for tests and debugging through kubectl exec), and
# the session service (the same image runs it, as /usr/local/bin/session),
# static, on distroless, non-root. The plan profile has no developer
# extension, so no git, ripgrep or shell.
#
# Goose 1.61.1, the version S4 and M1 step 1 tested: the static musl
# release tarballs, pinned by the sha256 GitHub publishes for each asset.
# Check the release's build attestation before changing a digest. The project
# moved from block/goose to aaif-goose/goose; its attestations name the new
# repository, so -R block/goose fails (both verified 2026-12-09):
#   gh attestation verify goose-<arch>-unknown-linux-musl.tar.gz -R aaif-goose/goose \
#     --signer-workflow aaif-goose/goose/.github/workflows/release.yml
# Base images pinned by index digest (as tools/Dockerfile, 2026-12-03).
FROM --platform=$BUILDPLATFORM docker.io/library/golang@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
ARG TARGETOS TARGETARCH VERSION=dev
RUN go vet ./... && go test ./... && \
    for c in supervisor sessionctl session; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/$c ./cmd/$c || exit 1; \
    done

ARG GOOSE_VERSION=1.61.1
ARG GOOSE_SHA256_AMD64=d7e11ce10a3b0ff51ae4d5aacd9e5dd9f874f9cafddee651374b20ed310c7c00
ARG GOOSE_SHA256_ARM64=fdfe76b53d8aae72753328fe83fef6431b7b1e5847f18e796c989758f7883355
RUN case "$TARGETARCH" in \
      amd64) a=x86_64;  sum=$GOOSE_SHA256_AMD64 ;; \
      arm64) a=aarch64; sum=$GOOSE_SHA256_ARM64 ;; \
      *) echo "no Goose for $TARGETARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL -o /tmp/goose.tgz "https://github.com/aaif-goose/goose/releases/download/v${GOOSE_VERSION}/goose-${a}-unknown-linux-musl.tar.gz" && \
    echo "$sum  /tmp/goose.tgz" | sha256sum -c - && \
    mkdir -p /tmp/goose && tar -xzf /tmp/goose.tgz -C /tmp/goose && \
    install -m 0755 /tmp/goose/goose /out/goose

FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/ /usr/local/bin/
COPY profiles /profiles
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-session" \
      org.opencontainers.image.description="Session pod: the front door's supervisor and Goose" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/supervisor"]
CMD ["--", "/usr/local/bin/goose", "acp"]
