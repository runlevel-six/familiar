# SPDX-License-Identifier: Apache-2.0
# S4 question 7: the engine on top of the exact familiar-builder image that ran
# stormkeep build 8 with Claude Code (Go 1.26.5, golangci-lint, misspell, node,
# git, make), so the toolbox is the same for all three. ripgrep is added
# because both engines' search tools expect it (Claude Code bundles its own).
FROM ghcr.io/runlevel-six/familiar-builder@sha256:8294a40808e21c33abee748636986c96d5d96c395e0259820cf8475448120801
USER root
RUN apt-get update && apt-get install -y --no-install-recommends ripgrep && rm -rf /var/lib/apt/lists/*
ARG ENGINE
COPY engine/${ENGINE} /usr/local/bin/${ENGINE}
USER 65532:65532
ENTRYPOINT []
CMD ["sleep", "infinity"]
