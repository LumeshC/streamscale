# StreamScale

Website health and visitor insights. Add the address of a website and StreamScale reports what to fix (broken links,
slow pages, missing titles), watches whether it can be reached, and counts its visitors with one line of code. A local
AI model can explain what to do first.

Underneath is an event processing platform (Kafka, Go, PostgreSQL, Redis) and an engine that reads web pages and
documents, which can also be used on its own (*Data extraction* in the dashboard, `/v1/extractions` in the API).

```
Event Generator (demo) → Kafka (events) → Stream Processor ─┬→ PostgreSQL (durable: events, status, metrics_windows)
                                      ↘ events.dlq    └→ Redis (real-time: rolling metrics, active users, sessions)
                                      ↘ tumbling + sliding windows, computed from the stored events
                                                          ↓
              Kafka (lag only) → analytics-api (REST, :8082) ← PostgreSQL + Redis (read-only)
                                                          ↓  /api
                                        dashboard (React + TypeScript, :3000)

Phase 7 extraction (same Kafka, PostgreSQL, Redis and API):
client ─session or key→ analytics-api /v1/extractions → Kafka extraction.jobs → extraction-worker (Python)
                                                                              │ all HTTP via egress-proxy (SSRF policy)
                                                    PostgreSQL extraction_* ←─┴→ object store (S3 API: raw + artifacts)
```

| Phase | Scope |
|---|---|
| 1 | Generator → Kafka → processor → PostgreSQL |
| 2 | Validation, DLQ, idempotency, retries, processing status |
| 3 | Windowed stream analytics (Go engine behind swappable interfaces) |
| 4 | Redis real-time state with TTLs, pooling, timeouts, circuit breaker |
| 5 | analytics-api: read-only REST API with OpenAPI spec |
| 6 | React + TypeScript dashboard (+ consumer-lag, latency and errors endpoints) |
| 7.1 | Extraction foundation: `/v1/extractions` (API keys), egress-proxy, Python worker, html/rest_api/json/xml/csv connectors, retries/DLQ, object storage |
| 7.2 | Document connectors: PDF, DOCX, XLSX, images (+ optional OCR), ZIP; sandboxed parsers; archive safety rules |
| 7.3 | Isolated JavaScript renderer (Playwright, Chromium sandbox on); `render=auto\|never\|always`; news and ecommerce profiles |
| 7.4 | Performance measurements, docs consistency, acceptance review |
| 8 | Local accounts (sessions + CSRF, per-user API keys), ownership, retry, cancel + delete, JSON/CSV export, full-text search; extraction pages in the dashboard |
| 9 | AI content intelligence with free local models (Ollama): summaries, entities, classification, topics, keywords, schema-based extraction with evidence, semantic search (pgvector); AI panels in the dashboard |
| 10 | Duplicate and version handling, data lifecycle, reliability and admin tools ([docs/phase-10.md](docs/phase-10.md)) |
| 11 | Optional monitoring: Prometheus, Grafana, alerts, traces ([docs/phase-11.md](docs/phase-11.md)) |
| 12.1 | Services that are safe to run as several copies, secure connections, hardened images ([docs/phase-12.md](docs/phase-12.md)) |
| 12.2 | CI/CD: security scans, signed images, deployment stages ([docs/phase-12.md](docs/phase-12.md#cicd)) |
| 12.3 | Kubernetes: Helm chart, network policies, autoscaling ([docs/phase-12.md](docs/phase-12.md#kubernetes), [deployment guide](docs/guides/deployment.md)) |
| 12.4 | Load and failure tests ([docs/phase-12.md](docs/phase-12.md#load-and-failure-tests)) |
| 12.5 | Backups, restore drill, operations guides ([backup guide](docs/guides/backup.md), [incident guide](docs/guides/incidents.md)) |
| 13 | Website reports: broken, missing and slow pages of a website from its address ([docs/phase-13.md](docs/phase-13.md)) |
| 14 | Visitor tracking: page views and visitors of a website with one added line ([docs/phase-14.md](docs/phase-14.md), [guide](docs/guides/visitor-tracking.md)) |
| 15.1 | Load time in a browser, what customers look for, search and sharing preview ([docs/phase-15.md](docs/phase-15.md)) |
| 15.2 | Regular checks, outages, uptime and a weekly report ([docs/phase-15.md](docs/phase-15.md#reliability-152)) |
| P1-3 | Start page, setup steps per website, one Account page, demo analytics in development only ([docs/p1-3-product-shell.md](docs/p1-3-product-shell.md)) |
| P1-4 | AI quality: evaluation on 32 made-up websites as a CI gate, answers in StreamScale's own words, search cut-off, AI errors in plain words ([docs/p1-4-ai-quality.md](docs/p1-4-ai-quality.md)) |
| P1-5 | Browser tests: 12 journeys through the built product, every page checked with axe; page titles take the focus, skip link ([docs/p1-5-browser-tests.md](docs/p1-5-browser-tests.md)) |

Phase 12 runs on a local test cluster; nothing is deployed to a public environment yet. Its open
points are in the [acceptance review](docs/phase-12.md#acceptance-review-spec-9).

## Prerequisites

- Docker and Docker Compose — **this is all you need to run everything**
- Go 1.23+ (it downloads the Go version named in `go.mod`) — only to run Go tests or services outside Docker (`export PATH="$HOME/sdk/go/bin:$PATH"` if needed)
- Node.js 24 — optional; only for running the dashboard dev server without Docker
- `curl` (optional)

## Run frontend + backend

### Option A — everything in Docker (recommended)

```bash
docker compose -f infrastructure/docker/docker-compose.yml up --build -d
```

or `make up`. This starts Kafka, PostgreSQL, Redis,
the stream processor, analytics-api and the dashboard. When `docker compose ps` shows
everything healthy (about a minute on first build):

| What | URL |
|---|---|
| **Dashboard** | http://localhost:3000 (sign in; create the first account with `make create-user`, below) |
| analytics-api | http://localhost:8082 (`/health`, `/openapi.yaml`) |
| stream-processor health | http://localhost:8081/readyz |
| extraction API | http://localhost:8082/v1/extractions (needs a session or an API key; see below) |

Compose also starts `egress-proxy`, `extraction-worker`, `extraction-renderer` and `objectstore`. None of them
publish host ports: the worker sits on internal-only networks and reaches the internet
only through the proxy.

The dashboard only talks to analytics-api: its nginx proxies `/api/*` →
`analytics-api:8082` (same origin, no CORS). 1-minute charts fill in as windows close
(the first closes about a minute after events start flowing).

Stop: `docker compose -f infrastructure/docker/docker-compose.yml down` (keeps the
PostgreSQL volume) or `make down` (also deletes data).

### Extraction (Phase 7)

```bash
make extraction-key        # prints a key and an EXTRACTION_API_KEYS=local:<sha256> line
# put that line in ./.env (git-ignored), then:
make up
KEY=<the printed key>
curl -s -X POST localhost:8082/v1/extractions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"urls":["https://example.com/"]}'
curl -s localhost:8082/v1/extractions/<job_id> -H "Authorization: Bearer $KEY"
curl -s localhost:8082/v1/extractions/<job_id>/sources/<source_id>/result -H "Authorization: Bearer $KEY"
make extraction-logs
```

Service keys in `EXTRACTION_API_KEYS` are optional since Phase 8; requests without a
session or a key get `401`. Everything else works as before. Details:
[docs/phase-7.md](docs/phase-7.md).

### Accounts and the extraction workflow (Phase 8)

```bash
make create-user EMAIL=you@example.com ROLE=admin   # prompts for the password (12+ characters)
make list-users
make delete-user EMAIL=you@example.com              # deletes the account and all of its data (asks to confirm)
make dead-letters                                   # failed messages; make replay-dead-letter ID=… / discard-dead-letter ID=…
make grafana-password && make up-monitoring         # optional: Grafana :3001, Prometheus :9090, Alertmanager :9093, Tempo :3200 (docs/phase-11.md)
```

Then open http://localhost:3000 and sign in: one sign-in covers every page. From there you can submit one URL
or up to 100, follow progress (the page refreshes itself until the job finishes), open
each URL's result, retry failed URLs, export JSON or CSV, delete a job (pending work is
cancelled and the data permanently removed), search extracted text, and create personal
API keys for scripts.

The same steps with `curl` and a session (cookies plus the CSRF token for changes):

```bash
API=http://localhost:8082; JAR=$(mktemp)
read -rs PW   # your password, kept out of shell history
curl -s -c $JAR -X POST $API/v1/auth/login -H 'Content-Type: application/json' \
  -d "{\"email\":\"you@example.com\",\"password\":\"$PW\"}"         # returns csrf_token
CSRF=<csrf_token>
curl -s -b $JAR -X POST $API/v1/auth/keys -H "X-CSRF-Token: $CSRF" \
  -H 'Content-Type: application/json' -d '{"name":"scripts"}'          # token shown once
```

With a personal key (`ssk_…`) no CSRF token is needed:

```bash
KEY=<ssk_ token>; H="Authorization: Bearer $KEY"
curl -s -X POST $API/v1/extractions -H "$H" -H 'Content-Type: application/json' \
  -d '{"urls":["https://example.com/"],"profile":"auto"}'              # 202 + job_id
curl -s "$API/v1/extractions?status=failed&limit=20" -H "$H"           # history, filters, cursor
curl -s $API/v1/extractions/<job_id>/result -H "$H"                     # per-URL summary
curl -s -X POST $API/v1/extractions/<job_id>/retry -H "$H"              # re-queue failed URLs
curl -s -OJ "$API/v1/extractions/<job_id>/download?format=csv" -H "$H"  # or format=json
curl -s "$API/v1/search?q=rainfall&source_type=html" -H "$H"            # full-text search
curl -s -X DELETE $API/v1/extractions/<job_id> -H "$H"                  # cancel + delete
```

Every route and field is in [analytics-api/api/openapi.yaml](analytics-api/api/openapi.yaml).
Details: [docs/phase-8.md](docs/phase-8.md).

### Option B — dashboard dev server (hot reload) against the Docker backend

Start the backend (Option A), then run Vite on port 5173. It proxies `/api` to
`http://localhost:8082`.

With Node.js 20+ installed:

```bash
cd dashboard
npm ci
npm run dev
```

Without Node.js (runs Node in Docker):

```bash
make dashboard-install
make dashboard-dev
```

Open http://localhost:5173. To point the dev server at another API, set
`API_TARGET` (e.g. `API_TARGET=http://staging-host:8082 npm run dev`).

### Option C — analytics-api from source

With the Compose stack running (it provides Kafka/PostgreSQL/Redis on localhost),
stop the containerized API and run it with Go:

```bash
docker compose -f infrastructure/docker/docker-compose.yml stop analytics-api
go run ./analytics-api
```

Defaults point at `localhost` (PostgreSQL 5432, Redis 6379, Kafka 9092). The Kafka
broker advertises `kafka:9092`, so for consumer lag from a host-run API add
`127.0.0.1 kafka` to `/etc/hosts` or set `API_KAFKA_ENABLED=false`.

## Dashboard

The start page lists your websites and the next setup step of each. A website has an overview (what to set up, what to
fix first, the latest numbers), its reports ([docs/phase-13.md](docs/phase-13.md)), reliability
([docs/phase-15.md](docs/phase-15.md#reliability-152)), visitors ([docs/phase-14.md](docs/phase-14.md)) and settings.
*Data extraction* holds jobs and document search, *Account* the password, sign-ins and API keys; admins also see *Operations*.

### Demo analytics (development only)

The dashboard of the generated test events is not part of a production build, and the API answers its routes with 404
unless `DEMO_ANALYTICS=true`. To see it:

```bash
make demo
```

```bash
make dashboard-dev
```

Then sign in as an admin at http://localhost:5173. `make demo` also starts the event generator (~100 events/s, health at
http://localhost:8080/healthz); `make demo-stop` ends both. The page has ten sections, all from analytics-api, all
following one time range (15m / 1h / 6h / 24h) and one auto-refresh cadence (5s–1m or off):

| Section | Endpoint |
|---|---|
| System overview | `/health`, `/metrics/overview` |
| Event throughput | `/metrics/events` (1m, or 1s for the last 15 min) |
| Kafka consumer lag | `/metrics/consumer-lag` |
| Processing latency | `/metrics/latency` (p50/p95/p99, max 3 h) |
| Revenue | `/metrics/revenue` |
| Payment success/failure | `/metrics/payments` |
| Active users | `/metrics/events` (per minute) + `/metrics/overview` (live) |
| Regional distribution | `/metrics/regions` |
| Event type distribution | `/metrics/event-types` |
| Recent errors | `/errors` |

Every section has loading, error (with retry and request ID), empty, and "showing last
good data" states; charts have a table view; light and dark themes; responsive down to
phone width. Details: [docs/phase-6.md](docs/phase-6.md).

Phase 8 adds signed-in pages for extraction: submit one URL or a batch, follow job progress,
retry failed URLs, preview results, export JSON or CSV, delete jobs, search extracted text,
and manage personal API keys. Create the first account with `make create-user`. Details:
[docs/phase-8.md](docs/phase-8.md#dashboard-82).

### AI features (Phase 9)

Optional, per job, with free local models. Install [Ollama](https://ollama.com) on the host
and keep it running while you use AI features (extraction works without it):

```bash
brew install ollama
```

```bash
ollama serve
```

```bash
ollama pull llama3.2:3b && ollama pull nomic-embed-text
```

Then tick AI features on the submit form, or add them on a job page: summary, named
entities, classification, topics, keywords, fields from a JSON Schema (each value backed by
evidence from the text, never invented), and "searchable by meaning" for semantic search
(Data extraction → Search documents → Meaning). With `curl`:

```bash
curl -s -X POST $API/v1/extractions -H "$H" -H 'Content-Type: application/json' \
  -d '{"urls":["https://example.com/"],"ai":{"features":["summary","entities","embeddings"]}}'
curl -s $API/v1/extractions/<job_id>/ai -H "$H"
curl -s "$API/v1/search?mode=semantic&q=documentation+examples" -H "$H"
```

Details, limitations and measured evaluation: [docs/phase-9.md](docs/phase-9.md).

## Inspecting the backend directly

```bash
make api        # /health
make windows    # closed windows in PostgreSQL
make realtime   # Redis live view via the processor
make status     # processing outcomes
make logs       # follow processor, generator and API logs
```

```bash
# With DEMO_ANALYTICS=true (make demo). KEY: an admin's API key (dashboard → Account) or a service key
AUTH="Authorization: Bearer $KEY"
curl -s -H "$AUTH" http://127.0.0.1:8082/metrics/consumer-lag
curl -s -H "$AUTH" http://127.0.0.1:8082/metrics/latency
curl -s -H "$AUTH" "http://127.0.0.1:8082/errors?limit=5"
curl -s -H "$AUTH" "http://127.0.0.1:8082/metrics/events?interval=1m&limit=10"
```

## Phase summaries

**Phase 3 — analytics.** Tumbling 1s (`eps_1s`) and 1m (`metrics_1m`), sliding 5m/1m
(`metrics_5m_slide_1m`); event time; computed from the stored events since Phase 12.1.
[docs/phase-3.md](docs/phase-3.md)

**Phase 4 — Redis.** Rolling per-second buckets, active users, sessions, per-user rate
limiting; one atomic Lua script per inserted event; every key has a TTL; circuit
breaker so Redis outages never block processing. [docs/phase-4.md](docs/phase-4.md)

**Phase 5 — analytics-api.** Read-only REST over closed windows and live state; strict
validation, one error envelope, keyset pagination, per-request timeouts, OpenAPI 3.0
([analytics-api/api/openapi.yaml](analytics-api/api/openapi.yaml)). [docs/phase-5.md](docs/phase-5.md)

**Phase 6 — dashboard.** React + TypeScript (Vite, Recharts), plus API endpoints for
consumer lag, processing latency and recent errors. [docs/phase-6.md](docs/phase-6.md)

**Phase 7 — extraction (milestones 7.1–7.3).** Authenticated URL submission (1–100 per job,
idempotent), a Go egress proxy that checks every dialed IP (SSRF, including DNS
rebinding), a Python worker with classification by magic bytes, headers and content,
eleven connectors (HTML, rendered HTML, REST API, JSON, XML, CSV, PDF, DOCX, XLSX,
images, ZIP) with sandboxed parsing, an isolated JavaScript renderer, news and
e-commerce profiles, a versioned result schema, bounded retries via `extraction.retry`,
DLQ, deterministic message IDs, and S3-compatible artifact storage.
[docs/phase-7.md](docs/phase-7.md), [connectors](docs/extraction/connectors.md),
[Kafka](docs/extraction/kafka.md), [schema](docs/extraction/schema.md),
[security](docs/extraction/security.md)

**Phase 8 — accounts and extraction in the dashboard.** Local accounts created by an
admin CLI (Argon2id passwords, HttpOnly session cookie, CSRF token, login throttling),
per-user API keys, per-owner access to every extraction route, retry, cancel + permanent
delete, JSON/CSV export with CSV-injection guarding, PostgreSQL full-text search, and the
dashboard pages for all of it. [docs/phase-8.md](docs/phase-8.md)

## Configuration

| Variable | Default |
|---|---|
| `KAFKA_BROKERS` | `localhost:9092` |
| `KAFKA_TOPIC` / `KAFKA_DLQ_TOPIC` | `events` / `events.dlq` |
| `ANALYTICS_ALLOWED_LATENESS_MS` | `30000` |
| `PROCESSOR_MAX_RETRIES` | `3` |
| `DATABASE_MIGRATE` (processor) | `true`; Compose and Kubernetes: `false`, the setup step migrates ([P0-3](docs/p0-roles.md)) |
| `DB_ROLE_<PURPOSE>_URL` (setup step) | none; the services' own database roles, created by the migration step ([P0-3](docs/p0-roles.md)) |
| `DB_<PURPOSE>_PASSWORD` (Compose `.env`) | local-only defaults; the password of each service's database role |
| `REDIS_ENABLED` / `REDIS_ADDR` | `true` / `localhost:6379` |
| `API_HTTP_ADDR` | `:8082` |
| `API_REQUEST_TIMEOUT_MS` | `5000` |
| `API_KAFKA_ENABLED` | `true` |
| `API_LATENCY_MAX_RANGE_MINUTES` | `180` |
| `EXTRACTION_API_KEYS` | empty (optional service keys; users sign in or use personal keys) |
| `EXTRACTION_MAX_ATTEMPTS` / `EXTRACTION_FETCH_TIMEOUT_S` | `3` / `30` |
| `EGRESS_DOMAIN_RPS` / `EGRESS_DOMAIN_BURST` | `5` / `20` |
| `EGRESS_DOMAIN_CONCURRENCY` / `EGRESS_DOMAIN_WAIT_MS` / `EGRESS_DOMAIN_LIMITS` | `2` / `5000` / none (`example.com=1/1,…` = rps/concurrency) |
| `API_COOKIE_SECURE` | `true` (Compose sets `false` for http://localhost) |
| `API_SESSION_TTL_H` / `API_SESSION_IDLE_MIN` | `12` / `120` |
| `API_LOGIN_MAX_FAILURES` / `API_LOGIN_WINDOW_MIN` | `5` / `15` |
| `API_PUBLIC_URL` | `http://localhost:3000`: the dashboard's address, used in emailed links (P0-1) |
| `API_SIGNUP_ENABLED` | `true`: people may create accounts (needs a mail server) |
| `API_SIGNUPS_PER_HOUR` / `API_EMAILS_PER_ADDRESS_PER_HOUR` | `60` (all sign-ups together) / `5` (notices of a changed password are always sent) |
| `API_SMTP_ADDR` / `API_SMTP_TLS` / `API_SMTP_FROM` | empty (no emails: no sign-up or reset) / `starttls` / `StreamScale <no-reply@localhost>`; Compose: `mailpit:1025`, `none` |
| `API_SMTP_USERNAME` / `API_SMTP_PASSWORD` | empty; set in `.env` or a Secret, never in source control |
| `AI_PROVIDER` / `AI_OLLAMA_URL` | `ollama` / `http://host.docker.internal:11434` (`fake` = no model, for tests) |
| `AI_TEXT_MODEL` / `AI_EMBED_MODEL` | `llama3.2:3b` / `nomic-embed-text` |
| `AI_DAILY_TOKEN_LIMIT` | `2000000` (0 = unlimited) |
| `EXTRACTION_FRESHNESS_S` | `3600`: a URL fetched within this window is reused, not fetched again (`refresh: true` forces a fetch) |
| `RETENTION_RAW_DAYS` / `RETENTION_RESULTS_DAYS` / `RETENTION_VERSIONS_KEEP` | `0` / `0` / `0`: keep everything ([docs/phase-10.md](docs/phase-10.md#data-lifecycle-102)) |
| `CLEANUP_INTERVAL_S` / `CLEANUP_GRACE_S` | `3600` / `3600` |
| `EVENTS_RETENTION_DAYS` / `EVENTS_CLEANUP_INTERVAL_S` | `0` (keep; otherwise >= 2) / `3600`: delete raw events after N days ([docs/event-retention.md](docs/event-retention.md)) |
| `SITE_VISITS_RETENTION_DAYS` / `SITE_TOTALS_RETENTION_MONTHS` | `7` / `13`: single visits and daily totals of websites ([docs/phase-14.md](docs/phase-14.md#how-visits-are-stored-142)) |
| `SITE_VISITS_PER_DAY` | `500000`: visits stored per website and day (UTC), 0 = no limit ([docs/phase-14.md](docs/phase-14.md#how-visits-are-stored-142)) |
| `SITE_REPORT_MEASURED_PAGES` | `3`: pages per website report whose load time is measured in a browser; 0 = none ([docs/phase-15.md](docs/phase-15.md)) |
| `SITE_GUIDE_QUESTIONS_PER_DAY` | `30`: questions per user and UTC day to the AI guide of website reports; 0 = none ([docs/phase-15.md](docs/phase-15.md)) |
| `SITE_GUIDE_RUNS_PER_DAY` | `20`: plans and suggested titles the AI guide makes per user and UTC day; one already made is shown again without counting; 0 = none |
| `SITE_CHECK_INTERVAL_S` | `300`: time between two checks of a watched website ([docs/phase-15.md](docs/phase-15.md#reliability-152)) |
| `API_OPS_ADDR` | `:8092`: Prometheus `/metrics` and health for the API (internal; [docs/phase-11.md](docs/phase-11.md)) |
| `EXTRACTION_STALE_JOB_S` | `3600`: stuck queued/retrying URLs are re-dispatched ([docs/phase-10.md](docs/phase-10.md#reliability-103)) |

Full lists: `.env.example`, [docs/phase-4.md](docs/phase-4.md), [docs/phase-5.md](docs/phase-5.md), [docs/phase-8.md](docs/phase-8.md#configuration).

## Tests

```bash
make test-unit        # Go unit tests (no Docker)
make test-e2e         # Go integration tests with testcontainers (needs Docker)
make dashboard-test   # dashboard typecheck + Vitest (Node in Docker)
make bench            # analytics engine microbenchmark
make test-extraction-e2e     # Phase 7 + 8 full pipeline against local fixture servers (Docker)
make test-browser            # P1-5: 12 journeys through the dashboard in Chromium, with accessibility checks (Docker)
make worker-lint worker-test # Python worker: ruff, mypy --strict, pytest (in Docker)
make worker-test-integration # worker DB semantics against real PostgreSQL (Docker)
make intelligence-lint intelligence-test intelligence-test-integration  # AI worker (Docker; pgvector)
make ai-eval                 # Phase 9 evaluation against the local models (needs Ollama)
make guide-eval              # P1-4: scores of the website guide from recorded replies (no model needed; also in CI)
make guide-eval-record       # asks the local model again, after a changed prompt (needs Ollama)
```

With Node.js installed: `cd dashboard && npm ci && npm run typecheck && npm test`.

## Docs

- `docs/phase-1.md` — vertical slice
- `docs/phase-2.md` — reliable processing
- `docs/phase-3.md` — windowing strategy, state, time semantics, tradeoffs
- `docs/phase-4.md` — Redis keys, TTLs, consistency and failure behavior
- `docs/phase-5.md` — analytics API: endpoints, validation, pagination, errors, timeouts, anomalies
- `docs/phase-6.md` — dashboard and the operational endpoints
- `docs/phase-7.md` — extraction engine; `docs/extraction/` — connectors, Kafka, schema, security, ADR
- `docs/specs/phase-7-cursor-spec.md` — Phase 7 specification and acceptance criteria
- `docs/phase-8.md` — accounts, sessions, extraction operations, search, dashboard pages
- `docs/specs/phase-8-spec.md` — Phase 8 specification and acceptance criteria
- `docs/phase-9.md` — AI content intelligence: architecture, providers, validation, semantic search, evaluation
- `docs/specs/phase-9-spec.md` — Phase 9 specification and acceptance criteria
- `docs/phase-10.md` — duplicates, content hashing, versions and change detection, data lifecycle
- `docs/specs/phase-10-spec.md` — Phase 10 specification and acceptance criteria
- `docs/phase-11.md` — monitoring, alerts and tracing
- `docs/phase-12.md` — running several copies, outages, secure connections, images, CI/CD,
  Kubernetes, load and failure tests, backups
- `docs/phase-13.md` — website reports ([user guide](docs/guides/website-reports.md)); `docs/specs/phase-13-spec.md` — specification
- `docs/phase-14.md` — visitor tracking ([guide for website owners](docs/guides/visitor-tracking.md)); `docs/specs/phase-14-spec.md` — specification
- `docs/phase-15.md` — a website's guide: load time, customers, appearance, reliability; `docs/specs/phase-15-spec.md` — specification
- `docs/guides/` — [architecture](docs/guides/architecture.md) (diagrams), [deployment](docs/guides/deployment.md),
  [operations](docs/guides/operations.md), [incidents](docs/guides/incidents.md),
  [security](docs/guides/security.md), [backup and restore](docs/guides/backup.md)
- `docs/specs/phase-12-spec.md` — Phase 12 specification and acceptance criteria

## Known limitations

- No rate limiting on the metrics routes; they need an admin or a service key.
- Extraction 7.1 limitations: see [docs/phase-7.md](docs/phase-7.md#known-limitations-71).
- Totals and charts use closed windows, so they lag ~1–2 minutes; the live tiles come from Redis.
- Consumer-lag history in the dashboard is session-local (the API reports point-in-time lag).
- Latency percentiles read raw rows and are capped at 3 hours per request.
- Redis real-time state is best-effort (can under-count during outages); single-node/Sentinel only.
- Analytics microbenchmarks are not end-to-end throughput claims.
