# The browser that walks through the dashboard (analytics-api/e2e/browser_test.go). Built with dashboard/ as context.
FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202
ENV PLAYWRIGHT_BROWSERS_PATH=/browsers
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
# The Chromium that belongs to the Playwright of package.json, so the two always match.
RUN npx playwright install --with-deps --only-shell chromium && rm -rf /var/lib/apt/lists/*
COPY e2e ./e2e
RUN mkdir /results && chown node /results
USER node
# What a failed journey left (screenshot, page, trace) goes into one file; the exit code stays that of the tests.
CMD ["sh", "-c", "npx playwright test --config e2e/playwright.config.ts; code=$?; tar czf /results/results.tgz -C /results/tests . 2>/dev/null; exit $code"]
