# Build context: repository root (shares the JSON Schemas under pkg/*/contract).
FROM python:3.15.3-slim-bookworm@sha256:703fe652e2a2e47adbeaad9e7513221004a80f013c7c2e01a5ddccf2854c43cc AS base
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1
RUN useradd --system --uid 10001 --no-create-home worker
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apt-get update && apt-get upgrade -y && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY intelligence-worker/requirements.txt /app/requirements.txt
RUN pip install -r /app/requirements.txt
COPY pkg/intelligence/contract/schemas/v1 /app/contract/intelligence
COPY pkg/extraction/contract/schemas/v1 /app/contract/extraction
ENV PYTHONPATH=/app/src AI_CONTRACT_DIR=/app/contract

# Test image: dev tools; the repo is mounted at /repo when tests run.
FROM base AS test
COPY intelligence-worker/requirements-dev.txt /app/requirements-dev.txt
RUN pip install -r /app/requirements-dev.txt
WORKDIR /repo/intelligence-worker
ENV PYTHONPATH=/repo/intelligence-worker/src AI_CONTRACT_DIR=

FROM base AS runtime
COPY intelligence-worker/src /app/src
USER 10001
EXPOSE 8086
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8086/healthz', timeout=2).status == 200 else 1)"
ENTRYPOINT ["python", "-m", "streamscale_intelligence"]
