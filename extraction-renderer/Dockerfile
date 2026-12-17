# Isolated JavaScript renderer. Build context: repository root.
# The image tag and the playwright pin in requirements.txt must match.
FROM mcr.microsoft.com/playwright/python:v1.65.3-noble@sha256:480ed4660a817474a498c4d4f8cd58871a6d4354e57aa048d8ed53c3f2cc17f6 AS base
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
# Security updates released after the pinned base image. Deployments pin the built image by digest.
# Some of Ubuntu's servers lag behind: right after a new security update they announce files that they do not have
# yet. So a failed update is repeated with other servers: first Azure's mirror, then Ubuntu's archive.
RUN for try in 1 2 3 4 5; do \
        apt-get -o APT::Update::Error-Mode=any update && apt-get upgrade -y && break; \
        if [ "$try" = 5 ]; then exit 1; fi; \
        echo "package update failed (try $try)"; \
        case "$try" in 1) from=security to=azure.archive;; *) from=azure.archive to=archive;; esac; \
        grep -rl "//$from.ubuntu.com" /etc/apt | xargs -r sed -i "s|//$from.ubuntu.com|//$to.ubuntu.com|g"; \
        sleep 10; \
    done; \
    rm -rf /var/lib/apt/lists/*
COPY extraction-renderer/requirements.txt /app/requirements.txt
# The image has no venv module; install into its Python (this image runs only the renderer).
RUN pip install --break-system-packages -r /app/requirements.txt

FROM base AS test
COPY extraction-renderer/requirements-dev.txt /app/requirements-dev.txt
RUN pip install --break-system-packages -r /app/requirements-dev.txt
WORKDIR /repo/extraction-renderer
ENV PYTHONPATH=/repo/extraction-renderer/src

FROM base AS runtime
# The running service installs nothing: drop the installers and the old packages bundled in them.
RUN pip uninstall -y --break-system-packages virtualenv pip && rm -rf /root/.cache
# Every closed browser leaves processes behind that only the container's first process can clear. Python does not, and
# they count towards the process limit until no browser starts any more. tini clears them.
RUN apt-get update && apt-get install -y --no-install-recommends tini && rm -rf /var/lib/apt/lists/*
COPY extraction-renderer/src /app/src
ENV PYTHONPATH=/app/src HOME=/tmp
# pwuser is the image's unprivileged user; Chromium keeps its own sandbox (no --no-sandbox).
USER 1001:1001
EXPOSE 8085
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8085/healthz', timeout=2).status == 200 else 1)"
ENTRYPOINT ["tini", "--", "python", "-m", "streamscale_renderer"]
