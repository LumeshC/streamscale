# StreamScale — Phases 1–7 (7: milestones 7.1–7.3)

Distributed real-time event processing platform with a live analytics dashboard, plus a
URL/document extraction engine (Phase 7).

```
Event Generator → Kafka (events) → Stream Processor ─┬→ PostgreSQL (durable: events, status, metrics_windows)
                                      ↘ events.dlq    └→ Redis (real-time: rolling metrics, active users, sessions)
                                      ↘ analytics.Engine (tumbling + sliding windows)
                                                          ↓
              Kafka (lag only) → analytics-api (REST, :8082) ← PostgreSQL + Redis (read-only)
                                                          ↓  /api
                                        dashboard (React + TypeScript, :3000)

Phase 7 extraction (same Kafka, PostgreSQL, Redis and API):
client ─Bearer key→ analytics-api /v1/extractions → Kafka extraction.jobs → extraction-worker (Python)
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

Not yet: Phase 7.4 (performance measurements, final review), user authentication (8), Kubernetes, Prometheus/Grafana, autoscaling, AWS.

## Prerequisites

- Docker and Docker Compose — **this is all you need to run everything**
- Go 1.23+ — only to run Go tests or services outside Docker (`export PATH="$HOME/sdk/go/bin:$PATH"` if needed)
- Node.js 20+ — optional; only for running the dashboard dev server without Docker
- `curl` (optional)

## Run frontend + backend

### Option A — everything in Docker (recommended)

```bash
docker compose -f infrastructure/docker/docker-compose.yml up --build -d
```

or `make up`. This starts Kafka, PostgreSQL, Redis, the event generator (~100 events/s),
the stream processor, analytics-api and the dashboard. When `docker compose ps` shows
everything healthy (about a minute on first build):

| What | URL |
|---|---|
| **Dashboard** | http://localhost:3000 |
| analytics-api | http://localhost:8082 (`/health`, `/openapi.yaml`) |
| stream-processor health | http://localhost:8081/readyz |
| event-generator health | http://localhost:8080/healthz |
| extraction API | http://localhost:8082/v1/extractions (needs an API key; see below) |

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

Without `EXTRACTION_API_KEYS`, the extraction routes return `503`; everything else
works as before. Details: [docs/phase-7.md](docs/phase-7.md).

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

Ten sections, all from analytics-api, all following one time range (15m / 1h / 6h / 24h)
and one auto-refresh cadence (5s–1m or off):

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

## Inspecting the backend directly

```bash
make api        # /health + /metrics/overview
make windows    # closed windows in PostgreSQL
make realtime   # Redis live view via the processor
make status     # processing outcomes
make logs       # follow processor, generator and API logs
```

```bash
curl -s http://127.0.0.1:8082/metrics/consumer-lag
curl -s http://127.0.0.1:8082/metrics/latency
curl -s "http://127.0.0.1:8082/errors?limit=5"
curl -s "http://127.0.0.1:8082/metrics/events?interval=1m&limit=10"
```

## Phase summaries

**Phase 3 — analytics.** Tumbling 1s (`eps_1s`) and 1m (`metrics_1m`), sliding 5m/1m
(`metrics_5m_slide_1m`); event-time watermarks; engine behind `pkg/analytics.Engine`.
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

## Configuration

| Variable | Default |
|---|---|
| `KAFKA_BROKERS` | `localhost:9092` |
| `KAFKA_TOPIC` / `KAFKA_DLQ_TOPIC` | `events` / `events.dlq` |
| `ANALYTICS_ALLOWED_LATENESS_MS` | `30000` |
| `PROCESSOR_MAX_RETRIES` | `3` |
| `REDIS_ENABLED` / `REDIS_ADDR` | `true` / `localhost:6379` |
| `API_HTTP_ADDR` | `:8082` |
| `API_REQUEST_TIMEOUT_MS` | `5000` |
| `API_KAFKA_ENABLED` | `true` |
| `API_LATENCY_MAX_RANGE_MINUTES` | `180` |
| `EXTRACTION_API_KEYS` | empty (extraction returns 503) |
| `EXTRACTION_MAX_ATTEMPTS` / `EXTRACTION_FETCH_TIMEOUT_S` | `3` / `30` |
| `EGRESS_DOMAIN_RPS` / `EGRESS_DOMAIN_BURST` | `5` / `20` |

Full lists: `.env.example`, [docs/phase-4.md](docs/phase-4.md), [docs/phase-5.md](docs/phase-5.md).

## Tests

```bash
make test-unit        # Go unit tests (no Docker)
make test-e2e         # Go integration tests with testcontainers (needs Docker)
make dashboard-test   # dashboard typecheck + Vitest (Node in Docker)
make bench            # analytics engine microbenchmark
make test-extraction-e2e     # Phase 7 full pipeline against local fixture servers (Docker)
make worker-lint worker-test # Python worker: ruff, mypy --strict, pytest (in Docker)
make worker-test-integration # worker DB semantics against real PostgreSQL (Docker)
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

## Known limitations

- No authentication or rate limiting on the metrics routes or the analytics dashboard
  (local/internal use); extraction requires a signed-in session or an API key.
- Extraction 7.1 limitations: see [docs/phase-7.md](docs/phase-7.md#known-limitations-71).
- Totals and charts use closed windows, so they lag ~1–2 minutes; the live tiles come from Redis.
- Consumer-lag history in the dashboard is session-local (the API reports point-in-time lag).
- Latency percentiles read raw rows and are capped at 3 hours per request.
- Open-window state is in-memory (lost on restart); late events past the watermark are dropped.
- Redis real-time state is best-effort (can under-count during outages); single-node/Sentinel only.
- Analytics microbenchmarks are not end-to-end throughput claims.
