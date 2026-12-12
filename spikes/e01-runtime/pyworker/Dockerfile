# SPDX-License-Identifier: Apache-2.0
FROM docker.io/library/python@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7
RUN pip install --no-cache-dir "pydantic-ai-slim[anthropic,mcp]" && pip freeze > /requirements.lock
RUN useradd -u 65532 -M -d /nonexistent worker
USER 65532:65532
WORKDIR /work
