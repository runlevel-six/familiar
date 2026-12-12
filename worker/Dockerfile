# SPDX-License-Identifier: Apache-2.0
# familiar reasoning worker (M1.2-S3, ADR-0009): Pydantic AI, installed only
# from the hash-locked requirements.lock (P7), non-root, read-only root.
# Base pinned by digest: python:3.13.18-slim (bookworm), resolved 2026-12-12.
FROM docker.io/library/python@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_CACHE_DIR=1 \
    PYDANTIC_AI_NO_VERSION_CHECK=1 PYDANTIC_AI_NO_BANNER=1 DO_NOT_TRACK=1
COPY requirements.lock /tmp/requirements.lock
RUN pip install --require-hashes --no-deps -r /tmp/requirements.lock && rm /tmp/requirements.lock
# In site-packages: `python -I` (isolated) doesn't import from the working directory.
COPY familiar_worker /usr/local/lib/python3.13/site-packages/familiar_worker
COPY tests /app/tests
WORKDIR /app
# The unit tests run in the build, against the exact installed set.
RUN python -I -m unittest discover -s tests -t . && rm -rf /app/tests && python -I -m compileall -q /usr/local/lib/python3.13/site-packages/familiar_worker
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/runlevel-six/familiar" \
      org.opencontainers.image.title="familiar-worker" \
      org.opencontainers.image.description="familiar v3 reasoning worker (Pydantic AI); stateless, talks only to the control plane and model-gate" \
      org.opencontainers.image.version="${VERSION}"
USER 65532:65532
ENTRYPOINT ["python", "-I", "-m", "familiar_worker.main"]
