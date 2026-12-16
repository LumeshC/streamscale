# Build context: repository root (shares the JSON Schemas in pkg/extraction/contract).
FROM python:3.12.16-slim-bookworm@sha256:44cf1793efa7c7a476bb0f2cff81443f4a072c90c1cb127e2924933daa3e8c64 AS base
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1
RUN useradd --system --uid 10001 --no-create-home worker
# tesseract is only used when OCR is enabled (EXTRACTION_OCR_ENABLED=true and options.ocr).
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends tesseract-ocr tesseract-ocr-eng \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY extraction-worker/requirements.txt /app/requirements.txt
RUN pip install -r /app/requirements.txt
COPY pkg/extraction/contract/schemas/v1 /app/contract
ENV PYTHONPATH=/app/src EXTRACTION_CONTRACT_DIR=/app/contract

# Test image: dev tools; the repo is mounted at /repo when tests run.
FROM base AS test
COPY extraction-worker/requirements-dev.txt /app/requirements-dev.txt
RUN pip install -r /app/requirements-dev.txt
WORKDIR /repo/extraction-worker
ENV PYTHONPATH=/repo/extraction-worker/src EXTRACTION_CONTRACT_DIR=/repo/pkg/extraction/contract/schemas/v1

FROM base AS runtime
COPY extraction-worker/src /app/src
USER 10001
EXPOSE 8084
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8084/healthz', timeout=2).status == 200 else 1)"
ENTRYPOINT ["python", "-m", "streamscale_extraction"]
