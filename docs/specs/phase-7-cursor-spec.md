# Phase 7 — Universal Extraction Engine: Cursor implementation specification

Status: **ready for implementation** · Baseline: commit `2e6d4c8` (Phases 1–6 verified 2026-11-22)
Author role: architecture / review. Implementer: Claude Code (originally drafted for Cursor; the protocol applies unchanged).

This document supersedes the short "CURSOR IMPLEMENTATION — STREAMSCALE PHASE 7" prompt.
It keeps every requirement in that prompt and fixes its gaps (section 0). Where this
document and the short prompt disagree, **this document wins**.

---

## 0. Review of the short prompt (why this spec exists)

| # | Problem in the short prompt | Resolution here |
|---|---|---|
| 1 | No authentication. "Prevent unauthorized resource access" is undefined, yet the feature makes the platform fetch any URL a caller gives it. | API keys on every extraction route; jobs scoped to the key that created them (J). |
| 2 | Does not say where submission lives. analytics-api is deliberately read-only (`getOnly`, `default_transaction_read_only=on`). A new API service would violate "no duplicate APIs". | Extend analytics-api with a separate `/v1/extractions` route group and a **separate write pool**. Metrics routes and their read-only pool are untouched (E1). |
| 3 | Step 2 implies fetching, redirect following and content sniffing **at submission time**. That puts an SSRF surface and slow network I/O inside the API request path. | The API only validates syntax and policy. All network access happens in the worker, through the egress proxy (E2). |
| 4 | SSRF controls are listed but not designed. With Python + Playwright, "validate DNS then connect" is vulnerable to DNS rebinding, and Chromium bypasses proxies for loopback by default. | All outbound traffic goes through one Go **egress proxy** that validates the IP at dial time. Worker and renderer sit on Docker networks with no other route out (E3, J). |
| 5 | Six topics are named with no semantics. `completed` vs `processed` is ambiguous, there is no retry delay mechanism, and no DLQ criteria. | Exact contracts, producers, consumers, keys and the retry/DLQ state machine (H). |
| 6 | Five tables are named without granularity (is a job one URL or a batch?), keys or relationships. | Job = one submission (1..100 URLs); source = one URL. Full DDL (G). |
| 7 | "Reuse existing storage infrastructure if available": none exists. | Add MinIO for local S3-compatible storage, using only generic S3 APIs (E5). |
| 8 | Missing parser-level threats: XXE / billion laughs, decompression bombs on HTTP bodies, image pixel bombs, parsers that hang, credentials embedded in URLs, secrets in query strings in logs, stored XSS when serving fetched HTML back. | Section J. |
| 9 | "Do not bypass website access restrictions" is undefined. | robots.txt, honest User-Agent, no cookies or logins, honor 401/403/429/Retry-After (J7). |
| 10 | Migration ownership is undefined. `store.Migrate` has no lock, so concurrent starters race. | Migrations stay in the processor's migration chain, and the migrator gets an advisory lock (G0). |
| 11 | No cross-language test strategy. `make dashboard-test` fails without a TTY. CI runs no lint and no Python. | Section L/M/P plus CI changes. |
| 12 | Too large for one reliable pass (11 connectors, 2 profiles, 3 new runtimes, 6 topics, 5 tables). | Four milestones, each reviewed before the next (C). Phase 7 is approved only when all four pass. |
| 13 | The definition of done is not measurable. | Numbered acceptance criteria (Q). |

---

## Cursor execution protocol (mandatory, every milestone)

1. Inspect the repository before editing: `README.md`, `docs/phase-1.md`…`docs/phase-6.md`, this spec.
2. Read the code you will touch and its tests (file list in F).
3. Write a short milestone plan in your first reply: files to create/modify, migrations, topics.
4. Implement **only the current milestone**.
5. Run formatting and static analysis: `gofmt -l .` (must print nothing), `go vet ./...`, `ruff check`, `ruff format --check`, `mypy`.
6. Run unit tests (Go, Python, dashboard).
7. Run integration tests (`make test-e2e`, `make test-extraction-e2e`).
8. Run regression: everything in step 6–7 plus `make up` and the smoke commands in P.
9. Fix failures your changes caused. Do not modify or skip existing tests to make them pass;
   if an existing test must change, explain why in the report.
10. Update documentation (O).
11. Review the final `git diff` yourself before reporting.
12. Report: changed files, migrations, commands run, **verbatim** test summaries (pass/fail counts),
    and remaining limitations. If a step could not run (e.g. Docker unavailable), say so and
    **do not claim the milestone complete**.

Rules: never invent benchmark numbers; never use mock data where a real backend exists; never
silently swallow errors; no secrets in source control; preserve backward compatibility of every
existing endpoint, topic, table and Make target.

---

## A. Objective

Add a URL/document extraction pipeline to StreamScale: authenticated callers submit 1..100 URLs; independent workers fetch them safely, classify them by headers + file signatures + content, extract normalized content through modular connectors, store raw bytes and large artifacts in S3-compatible storage, persist job/result metadata in PostgreSQL, and emit versioned Kafka events, with bounded retries, idempotency and dead-lettering. The existing event pipeline must keep working unchanged.

## B. Existing functionality to inspect and reuse

| Reuse | Where | How |
|---|---|---|
| JSON structured logging | `pkg/logging` | All new Go services. Python worker emits the same shape: `time`, `level`, `msg`, `service`, extra keys. |
| Health/readiness server | `pkg/health` (`Server`, `WithInfo`, `WithRoutes`) | egress-proxy. Python services implement the same `/healthz` + `/readyz` contract. |
| Env config helpers | `pkg/envcfg` (`String`, `Int`, `CSV`) | All new Go config. |
| Topic creation | `pkg/ktopic.EnsureMany` + `kafka-init` in Compose | Create extraction topics in both places (existing double-safety convention). |
| Error classes | `stream-processor/internal/classify` (`malformed` / `permanent` / `transient`) | Same three class names in the extraction error model (K). Do not import the processor's internal package from other services. Copy the 3 constants into `pkg/extraction/contract`. |
| DLQ header convention | `stream-processor/internal/dlq` (`dlq.reason`, `dlq.failure_class`, `dlq.original_topic`, `dlq.partition`, `dlq.offset`, `dlq.attempts`, `dlq.error`) | `extraction.dlq` uses identical header names plus `dlq.job_id`, `dlq.source_id`. |
| Migrations | `stream-processor/internal/store/migrations` + `store.Migrate` | Add `0005_extraction.sql`; add advisory lock (G0). |
| HTTP envelope, request IDs, access log, panic recovery, cursors | `analytics-api/internal/httpx` | Extraction routes use the same envelope, `X-Request-ID`, `EncodeCursor`/`DecodeCursor`. |
| OpenAPI embed + sync test | `analytics-api/api`, `internal/handler/openapi_test.go` | Extend spec; make the sync test method-aware (I6). |
| Testcontainers e2e harness | `analytics-api/e2e`, `stream-processor/e2e` (`requireDocker`, `applyProcessorMigrations`, Colima handling in Makefile) | Extraction e2e follows the same patterns. |
| Redis (TTL'd keys, `volatile-lru`) | Compose `redis` | Per-domain egress rate limit, per-key submission limit, robots cache. Every key has a TTL. |
| Kafka client | `segmentio/kafka-go` (already in `go.mod`) | analytics-api producer, egress none. Python uses `confluent-kafka`. |

Do **not** modify: event schema (`pkg/event`), the events/analytics/Redis real-time paths, existing API routes' behavior, the dashboard.

## C. Exact scope and milestones

Phase 7 is delivered in four milestones. Each ends with a Cursor report and an architecture review. Do not start the next milestone until the review approves the current one.

| Milestone | Contents | Acceptance subset |
|---|---|---|
| **7.1 Foundation** | Migration 0005 + advisory lock; `pkg/netguard`; `pkg/extraction/contract` + JSON Schemas; egress-proxy; MinIO + bucket init; extraction topics; analytics-api `/v1/extractions` routes, auth, rate limit, dispatcher/sweeper; Python worker skeleton (consume, claim, fetch via proxy, robots, classify, persist, S3, retry/DLQ, outcome events); connectors **html (static), rest_api, json, xml, csv**; full-pipeline e2e; SSRF tests; CI changes. | Q1–Q14, Q20–Q26 |
| **7.2 Documents** | Sandbox runner (subprocess + rlimits); connectors **pdf, docx, xlsx, image (+optional OCR), zip**; fixtures. | Q15–Q17 |
| **7.3 Rendering + profiles** | extraction-renderer (Playwright) service + network isolation; connector **html_rendered**; render `auto` heuristic; profiles **news** and **ecommerce**. | Q18–Q19 |
| **7.4 Hardening + docs** | Performance measurements (N); full docs (O); full regression; limitations list. | Q27–Q30 |

## D. Features

1. **Submission** (single = batch of one; one endpoint, no duplicate API): validate and normalize every URL, reject the whole batch atomically with all field errors, create job + sources, dispatch to Kafka, return `202`.
2. **Idempotent submission** via optional `Idempotency-Key` header.
3. **Status and results**: job status, per-source status, result document, artifact download, list own jobs.
4. **Worker pipeline**: claim → robots → fetch (via proxy, manual redirects) → classify → extract (connector, bounded) → store artifacts → persist → emit events → commit offset.
5. **Classification** by magic bytes, then headers, then content inspection; extension only as last tie-breaker; mismatch produces a warning.
6. **Connectors** (11): `html`, `html_rendered`, `rest_api`, `json`, `xml`, `pdf`, `csv`, `xlsx`, `docx`, `image`, `zip`.
7. **Profiles** (2): `news`, `ecommerce`, plus `generic`; `auto` selects by page markup.
8. **Versioned result schema** `extraction-result/1` and versioned Kafka messages `*/1`.
9. **Bounded retries** with backoff via `extraction.retry`, DLQ on exhaustion or malformed messages.
10. **SSRF-resistant egress** and access-restriction compliance.
11. **Stuck-work recovery**: sweeper re-dispatches `pending_dispatch` sources and expired leases.

## E. Architecture

```
client ──Bearer key──▶ analytics-api (Go, :8082)
                         ├─ existing GET /metrics/*  (read-only pool, unchanged)
                         └─ /v1/extractions/*        (write pool; extraction tables only)
                               │ tx: insert job + sources (pending_dispatch)
                               │ produce extraction.jobs (key=source_id) → mark queued
                               │ sweeper (leader via pg_try_advisory_lock): re-dispatch stuck work
                               ▼
Kafka ── extraction.jobs / extraction.retry ──▶ extraction-worker (Python, N replicas,
                                                 group streamscale-extraction-worker)
   ▲                                               │ all HTTP via egress-proxy (no direct route out)
   │                                               │ render requests ─▶ extraction-renderer (Playwright,
   │                                               │                     egress only via proxy, no creds)
   │                                               ├─▶ MinIO  s3://streamscale-extraction/...
   │                                               ├─▶ PostgreSQL extraction_* tables
   └── extraction.completed / .failed / .processed / .dlq ◀─┘

egress-proxy (Go): HTTP forward + CONNECT proxy; dial-time IP check (netguard), port allowlist,
                   per-registrable-domain rate limit (Redis), byte/time caps. The ONLY component
                   on a network with internet egress among extraction services.
```

### E1. Why extend analytics-api rather than add a service
"Avoid duplicate APIs / unnecessary microservices." The existing read-only invariant is preserved by construction: metrics handlers keep using the existing read-only pool; extraction handlers get a second pool (`API_EXTRACTION_DB_MAX_CONNS`, default 5) used only by `internal/extraction`. The directory/binary name `analytics-api` is kept for compatibility (renaming is a Phase 8 decision).

### E2. Why no network access in the API
Keeps request latency bounded (no fetch in the request path) and confines SSRF exposure to the egress proxy. The API performs syntax/policy validation only (I2). DNS is **not** resolved at submission; the authoritative check is at dial time.

### E3. Why an egress proxy (new Go service)
DNS-rebinding-proof SSRF defense requires checking the IP **that is actually dialed**. Go's `net.Dialer.Control` sees the resolved `ip:port` of every connection attempt; Python `httpx` and Chromium do not expose this. A proxy makes the guarantee language-agnostic, covers every Chromium subresource, and, combined with Docker network isolation, cannot be bypassed by a connector bug.

### E4. Why Python for the worker and renderer
Project preference (Python for document processing). Mature libraries for PDF/DOCX/XLSX/OCR/article extraction, and Playwright. One connector framework in one language. Go owns API, orchestration, and network security.

### E5. Object storage
MinIO in Compose for local dev, pinned to an exact published image tag that is at least two weeks old. Code uses only generic S3 APIs (Go: `aws-sdk-go-v2/service/s3` with custom endpoint + path-style; Python: `boto3`) so AWS S3 can replace it in Phase 12 without code changes. MinIO is a separate server process (AGPL); no MinIO code is linked into StreamScale. Document this.

### E6. Docker networks (Compose)

| Network | `internal` | Members |
|---|---|---|
| `default` (existing) | no | all existing services, minio, egress-proxy, analytics-api |
| `ss-backend` | **yes** | kafka, postgres, redis, minio, extraction-worker |
| `ss-egress` | **yes** | egress-proxy, extraction-worker, extraction-renderer |

extraction-worker and extraction-renderer are **not** on `default`, so their only path to the internet is egress-proxy. The renderer is **only** on `ss-egress` (reachable by worker, reaches only proxy). Kafka must remain reachable as `kafka:9092` from both `default` and `ss-backend` (attach kafka to both). Verify the existing pipeline still works after network changes (Q1).

## F. Services and files

Create (follow existing layout conventions; adjust names only if a conflict exists and explain):

```
pkg/netguard/                     IP/host policy shared by API and proxy
  netguard.go  netguard_test.go   (blocked ranges, IsBlockedAddr, ValidateHost, NormalizeURL)
pkg/extraction/contract/          Go types for Kafka messages + result; constants (classes, codes, statuses)
  contract.go  validate.go  contract_test.go
  schemas/v1/*.schema.json        JSON Schema (draft 2020-12) — SINGLE SOURCE OF TRUTH, also used by Python
  embed.go                        //go:embed schemas/v1/*.json

egress-proxy/                     new Go service (Dockerfile mirrors analytics-api's: alpine, USER nobody)
  main.go  internal/config/  internal/proxy/ (forward.go, connect.go, dialer.go, ratelimit.go, caps.go) + tests

analytics-api/internal/extraction/
  handler.go   (routes, request/response types)    validate.go (body + URL rules)
  repo.go      (write pool, SQL)                    dispatcher.go (Kafka producer + sweeper)
  auth.go      (API keys, per-key rate limit)       artifacts.go (S3 streaming)
  *_test.go
analytics-api/e2e/extraction_test.go               full-pipeline e2e (milestones 7.1–7.3)
analytics-api/e2e/testdata/fixture-server/         tiny Go fixture HTTP server + Dockerfile

extraction-worker/                Python 3.12
  pyproject.toml  requirements.txt (exact pins)  requirements-dev.txt  Dockerfile
  src/streamscale_extraction/
    __main__.py config.py logging.py health.py errors.py
    kafka_io.py      (consumer/producer, pause/seek for delayed retry)
    db.py            (psycopg 3; claim, persist, job status)
    storage.py       (boto3)
    fetch.py         (httpx via proxy, manual redirects, caps)
    robots.py  classify.py  sandbox.py  result.py  worker.py
    connectors/ base.py registry.py html.py html_rendered.py rest_api.py json_doc.py
                xml_doc.py pdf.py csv_doc.py xlsx.py docx.py image.py zip_archive.py
    profiles/   generic.py news.py ecommerce.py
  tests/unit/ tests/integration/
extraction-renderer/              Python 3.12 + Playwright (separate image)
  pyproject.toml requirements.txt Dockerfile seccomp_profile.json
  src/streamscale_renderer/ __main__.py server.py browser.py config.py
  tests/
testdata/extraction/              shared fixtures (HTML, JSON, XML, CSV, PDF, DOCX, XLSX, PNG, ZIP)
  README.md (how each fixture was generated)  scripts/gen_fixtures.py
docs/phase-7.md  docs/extraction/{connectors.md,kafka.md,schema.md,security.md,adr-001-egress-proxy.md}
```

Modify:

```
stream-processor/internal/store/migrate.go        advisory lock
stream-processor/internal/store/migrations/0005_extraction.sql   (new file)
analytics-api/main.go                             wire extraction (behind config), write pool, S3, producer
analytics-api/internal/config/config.go          new settings
analytics-api/internal/handler/router.go         mount /v1/extractions routes (method-aware), keep getOnly for existing
analytics-api/internal/handler/openapi_test.go   method-aware sync
analytics-api/internal/httpx/                     new error codes; per-route timeout override
analytics-api/api/openapi.yaml                    extraction paths + bearer securityScheme
infrastructure/docker/docker-compose.yml          minio, minio-init, egress-proxy, worker, renderer, networks, topics
.env.example  Makefile  .github/workflows/test.yml  README.md
```

## G. Database changes

### G0. Migrator lock (modify `store.Migrate`)
Acquire `pg_advisory_lock(7_420_017)` (constant, documented) on one dedicated connection (`pool.Acquire`) before reading `schema_migrations`; release with `pg_advisory_unlock` in a `defer`. Apply each migration on that same connection. Unit/integration test: two concurrent `Migrate` calls against one database both return `nil` and `schema_migrations` contains each version once.

Schema ownership is unchanged: stream-processor applies migrations; analytics-api and Python services never migrate. Compose: worker `depends_on: stream-processor: service_healthy` (as analytics-api already does).

### G1. `0005_extraction.sql` (additive only; no changes to existing tables)

```sql
CREATE TABLE IF NOT EXISTS extraction_jobs (
    job_id            UUID PRIMARY KEY,
    api_key_id        TEXT NOT NULL,
    idempotency_key   TEXT,
    request_hash      TEXT NOT NULL,              -- sha256 of canonical request body
    status            TEXT NOT NULL,
    profile           TEXT NOT NULL,
    render_mode       TEXT NOT NULL,
    options           JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_count      INT  NOT NULL,
    succeeded_count   INT  NOT NULL DEFAULT 0,
    failed_count      INT  NOT NULL DEFAULT 0,
    request_id        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ,
    CONSTRAINT extraction_jobs_status_check CHECK (status IN
        ('queued','running','succeeded','partially_succeeded','failed')),
    CONSTRAINT extraction_jobs_profile_check CHECK (profile IN ('auto','generic','news','ecommerce')),
    CONSTRAINT extraction_jobs_render_check  CHECK (render_mode IN ('auto','never','always')),
    CONSTRAINT extraction_jobs_counts_check  CHECK (source_count BETWEEN 1 AND 1000
        AND succeeded_count >= 0 AND failed_count >= 0
        AND succeeded_count + failed_count <= source_count)
);
CREATE UNIQUE INDEX IF NOT EXISTS extraction_jobs_idem_uidx
    ON extraction_jobs (api_key_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS extraction_jobs_owner_recent_idx
    ON extraction_jobs (api_key_id, created_at DESC, job_id DESC);

CREATE TABLE IF NOT EXISTS extraction_sources (
    source_id         UUID PRIMARY KEY,
    job_id            UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    position          INT  NOT NULL,
    submitted_url     TEXT NOT NULL,
    normalized_url    TEXT NOT NULL,
    status            TEXT NOT NULL,
    attempts          INT  NOT NULL DEFAULT 0,
    max_attempts      INT  NOT NULL,
    source_type       TEXT,
    content_type      TEXT,
    final_url         TEXT,
    last_error_code   TEXT,
    last_error_class  TEXT,
    last_error_message TEXT,
    lease_owner       TEXT,
    lease_expires_at  TIMESTAMPTZ,
    next_attempt_at   TIMESTAMPTZ,
    dispatched_at     TIMESTAMPTZ,
    completed_at      TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT extraction_sources_pos_uq UNIQUE (job_id, position),
    CONSTRAINT extraction_sources_url_uq UNIQUE (job_id, normalized_url),
    CONSTRAINT extraction_sources_status_check CHECK (status IN
        ('pending_dispatch','queued','running','retry_scheduled','succeeded','failed')),
    CONSTRAINT extraction_sources_attempts_check CHECK (attempts >= 0 AND attempts <= max_attempts
        AND max_attempts BETWEEN 1 AND 10),
    CONSTRAINT extraction_sources_error_class_check CHECK (last_error_class IS NULL OR
        last_error_class IN ('malformed','permanent','transient')),
    CONSTRAINT extraction_sources_url_len CHECK (char_length(submitted_url) <= 2048)
);
CREATE INDEX IF NOT EXISTS extraction_sources_job_idx ON extraction_sources (job_id, position);
-- sweeper: stuck dispatch and expired leases
CREATE INDEX IF NOT EXISTS extraction_sources_sweep_idx
    ON extraction_sources (status, updated_at) WHERE status IN ('pending_dispatch','running');

CREATE TABLE IF NOT EXISTS extraction_attempts (
    id                BIGSERIAL PRIMARY KEY,
    source_id         UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    attempt           INT  NOT NULL,
    worker_id         TEXT NOT NULL,
    outcome           TEXT NOT NULL,
    error_code        TEXT,
    error_class       TEXT,
    error_message     TEXT,                       -- sanitized, <= 1024 chars
    http_status       INT,
    bytes_fetched     BIGINT,
    fetch_ms          INT,
    extract_ms        INT,
    kafka_topic       TEXT NOT NULL,
    kafka_partition   INT  NOT NULL,
    kafka_offset      BIGINT NOT NULL,
    started_at        TIMESTAMPTZ NOT NULL,
    finished_at       TIMESTAMPTZ NOT NULL,
    CONSTRAINT extraction_attempts_uq UNIQUE (source_id, attempt),
    CONSTRAINT extraction_attempts_outcome_check CHECK (outcome IN ('succeeded','failed')),
    CONSTRAINT extraction_attempts_msg_len CHECK (error_message IS NULL OR char_length(error_message) <= 1024)
);
CREATE INDEX IF NOT EXISTS extraction_attempts_failed_recent_idx
    ON extraction_attempts (finished_at DESC, id DESC) WHERE outcome = 'failed';

CREATE TABLE IF NOT EXISTS extraction_results (
    source_id          UUID PRIMARY KEY REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    job_id             UUID NOT NULL REFERENCES extraction_jobs(job_id) ON DELETE CASCADE,
    attempt            INT  NOT NULL,
    schema_version     TEXT NOT NULL,             -- 'extraction-result/1'
    status             TEXT NOT NULL,             -- succeeded | partial
    source_type        TEXT NOT NULL,
    content_type       TEXT NOT NULL,
    profile            TEXT NOT NULL,
    title              TEXT,
    text_excerpt       TEXT,                      -- first 4096 chars
    text_length        BIGINT NOT NULL DEFAULT 0,
    structured_data    JSONB,                     -- inline only if <= 256 KiB, else NULL + object key
    metadata           JSONB NOT NULL DEFAULT '{}'::jsonb,
    warnings           JSONB NOT NULL DEFAULT '[]'::jsonb,
    link_count         INT  NOT NULL DEFAULT 0,
    content_hash       TEXT NOT NULL,             -- 'sha256:<64 hex>'
    bytes_fetched      BIGINT NOT NULL,
    raw_object_key     TEXT NOT NULL,
    result_object_key  TEXT NOT NULL,
    text_object_key    TEXT,
    structured_object_key TEXT,
    connector_name     TEXT NOT NULL,
    connector_version  TEXT NOT NULL,
    extracted_at       TIMESTAMPTZ NOT NULL,
    CONSTRAINT extraction_results_status_check CHECK (status IN ('succeeded','partial')),
    CONSTRAINT extraction_results_hash_fmt CHECK (content_hash ~ '^sha256:[0-9a-f]{64}$'),
    CONSTRAINT extraction_results_excerpt_len CHECK (text_excerpt IS NULL OR char_length(text_excerpt) <= 4096)
);
CREATE INDEX IF NOT EXISTS extraction_results_job_idx  ON extraction_results (job_id);
CREATE INDEX IF NOT EXISTS extraction_results_hash_idx ON extraction_results (content_hash);

CREATE TABLE IF NOT EXISTS extracted_links (
    id          BIGSERIAL PRIMARY KEY,
    source_id   UUID NOT NULL REFERENCES extraction_sources(source_id) ON DELETE CASCADE,
    position    INT  NOT NULL,
    url         TEXT NOT NULL,
    anchor_text TEXT,
    rel         TEXT,
    kind        TEXT NOT NULL,
    CONSTRAINT extracted_links_uq UNIQUE (source_id, position),
    CONSTRAINT extracted_links_kind_check CHECK (kind IN
        ('anchor','canonical','alternate','next','prev','image','document','api_next')),
    CONSTRAINT extracted_links_url_len CHECK (char_length(url) <= 2048),
    CONSTRAINT extracted_links_text_len CHECK (anchor_text IS NULL OR char_length(anchor_text) <= 500)
);
CREATE INDEX IF NOT EXISTS extracted_links_source_idx ON extracted_links (source_id, position);
```

Status semantics:

- Source: `pending_dispatch → queued → running → succeeded | failed | retry_scheduled → running …`
- Job (stored, recomputed in the same transaction that makes a source terminal, after
  `SELECT … FOR UPDATE` on the job row): `queued` (no source has started), `running` (≥1 started, not all terminal),
  `succeeded` (all succeeded), `failed` (all failed), `partially_succeeded` (all terminal, mixed).
  `completed_at` set when all terminal.

## H. Kafka topics and event contracts

### H1. Topics (create in `kafka-init` **and** `ktopic.EnsureMany` in analytics-api startup when extraction is enabled)

| Topic | Partitions | Key | Producer | Consumer(s) in Phase 7 | Meaning |
|---|---|---|---|---|---|
| `extraction.jobs` | 6 | `source_id` | analytics-api | worker (group `streamscale-extraction-worker`) | One message per source to extract. |
| `extraction.retry` | 6 | `source_id` | worker | worker (same group) | Delayed re-attempt; processed no earlier than `not_before`. |
| `extraction.completed` | 3 | `source_id` | worker | none (tests; Phase 11 observability) | One per **successful attempt**. |
| `extraction.failed` | 3 | `source_id` | worker | none (tests; Phase 11) | One per **failed attempt** (incl. `will_retry`). |
| `extraction.processed` | 3 | `source_id` | worker | none yet (stable contract for Phase 9) | Exactly one logical **terminal** event per source (`succeeded`/`failed`). |
| `extraction.dlq` | 3 | original key | worker | ops | Messages that could not be processed: malformed/unknown version, or transient failures that exhausted attempts. Permanent source errors (404, robots, unsupported type) are **normal failures, not DLQ**. |

Producers: `acks=all`, idempotent producer (`enable.idempotence=true` in confluent-kafka; `RequiredAcks: kafka.RequireAll` in kafka-go). Messages carry **references, never content**: every message must be < 64 KiB (asserted in tests).

The existing `streamscale-processor` group and `events`/`events.dlq` topics are untouched. analytics-api's consumer-lag endpoint stays on the `events` topic.

### H2. Common envelope (every extraction message)

```json
{
  "schema_version": 1,
  "message_type": "extraction.job",          // see table below
  "message_id": "uuid",                       // deterministic, see H4
  "produced_at": "RFC3339 UTC",
  "job_id": "uuid",
  "source_id": "uuid",
  "attempt": 1,
  "request_id": "string|null"
}
```
Headers on every message: `schema_version`, `message_type`, `request_id` (if any).

| Topic | `message_type` | Additional fields |
|---|---|---|
| jobs | `extraction.job` | `url`, `normalized_url`, `profile`, `render_mode`, `options {ocr: bool}`, `max_attempts`, `submitted_at`, `api_key_id` |
| retry | `extraction.job` | same as jobs, plus `not_before` (RFC3339), `previous_error {code, class}` |
| completed | `extraction.attempt_succeeded` | `result_ref` (`s3://bucket/key` of result.json), `content_hash`, `source_type`, `content_type`, `connector_name`, `connector_version`, `bytes_fetched`, `warning_count`, `final_url` |
| failed | `extraction.attempt_failed` | `error {code, class, message, retryable}`, `will_retry`, `next_attempt_at` (nullable), `http_status` (nullable) |
| processed | `extraction.source_processed` | `final_status` (`succeeded`/`failed`), `result_ref` (nullable), `error` (nullable), `attempts`, `job_status` |
| dlq | (original bytes, unchanged) | headers: existing `dlq.*` set + `dlq.job_id`, `dlq.source_id` (when parseable) |

JSON Schemas for each live in `pkg/extraction/contract/schemas/v1/` (`job.schema.json`, `attempt_succeeded…`, `attempt_failed…`, `source_processed…`, `result.schema.json`). Go and Python tests validate every produced message/result against them. A consumer receiving `schema_version` ≠ 1 sends the message to DLQ with reason `unsupported_schema_version`.

### H3. Worker processing algorithm (exact order)

For each message from `extraction.jobs` or `extraction.retry`:

1. **Decode + validate** against schema. Invalid or unknown version: produce to `extraction.dlq` (reason `malformed_message` / `unsupported_schema_version`), commit, continue.
2. **Delay**: if `not_before` > now, `pause` that partition, `seek` back to this offset, schedule `resume` at `not_before`, continue polling (never sleep the whole consumer).
3. **Claim** (tx):
   ```sql
   UPDATE extraction_sources
      SET status='running', attempts=attempts+1, lease_owner=$worker,
          lease_expires_at=now()+$lease, updated_at=now()
    WHERE source_id=$1 AND attempts=$attempt-1
      AND (status IN ('pending_dispatch','queued','retry_scheduled')
           OR (status='running' AND lease_expires_at < now()))
   RETURNING attempts;
   ```
   Also set the job to `running` if it was `queued`.
   0 rows: read the row.
   - If it is terminal or `retry_scheduled` with `attempts == $attempt`, this is a **redelivery after a crash** between persist and produce: re-publish that attempt's outcome messages from the persisted rows (same deterministic `message_id`s), then commit.
   - Otherwise (stale/duplicate message, or a live lease held by another worker): log at INFO `skip_stale_message`, commit.
4. **robots.txt** check (J7).
5. **Fetch** via proxy (J2), manual redirects with per-hop revalidation, byte cap, total deadline.
6. **Classify** (D5, section "Classification").
7. **Extract** with the selected connector in the sandbox (J5) within `EXTRACTION_PARSE_TIMEOUT_S`.
8. **Store** artifacts in S3 under deterministic keys (overwrites are idempotent):
   `extraction/v1/{job_id}/{source_id}/attempt-{n}/raw`, `…/result.json`, `…/text.txt`, `…/structured.json`.
   Raw objects are stored with `Content-Type: application/octet-stream` and the detected type in object metadata.
9. **Persist** (one tx, guarded by `lease_owner=$worker AND attempts=$n`; if the guard updates 0 rows, roll back, log WARN `lease_lost`, commit offset):
   - success: insert attempt; upsert result (`ON CONFLICT (source_id) DO UPDATE … WHERE excluded.attempt >= extraction_results.attempt`); replace links for the source; source → `succeeded`; recompute job.
   - failure (transient, attempts left): insert attempt; source → `retry_scheduled`, `next_attempt_at`.
   - failure (permanent, or transient with attempts exhausted): insert attempt; source → `failed`; recompute job.
10. **Produce** (flush, acks=all):
    - success: `completed` + `processed(succeeded)`
    - retry: `failed(will_retry=true)` + `retry(attempt+1, not_before)`
    - permanent: `failed(will_retry=false)` + `processed(failed)`
    - exhausted transient: `failed(will_retry=false)` + `processed(failed)` + `dlq` (copy of the job message)
11. **Commit** the offset (synchronous).

**Infrastructure errors** in the worker's own dependencies (PostgreSQL, S3, Kafka produce) are not the source's fault and must not consume attempts. Retry in-process 3× (0.5 s, 1 s, 2 s, ±20% jitter). If it still fails: do **not** commit, seek back to the offset, mark `/readyz` not ready, wait 10 s, retry. Log WARN per failure with the dependency name. This mirrors Phase 2's "DLQ publish failure → offset not committed".

Delivery is at-least-once. Consumers of `completed`/`failed`/`processed` must deduplicate on `message_id`. Document this.

### H4. Deterministic message IDs
`message_id = UUIDv5(namespace=<fixed UUID constant in contract>, name="{source_id}:{attempt}:{message_type}")`. Job messages from the API use `"{source_id}:{attempt}:extraction.job"` with attempt 1, so re-dispatch by the sweeper produces the same ID.

### H5. Retry policy
`EXTRACTION_MAX_ATTEMPTS` (default 3, max 10). Delay = `min(base × 4^(attempt−1), max)` with ±20% jitter; base 30 s, max 600 s. If the origin sent `Retry-After` (429/503), use it, capped at max. Only `transient` errors retry.

### H6. Sweeper (in analytics-api, `dispatcher.go`)
Every `EXTRACTION_SWEEP_INTERVAL_S` (default 15), only when `pg_try_advisory_lock(7_420_018)` succeeds (one leader across replicas, lock released after each sweep):
- `pending_dispatch` older than 30 s: produce job message, set `queued`, `dispatched_at`.
- `running` with `lease_expires_at < now()`: treat as a failed attempt with code `worker_lost` (transient). Record the attempt and apply the retry policy exactly as H3 step 9/10 (the API produces the `failed`/`retry`/`processed`/`dlq` messages).
Use `FOR UPDATE SKIP LOCKED`, batches of 100.

## I. API contracts (analytics-api, all under `/v1/extractions`)

### I1. Authentication and authorization
- `Authorization: Bearer <key>` required on every extraction route. Keys are configured as `EXTRACTION_API_KEYS="<key_id>:<sha256_hex>,…"`. Compare `sha256(presented)` with `crypto/subtle.ConstantTimeCompare`.
- Missing/invalid → `401 unauthorized`, `WWW-Authenticate: Bearer`.
- No keys configured → extraction routes return `503 unavailable` ("extraction is not configured"). Existing routes are unaffected (fail closed, backward compatible).
- Every job is owned by `api_key_id`. Reading another key's job/source/artifact returns `404 not_found` (no enumeration).
- Per-key submission limit: `EXTRACTION_SUBMIT_RATE_PER_MIN` (default 60) via Redis fixed window `ss:api:rl:key:{key_id}:{unix_minute}` (TTL 120 s). Exceeded → `429 rate_limited` + `Retry-After`. If Redis is unavailable, allow and log WARN once per minute (do not block submissions on an optional dependency).
- `make extraction-key` prints a new random key (32 bytes, base64url) and the `key_id:sha256` line to put in `.env`. Plaintext keys are never stored or logged; logs carry `api_key_id` only.

### I2. URL validation rules (shared in `pkg/netguard`, also used by the worker's equivalent Python rules for redirect hops)
Reject (field error `urls[i]`, reason text; never echo the URL value, which may contain credentials):
- length > 2048; unparseable; scheme not `http`/`https`; missing host; any userinfo (`user:pass@`).
- port not in `EXTRACTION_ALLOWED_PORTS` (default `80,443`).
- host is an IP literal in a blocked range (J1), including IPv4-mapped IPv6. Hosts that look numeric but are not canonical dotted-quad (`0x7f.1`, `2130706433`, `017700000001`) are rejected.
- host `localhost`, ending in `.localhost`, `.local`, `.internal`, `.home.arpa`, or single-label hostnames (e.g. `postgres`, `kafka`).
- Normalization: lowercase scheme/host, IDNA to ASCII (`golang.org/x/net/idna`, Lookup profile), remove default port, remove fragment, resolve dot-segments; path and query preserved byte-for-byte otherwise.
- Duplicate normalized URLs within a batch → field error "duplicate of urls[j]".
- The whole batch is rejected if any URL is invalid; all errors are returned at once (existing `details[]` convention).

### I3. Endpoints

**`POST /v1/extractions`**: `Content-Type: application/json` (else `415 unsupported_media_type`). Body ≤ 256 KiB (else `413 payload_too_large`). `json.Decoder.DisallowUnknownFields` (unknown field → `400 invalid_parameter`).
```json
{
  "urls": ["https://example.com/a"],                  // required, 1..EXTRACTION_MAX_URLS_PER_JOB (100)
  "profile": "auto",                                   // auto|generic|news|ecommerce
  "render": "auto",                                    // auto|never|always
  "options": {"ocr": false}                            // optional
}
```
Optional header `Idempotency-Key` (1–128 chars `[A-Za-z0-9._:-]`):
- same key + same canonical request hash → `200` with the original job body and header `Idempotent-Replayed: true`;
- same key + different body → `409 idempotency_conflict`.

`202 Accepted`, `Location: /v1/extractions/{job_id}`:
```json
{
  "job_id": "uuid", "status": "queued", "created_at": "...", "source_count": 1,
  "sources": [{"source_id": "uuid", "position": 0, "url": "...", "normalized_url": "...", "status": "queued"}]
}
```
If Kafka produce fails after the DB commit, still return `202` with sources in `pending_dispatch` (the sweeper dispatches them) and log WARN. If the DB is down → `503 unavailable`.

**`GET /v1/extractions?limit=&cursor=`**: own jobs, newest first; keyset on `(created_at, job_id)`; `limit` 1–100, default 20; existing `page.next_cursor` convention.

**`GET /v1/extractions/{job_id}`**: job + all sources: `status`, `attempts`, `max_attempts`, `source_type`, `content_type`, `final_url`, `last_error {code, class, message}`, `result_available`.

**`GET /v1/extractions/{job_id}/sources/{source_id}/result`**: the `extraction-result/1` document (section "Result schema") assembled from PostgreSQL. `extracted_text` is included only when `text_length ≤ 65536`; otherwise `null` with `"text_truncated": true`. `artifacts` lists `{name, size_bytes, href}` for `raw`, `result`, `text`, `structured` (when present). `404` if no result yet.

**`GET /v1/extractions/{job_id}/sources/{source_id}/artifacts/{name}`**: `name ∈ {raw,result,text,structured}`. Streams from S3. Headers always: `Content-Type: application/octet-stream` for `raw` (never the origin's type, to prevent stored XSS), `application/json` for `result`/`structured`, `text/plain; charset=utf-8` for `text`; `Content-Disposition: attachment`; `X-Content-Type-Options: nosniff`; `Content-Security-Policy: sandbox`. This route gets its own deadline `API_ARTIFACT_TIMEOUT_MS` (default 60000). Implement by exempting it from the global `withTimeout` deadline via a predicate and using `http.ResponseController.SetWriteDeadline` in the handler, because the server `WriteTimeout` is request-timeout + 5 s.

All extraction routes use the existing envelope, request ID, access log and recovery middleware. Existing routes keep `getOnly` behavior and responses byte-for-byte; `POST /metrics/events` must still return 405.

### I4. New error codes (`httpx`)
`unauthorized` (401), `payload_too_large` (413), `unsupported_media_type` (415), `idempotency_conflict` (409), `rate_limited` (429). Reuse `invalid_parameter`, `not_found`, `unavailable`, `internal`, `timeout`.

### I5. Result schema `extraction-result/1` (stored as `result.json`; API returns the same shape)
```json
{
  "schema_version": "extraction-result/1",
  "job_id": "uuid", "source_id": "uuid", "attempt": 1,
  "source_url": "submitted URL", "final_url": "after redirects",
  "redirect_chain": [{"url": "...", "status": 301}],
  "source_type": "html|html_rendered|rest_api|json|xml|pdf|csv|xlsx|docx|image|zip",
  "content_type": "detected MIME", "declared_content_type": "header value or null",
  "status": "succeeded|partial|failed",
  "profile": "generic|news|ecommerce",
  "title": "string|null",
  "extracted_text": "string|null",
  "text_length": 0, "text_truncated": false,
  "structured_data": {} ,
  "metadata": {"http_status": 200, "headers": {"content-type": "...", "content-length": "...",
               "last-modified": "...", "etag": "...", "content-language": "..."},
               "language": "en", "...connector-specific": "..."},
  "discovered_links": [{"url": "...", "text": "...", "rel": "...", "kind": "anchor"}],
  "content_hash": "sha256:<hex of raw bytes after content-decoding>",
  "bytes_fetched": 0,
  "extraction_timestamp": "RFC3339 UTC",
  "connector_name": "html", "connector_version": "1.0.0",
  "warnings": [{"code": "content_type_mismatch", "message": "..."}],
  "error": null,
  "timings": {"fetch_ms": 0, "extract_ms": 0}
}
```
Rules: response headers are allowlisted (only the five above; never `set-cookie`, `authorization`, etc.). `discovered_links` ≤ 1000, absolute http(s) only, deduplicated, **never followed** (no crawling in Phase 7). `status: partial` when the connector hit a cap (pages, rows, entries) and returned what it could; a warning names the cap.

### I6. OpenAPI
Add all extraction paths with request/response schemas, the `bearerAuth` security scheme applied to `/v1/extractions*` only, and all error responses. Make `TestOpenAPIMatchesRouter` method-aware: route list becomes `(method, path)` pairs; existing GET paths keep their current checks (one GET operation, `operationId`, `200`); extraction operations must declare `operationId` and their success code (`200`/`202`). Keep validating with `openapi-spec-validator`.

## Classification (worker `classify.py`)

Order of evidence (first conclusive wins):
1. **Magic bytes** of the first 8 KiB: `%PDF-` → pdf; `PK\x03\x04` → zip container, then inspect the central directory (without extracting): `word/document.xml` → docx, `xl/workbook.xml` → xlsx, else zip; PNG/JPEG/GIF/WEBP/TIFF signatures → image.
2. **Declared `Content-Type`** (parameters stripped): `text/html`, `application/xhtml+xml` → html; `application/json`, `+json` → json/rest_api; `application/xml`, `text/xml`, `+xml` → xml; `text/csv` → csv.
3. **Content inspection** of decoded text: leading `<!doctype html`/`<html` → html; `<?xml` or root element → xml; strict JSON parse of the first bytes (full parse in the connector) → json; `csv.Sniffer` with ≥2 columns and consistent field counts over the first 50 lines → csv.
4. **Extension** of the final URL path or `Content-Disposition` filename: tie-breaker only.

If magic bytes contradict the declared type, magic bytes win and a `content_type_mismatch` warning is added. Undetermined → permanent `unsupported_content_type`.

`json` vs `rest_api`: `rest_api` when the response is JSON **and** (a `Link: <…>; rel="next"` header is present **or** the top-level object has an array field plus a next-page URL field named `next`, `next_url`, or `links.next`); otherwise `json`.

`html` vs `html_rendered` (render mode `auto`): render when static extraction yields < 200 characters of visible text **and** the HTML has ≥ 1 `<script src>` and a root-mount pattern (`<div id="root|app|__next"></div>` empty, or `<noscript>` mentioning JavaScript). `render=always` always renders HTML; `render=never` never does.

## Connectors

### Common interface (`connectors/base.py`)
```python
class Connector(Protocol):
    name: str                     # stable, e.g. "pdf"
    version: str                  # semver; bump minor on output additions, major on breaking changes
    source_types: frozenset[str]
    def supports(self, c: Classification) -> bool: ...
    def extract(self, payload: FetchedPayload, ctx: ExtractContext) -> ConnectorOutput: ...
```
- `ExtractContext` carries `deadline` (monotonic), `limits`, `profile`, `options`, `logger`, `cancel_event`.
- `ConnectorOutput`: `title`, `text`, `structured_data`, `metadata`, `links`, `warnings`, `partial: bool`.
- Connectors raise `ExtractionError(code, error_class, message, retryable)` only, never bare exceptions. The registry wraps unexpected exceptions as `permanent/connector_crash` with the exception type name only (no payload content in messages).
- Connectors are pure: no network access (the rendered-HTML connector calls the renderer through an injected client), no DB, no S3.
- The registry selects the connector by `source_type`; exactly one connector per type; a registry test asserts this.

| Connector | Library (pin exact versions; MIT/BSD/Apache/LGPL only; **no AGPL e.g. PyMuPDF**) | Output |
|---|---|---|
| `html` | `lxml` (html parser, `no_network=True`), `charset-normalizer` | title (`<title>`, `og:title`), visible text (scripts/styles/nav removed), meta (description, canonical, language, OpenGraph), JSON-LD blocks in `structured_data.jsonld`, links (`a[href]`, `link rel=canonical/alternate/next/prev`). Applies profile. |
| `html_rendered` | renderer service → then `html` connector on returned DOM | same as html + `metadata.rendered=true`, `metadata.render_ms`. |
| `rest_api` | stdlib `json` | `structured_data.pages[]` (≤ `EXTRACTION_API_MAX_PAGES`, default 5, **same origin only**, each next page fetched through the same fetch layer and checks), `structured_data.schema_summary` (top-level keys, types, record counts). Next links recorded as `api_next`. No custom request headers or credentials. |
| `json` | stdlib `json` (max depth 64, enforced by a pre-scan) | `structured_data.document` (inline if ≤ 256 KiB else object), `schema_summary`, text = none. |
| `xml` | `defusedxml.lxml`/`defusedxml.ElementTree` (no DTD, no entities, no external access) | root, namespaces, `structured_data.document` (element→dict, attributes `@name`), text content; RSS/Atom detected → `structured_data.feed.items[]` (title, link, published) and links. |
| `pdf` | `pypdf` | text per page (≤ 500 pages), title/author/subject/creation date from info dict, `page_count`, URI annotation links, `metadata.encrypted` (encrypted without empty password → permanent `encrypted_document`). |
| `csv` | stdlib `csv` + `charset-normalizer` | dialect, header detection, `columns[]` with inferred types (int/float/bool/date/string), `row_count`, first 1000 rows inline, full rows as JSONL in `structured.json` object. ≤ 1,000,000 rows. |
| `xlsx` | `openpyxl` (`read_only=True`, `data_only=True`) | per sheet: name, dimensions, header row, first 1000 rows, row count; hyperlinks; ≤ 1,000,000 cells total. Formulas not evaluated. Macros never executed. |
| `docx` | `python-docx` | text by paragraph (headings marked), tables as arrays, core properties (title, author, created, modified), hyperlinks. |
| `image` | `Pillow` (`Image.MAX_IMAGE_PIXELS = 50_000_000`), optional `pytesseract` | format, dimensions, mode, EXIF subset (no GPS: strip `GPSInfo`), OCR text only when `options.ocr=true` and `EXTRACTION_OCR_ENABLED=true`; else warning `ocr_disabled`. |
| `zip` | stdlib `zipfile` with checks in J6 | `entries[]` (name, size, compressed size, detected type), per-entry results for supported non-archive types (depth 1), using the matching connector on in-memory bytes. Nested archives are listed, not extracted (warning). |

### Profiles (applied by `html`/`html_rendered`)
- `auto`: `news` if JSON-LD `@type` ∈ {NewsArticle, Article, BlogPosting, ReportageNewsArticle} or `og:type=article`; `ecommerce` if JSON-LD `@type` = Product (or microdata `itemtype` schema.org/Product, or `og:type=product`); else `generic`.
- `news`: main-content extraction via `trafilatura` (verify the license is permissive at the pinned version; if not, implement with lxml readability heuristics and document it). `structured_data.article = {headline, author[], published_at, modified_at, section, publisher, language}` from JSON-LD first, meta tags second.
- `ecommerce`: `extruct` (JSON-LD, microdata, OpenGraph) → `structured_data.product = {name, sku, gtin, mpn, brand, description, images[], offers[{price, currency, availability, url, seller}], aggregate_rating {value, count}}`. Only what the public page serves in markup: no hidden API calls, no cart/login, no pagination crawling, no price-scraping loops.

## J. Security requirements

### J1. Blocked destinations (`pkg/netguard`; proxy enforces at dial time; API at validation for IP literals)
IPv4: `0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.0.2.0/24, 192.88.99.0/24, 192.168.0.0/16, 198.18.0.0/15, 198.51.100.0/24, 203.0.113.0/24, 224.0.0.0/4, 240.0.0.0/4, 255.255.255.255/32`.
IPv6: `::/128, ::1/128, ::ffff:0:0/96` (check the embedded v4 via `netip.Addr.Unmap`), `64:ff9b::/96` and `64:ff9b:1::/48` (check embedded v4), `100::/64`, `2001::/23` (IETF protocol assignments, including Teredo `2001::/32`; all blocked), `2001:db8::/32`, `2002::/16` (6to4; blocked outright), `fc00::/7, fe80::/10, fec0::/10, ff00::/8`.
`EGRESS_ALLOW_CIDRS` (default empty) is a **test-only** exception list of exact prefixes; when non-empty the proxy logs ERROR-level `egress allowlist active` at startup and every 5 minutes. Compose must not set it.

### J2. Egress proxy behavior
- Listens `:3128` on `ss-egress` only (no host port). Health on `:8083` (`pkg/health`).
- Supports absolute-form HTTP requests (`http://` only) and `CONNECT host:443` (HTTPS tunnels; TLS is end-to-end, never terminated). Rejects other methods/schemes with `400`.
- Dialer: `net.Dialer{Timeout: EGRESS_CONNECT_TIMEOUT_MS (5000), Control: guard}` where `guard` parses the dialed `ip:port` and rejects blocked IPs and non-allowed ports. This applies to every connection, including each redirect hop (a new request through the proxy) and each Chromium subresource. Resolve with the system resolver; do not cache DNS beyond the OS. `http.Transport{Proxy: nil}`; ignore `HTTP_PROXY` env.
- Rejection responses (status code + header `X-StreamScale-Egress-Error` + small JSON body):
  `403 blocked_destination`, `429 egress_rate_limited` (+ `Retry-After`), `502 upstream_connect_failed` (incl. NXDOMAIN), `504 upstream_timeout`, `400 bad_proxy_request`.
- Caps: HTTP request total `EGRESS_REQUEST_TIMEOUT_MS` 30000; tunnel max lifetime 120 s, idle 15 s; bytes per request/tunnel `EGRESS_MAX_BYTES` 52428800 (50 MiB, above the worker's 25 MiB cap so the worker reports `response_too_large` precisely); max concurrent connections 256.
- Per-registrable-domain rate limit (`golang.org/x/net/publicsuffix` eTLD+1): token bucket `EGRESS_DOMAIN_RPS` 5, burst `EGRESS_DOMAIN_BURST` 20, Redis Lua script on key `ss:ext:rl:{domain}` (TTL 60 s); if Redis is unavailable, fall back to an in-process limiter with the same parameters and log WARN on transition.
- Strips hop-by-hop headers and `Proxy-Authorization`; adds no `X-Forwarded-For`/`Via`.
- Logs per connection: method, host, port, resolved IP, decision, status, bytes, duration. Never paths, query strings, or headers.

### J3. Worker fetch layer
- `httpx.Client(proxy=EGRESS_PROXY_URL, trust_env=False, follow_redirects=False, http2=False)`; new client per job; no cookie persistence; never sends `Authorization`/`Cookie`.
- Headers: `User-Agent: StreamScaleBot/1.0 (+{EXTRACTION_BOT_INFO_URL})`, `Accept: */*`, `Accept-Encoding: gzip, deflate`.
- Manual redirects ≤ `EXTRACTION_MAX_REDIRECTS` (5): every `Location` is resolved against the current URL and re-validated with the I2 rules (scheme, userinfo, port, host forms) before following. Chain recorded. Loop → permanent `redirect_loop`; too many → permanent `too_many_redirects`.
- Timeouts: connect 5 s, read 15 s, total per fetch `EXTRACTION_FETCH_TIMEOUT_S` (30 s, enforced by a deadline across redirects).
- Size: stream with `iter_bytes`; abort when **decoded** bytes exceed `EXTRACTION_MAX_RESPONSE_BYTES` (26214400) → permanent `response_too_large`. This also defeats gzip bombs. Reject early if `Content-Length` exceeds the cap.
- HTTP status mapping: 2xx ok; 401/403 → permanent `access_denied` (no retry, no workaround); 404/410 → permanent `not_found`; 408/425/429/500/502/503/504 → transient (`http_<code>`), honoring `Retry-After`; other 4xx → permanent `http_<code>`; other 5xx → transient.
- Proxy error mapping: by status/header from J2 (`blocked_destination` permanent; others transient).

### J4. Logging/secrets
- URLs in logs: `scheme://host/path` with query replaced by `?<redacted>` when present. Never log request/response headers, bodies, API keys, S3 secrets, DB URLs with passwords (log host/db only).
- `last_error_message` and attempt `error_message` are sanitized (no URL query strings, ≤ 1024 chars).
- Unit tests assert redaction (Go and Python).

### J5. Parser isolation (sandbox)
Each connector `extract` runs in a child process (`multiprocessing` spawn context) with `resource.setrlimit(RLIMIT_AS, EXTRACTION_PARSE_MEMORY_MB=1024 MiB)`, `RLIMIT_CPU` = parse timeout + 5 s, and wall-clock timeout `EXTRACTION_PARSE_TIMEOUT_S` (60). On timeout: terminate, then kill after 2 s; the error is permanent `parse_timeout`. On memory error / non-zero exit: permanent `parse_resource_limit`. Input bytes are passed in; outputs are size-checked before acceptance.

### J6. Archives (zip and OOXML containers)
Before extracting anything: entries ≤ `EXTRACTION_ZIP_MAX_ENTRIES` (1000); total declared uncompressed ≤ 100 MiB; per entry ≤ 25 MiB; per-entry ratio ≤ 100:1; reject names that are absolute, contain `..` segments, backslashes, drive letters, or NUL; reject symlink entries (external attributes); reject encrypted entries. Read entries with a counting reader that enforces the actual (not declared) sizes. Never write archive entries to disk under their own names. For docx/xlsx, also reject any XML part containing `<!DOCTYPE` or `<!ENTITY` before parsing. Violations → permanent `archive_unsafe` with the rule name.

### J7. Access restrictions ("do not bypass")
- robots.txt: fetch `{scheme}://{host}/robots.txt` via the same fetch layer (5 s, 512 KiB cap), cache in Redis `ss:ext:robots:{scheme}:{host}` TTL 3600 s (in-process LRU fallback). 2xx → evaluate for UA token `StreamScaleBot`; 4xx → allowed; 5xx/timeout → transient `robots_unavailable`. Disallowed → permanent `robots_disallowed`. `EXTRACTION_RESPECT_ROBOTS` default `true`; when `false` the worker logs WARN at startup.
- No login, cookies, CAPTCHA solving, paywall circumvention, User-Agent spoofing or header forging. 401/403 are final.

### J8. Renderer isolation (milestone 7.3)
- Separate image based on the official Playwright Python image, pinned to an exact version identical to the `playwright` pin in `requirements.txt`. Runs as `pwuser`, `read_only: true` root FS + `tmpfs: /tmp`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true, seccomp=./seccomp_profile.json]` (Playwright's documented profile, which enables the Chromium sandbox for non-root users), `mem_limit` 1g, `pids_limit` 256. Do **not** pass `--no-sandbox`. If the sandbox cannot start in the local Docker runtime, stop and report; do not disable it silently.
- Network: only `ss-egress`. No DB/S3/Kafka credentials in its environment.
- Chromium launched with `--proxy-server=http://egress-proxy:3128` and `--proxy-bypass-list=<-loopback>` (removes Chromium's implicit loopback bypass).
- Internal HTTP API `POST /render` `{url, timeout_ms, max_html_bytes}` → `{final_url, status, title, html, redirect_chain, render_ms, blocked_requests}`; ≤ 2 concurrent pages; new browser context per request with `accept_downloads=False`, `service_workers="block"`, `java_script_enabled=True`, no permissions, `ignore_https_errors=False`; abort requests for `image`, `media`, `font` resource types; dismiss dialogs; navigation `wait_until="load"` then up to 2 s network-idle; recycle the browser every 100 renders. The worker validates the URL (I2) and robots before calling the renderer.
- Errors: navigation timeout → transient `render_timeout`; crash → transient `render_failed`; HTML over cap → permanent `response_too_large`.

### J9. Storage and DB
- Bucket private; no anonymous policy; credentials via env. Compose uses dev-only credentials with a `# dev only` comment, the same convention as the existing PostgreSQL credentials.
- The API's artifact route is the only public path to stored bytes (auth + ownership checked).
- Least-privilege DB roles are **out of scope** (Phase 12). Document as a limitation.

## K. Error handling

Error catalog (`pkg/extraction/contract` constants; Python mirror in `errors.py`; a test checks both lists are identical by reading the Go file or a shared `error_codes.json` in `schemas/v1/`, which is preferred):

| Code | Class | Retry |
|---|---|---|
| `malformed_message`, `unsupported_schema_version` | malformed | DLQ |
| `invalid_url`, `blocked_destination`, `redirect_loop`, `too_many_redirects`, `robots_disallowed`, `access_denied`, `not_found`, `http_4xx` (`http_<code>`), `response_too_large`, `unsupported_content_type`, `parse_error`, `parse_timeout`, `parse_resource_limit`, `archive_unsafe`, `encrypted_document`, `connector_crash` | permanent | no |
| `upstream_connect_failed`, `upstream_timeout`, `egress_rate_limited`, `fetch_timeout`, `http_5xx`/`http_408`/`http_425`/`http_429`, `robots_unavailable`, `render_timeout`, `render_failed`, `worker_lost` | transient | yes, bounded |

Infrastructure errors (DB, S3, Kafka) follow H3 "Infrastructure errors" and never appear as source errors. No error is swallowed: each path ends in a persisted attempt row, a DLQ message, or a not-committed offset with a WARN log.

**analytics-api startup must not regress.** Today the API starts without Kafka (Kafka is optional). Extraction keeps that property: topic ensure runs in a background goroutine (non-fatal, logged); missing S3 or Kafka never stops the API from serving existing routes; extraction submissions still succeed into `pending_dispatch` while Kafka is down; artifact downloads return `503 unavailable` while S3 is down.

### K2. Configuration reference (defaults; all must appear in `.env.example` and docs)

| Variable | Service | Default |
|---|---|---|
| `API_EXTRACTION_ENABLED` | api | `true` (routes mounted; still 503 without keys) |
| `EXTRACTION_API_KEYS` | api | empty → extraction returns 503 |
| `API_EXTRACTION_DB_MAX_CONNS` | api | `5` |
| `EXTRACTION_SUBMIT_RATE_PER_MIN` | api | `60` |
| `EXTRACTION_MAX_URLS_PER_JOB` | api | `100` |
| `EXTRACTION_MAX_URL_LENGTH` | api, worker | `2048` |
| `EXTRACTION_ALLOWED_PORTS` | api, worker, proxy | `80,443` |
| `EXTRACTION_MAX_ATTEMPTS` | api, worker | `3` (max 10) |
| `EXTRACTION_RETRY_BASE_S` / `EXTRACTION_RETRY_MAX_S` | api, worker | `30` / `600` |
| `EXTRACTION_SWEEP_INTERVAL_S` / `EXTRACTION_LEASE_S` | api, worker | `15` / `300` |
| `API_ARTIFACT_TIMEOUT_MS` | api | `60000` |
| `S3_ENDPOINT` / `S3_REGION` / `S3_BUCKET` / `S3_ACCESS_KEY_ID` / `S3_SECRET_ACCESS_KEY` / `S3_FORCE_PATH_STYLE` | api, worker | `http://minio:9000` / `us-east-1` / `streamscale-extraction` / dev values in Compose only / — / `true` |
| `EXTRACTION_TOPIC_JOBS` … `_DLQ` (6 vars) | api, worker | topic names in H1 |
| `EXTRACTION_JOBS_PARTITIONS` / `EXTRACTION_EVENTS_PARTITIONS` | api | `6` / `3` |
| `EXTRACTION_CONSUMER_GROUP` | worker | `streamscale-extraction-worker` |
| `EGRESS_PROXY_URL` | worker, renderer | `http://egress-proxy:3128` |
| `RENDERER_URL` | worker | `http://extraction-renderer:8085` |
| `EXTRACTION_FETCH_TIMEOUT_S` / `EXTRACTION_MAX_REDIRECTS` | worker | `30` / `5` |
| `EXTRACTION_MAX_RESPONSE_BYTES` | worker | `26214400` |
| `EXTRACTION_PARSE_TIMEOUT_S` / `EXTRACTION_PARSE_MEMORY_MB` | worker | `60` / `1024` |
| `EXTRACTION_ZIP_MAX_ENTRIES` | worker | `1000` |
| `EXTRACTION_API_MAX_PAGES` | worker | `5` |
| `EXTRACTION_OCR_ENABLED` | worker | `false` |
| `EXTRACTION_RESPECT_ROBOTS` | worker | `true` |
| `EXTRACTION_BOT_INFO_URL` | worker | project repository URL |
| `EGRESS_LISTEN_ADDR` / `EGRESS_HEALTH_ADDR` | proxy | `:3128` / `:8083` |
| `EGRESS_CONNECT_TIMEOUT_MS` / `EGRESS_REQUEST_TIMEOUT_MS` | proxy | `5000` / `30000` |
| `EGRESS_MAX_BYTES` | proxy | `52428800` |
| `EGRESS_DOMAIN_RPS` / `EGRESS_DOMAIN_BURST` | proxy | `5` / `20` |
| `EGRESS_ALLOW_CIDRS` | proxy | empty (**tests only**) |
| `RENDER_TIMEOUT_MS` / `RENDER_MAX_HTML_BYTES` / `RENDER_MAX_CONCURRENCY` | renderer | `30000` / `10485760` / `2` |
| `WORKER_HEALTH_ADDR` | worker | `:8084` |

## L. Unit tests (no Docker)

Go:
- `pkg/netguard`: every blocked range incl. boundaries; IPv4-mapped/NAT64/6to4 embedded addresses; numeric host tricks; IDNA normalization; userinfo rejection; port rules; dot-segment normalization; duplicate detection.
- `pkg/extraction/contract`: every Go message type marshals to JSON that validates against its schema; deterministic `message_id`; size < 64 KiB.
- `egress-proxy`: using `httptest` servers on 127.0.0.1 with the allowlist **off** → `403 blocked_destination`; with a /32 allowlist → passes; CONNECT to disallowed port → 403; DNS rebinding simulation (custom resolver returning public then private address; the dial guard rejects the private dial); byte cap cut-off; tunnel idle timeout; rate limiter (in-process and Redis-unavailable fallback); no path/query in logs (capture logger).
- analytics-api `internal/extraction`: auth (missing, wrong, valid, constant-time path); ownership 404; body validation (all errors at once, unknown fields, 413, 415); idempotency replay and conflict; 202 with Kafka down (`pending_dispatch`); sweeper leader lock and re-dispatch; artifact headers (`nosniff`, octet-stream for raw, attachment); per-route timeout override; redaction of URLs in logs.
- Method-aware OpenAPI sync test.
- `store.Migrate` concurrency (as integration test, G0).

Python (`pytest tests/unit`), fixtures from `testdata/extraction/`:
- classifier: magic vs header conflicts (PDF served as `text/html`, HTML served as `application/octet-stream`, docx/xlsx/zip discrimination, JSON vs rest_api, CSV sniffing, unknown → `unsupported_content_type`); extension never decisive alone.
- each connector: happy path, caps → `partial` + warning, malformed input → `parse_error`; XML billion-laughs and XXE fixtures rejected; JSON depth bomb; image pixel bomb; zip: traversal, absolute path, symlink, ratio bomb (generated at test time), entry count, encrypted, nested archive listed not extracted; OOXML with DOCTYPE rejected; PDF encrypted.
- profiles: news and ecommerce fixtures produce the specified `structured_data` fields; `auto` selection.
- fetch layer with `respx`/mock transport: manual redirect revalidation (redirect to `http://127.0.0.1/`, to `http://user:pw@host/`, to `ftp://`, to port 22 → permanent errors), loop detection, decoded-size cap with a gzip bomb, `Retry-After` handling, status mapping, query redaction in logs.
- robots parser/caching; retry delay computation; error catalog parity with `error_codes.json`; sandbox timeout and memory-limit kill.
- result builder output validates against `result.schema.json`.

Renderer (`pytest`): request validation, concurrency limit, context options (unit-level with Playwright mocked at the boundary; real browser covered in e2e).

## M. Integration tests (Docker; testcontainers; no external websites)

Python `pytest -m integration` (testcontainers-python: PostgreSQL with migrations applied by reading `stream-processor/internal/store/migrations/*.sql` in order, Kafka, MinIO):
- claim/persist/produce sequence for success, retry, permanent, exhausted→DLQ, malformed→DLQ; the fetch layer is injected with a fake **only** in these persistence/Kafka-semantics tests.
- crash simulation: kill after persist and before produce → redelivery re-publishes the same `message_id`s; exactly one `processed` per source after dedup on `message_id`.
- duplicate job messages → one attempt row; stale attempt numbers skipped.
- infra error: stop MinIO mid-run → offset not committed, no attempt consumed, recovers after restart.
- delayed retry via pause/seek: other partitions keep flowing.

Go full-pipeline e2e `analytics-api/e2e/extraction_test.go` (`TestExtraction*`; run by `make test-extraction-e2e`; excluded from `make test-e2e` with `-skip 'TestExtraction'` to keep the existing suite's runtime):
- Starts PostgreSQL, Kafka, Redis, MinIO, egress-proxy, extraction-worker (and renderer in 7.3) from repo Dockerfiles, plus the fixture server, on a test network. `EGRESS_ALLOW_CIDRS` = the fixture server's /32 only.
- Fixture server routes: static fixtures for every type; `/redirect?to=` (302); `/redirect-chain/{n}`; `/loop`; `/slow` (sleeps past timeout); `/huge` (streams 30 MiB); `/gzip-bomb`; `/status/{code}` with `Retry-After`; `/robots.txt` disallowing `/private/`; `/spa` (content only after JS) for 7.3; `/mislabeled.pdf` (PDF bytes, `text/html` header); `/api/items?page=n` with `Link: rel=next`.
- Cases: single URL success (HTML) end-to-end through API → Kafka → worker → PG + MinIO → result endpoint; 25-URL batch mixing all milestone connectors, with every source terminal and the job `partially_succeeded` when it includes failures; idempotency replay; timeout → transient → retries → exhausted → `failed` + DLQ message present; 404 → permanent, no DLQ; robots disallow; mislabeled PDF classified as pdf with warning.
- **SSRF suite**: submit (or redirect from the fixture server to) `http://127.0.0.1:…`, `http://169.254.169.254/latest/meta-data/`, the PostgreSQL container IP, `http://[::1]/`, `http://0x7f000001/`, a hostname that resolves to a private IP (test DNS entry via `extra_hosts` on the **egress-proxy** container, since the proxy does the resolution), and a redirect hop to each. Build the e2e networks with the same isolation as Compose (internal networks via testcontainers-go `network.WithInternal()`). Expect API `400` for literal cases and `blocked_destination` (permanent) for resolved/redirected cases; assert no request reached the target (target containers log nothing).
- Network isolation: from inside the worker container, a direct TCP connect to the fixture server (bypassing the proxy) fails.
- Regression inside the same run: existing `events` pipeline unaffected (`processing_status` counts keep increasing when the generator runs).
- `store.Migrate` concurrent run (G0).

Existing suites must still pass unchanged: `make test-unit`, `make test-e2e`, dashboard tests.

## N. Performance tests (milestone 7.4; report measured numbers only)

- `go test -bench` for `netguard` validation and the proxy dial guard.
- E2E measurement script (`scripts/measure_extraction.sh` or Go test with `-run Perf`, opt-in): submit a 100-URL batch of fixture HTML pages to the local stack with 1 and with 3 worker replicas; record API p50/p95 submission latency, time until the job is terminal, and per-source p50/p95 fetch and extract times from `extraction_attempts`. Record machine, commit, and settings in `docs/benchmarks/phase-7-extraction.md`. State that these are local-fixture numbers, not internet throughput. No numbers may appear in docs unless produced by this script in that run.

## O. Documentation

- `README.md`: architecture diagram updated, phase table row 7, run instructions (API key setup, sample `curl` for submit/status/result), new ports, new Make targets, configuration table additions, known limitations.
- `docs/phase-7.md`: architecture, decisions (E1–E6), flow (H3), state machines, retries/DLQ, idempotency and delivery semantics, failure behavior table, tests.
- `docs/extraction/connectors.md`: classification rules, each connector's output, caps, and profiles.
- `docs/extraction/kafka.md`: topics, keys, partitions, envelopes, dedup guidance.
- `docs/extraction/schema.md`: `extraction-result/1`, versioning policy (additive = same version; breaking = `/2` with parallel support).
- `docs/extraction/security.md`: SSRF model, blocked ranges, proxy, network isolation, archive rules, robots, logging redaction, residual risks.
- `docs/extraction/adr-001-egress-proxy.md`: decision record.
- Migration doc section: 0005 tables, constraints, indexes, the G0 advisory lock.
- OpenAPI updated (I6). `.env.example` includes every new variable with defaults and no real secrets.

## P. Commands

Toolchain: Go via `export PATH="$HOME/sdk/go/bin:$PATH"` if needed; Docker via Colima (`colima start`). Python 3.12 locally or in Docker.

```bash
gofmt -l .                     # must print nothing
go vet ./...
make test-unit
make test-e2e                  # existing suites (now with -skip TestExtraction)
make test-extraction-e2e       # new: go test ./analytics-api/e2e -run TestExtraction -count=1 -timeout 30m
make worker-lint               # new: ruff check + ruff format --check + mypy (in Docker if no local Python)
make worker-test               # new: pytest tests/unit (in Docker)
make worker-test-integration   # new: pytest -m integration (Docker)
make dashboard-test            # fix: drop `-it` from docker run so it works without a TTY
make extraction-key            # new: print a key and its EXTRACTION_API_KEYS entry
make up && make api            # stack + existing smoke
```

Smoke against the running stack (after setting `EXTRACTION_API_KEYS` in `.env` and `make up`):
```bash
curl -s -X POST localhost:8082/v1/extractions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"urls":["https://example.com/"]}'
curl -s localhost:8082/v1/extractions/$JOB -H "Authorization: Bearer $KEY"
```
(Manual smoke may use public sites; automated tests may not.)

CI (`.github/workflows/test.yml`): add a `gofmt`/`go vet` step; add a `python` job (setup-python 3.12, install worker + renderer dev requirements without browsers, ruff, mypy, `pytest tests/unit`). E2E stays local (documented), unless it runs reliably in CI within 30 minutes.

## Q. Acceptance criteria (all mandatory; each needs evidence in the report)

Regression and compatibility
1. `make up` brings every existing and new service to healthy; the dashboard loads; `/health` and `/metrics/*` responses are unchanged in shape; `POST /metrics/events` returns 405.
2. `make test-unit`, `make test-e2e`, and dashboard tests pass with no existing test removed or weakened.
3. Migration 0005 applies to a database already at version 4 with existing data, and to an empty database; concurrent `Migrate` is safe (G0 test).

Submission and API
4. Single-URL and batch (≥25 URLs) submissions return 202 with one source per URL; invalid batches return 400 with every field error and create nothing.
5. Auth: 401 without/invalid key; 503 when no keys are configured; another key's job is 404.
6. Idempotency replay returns the same job; a conflicting body returns 409.
7. Kafka down at submit → 202 `pending_dispatch` → dispatched by the sweeper after recovery (test).
8. OpenAPI documents every extraction operation; the method-aware sync test passes; the spec validates.

Pipeline
9. Jobs flow `extraction.jobs` → worker → PG + MinIO → `completed` + `processed`, verified by e2e reading the topics.
10. Results conform to `extraction-result/1` (schema-validated) and raw bytes plus result.json exist in MinIO at the documented keys; Kafka messages contain no content and are < 64 KiB.
11. Transient failures retry with backoff via `extraction.retry` up to `max_attempts`, then `failed` + DLQ; permanent failures produce no retry and no DLQ; malformed messages go to DLQ.
12. Redelivery/crash cases yield exactly one attempt row per attempt, one result per source, and duplicate outcome messages share `message_id`.
13. Worker infra failures do not consume attempts and do not commit offsets.
14. Job status transitions match G1 in all e2e cases.

Connectors
15. Each of the 11 connectors and 2 profiles has passing unit tests with local fixtures (7.1: html, rest_api, json, xml, csv; 7.2: pdf, docx, xlsx, image, zip; 7.3: html_rendered, news, ecommerce).
16. Classification uses magic bytes, headers, and content; the mislabeled-PDF and extension-only cases pass.
17. Archive and parser bomb tests pass (zip traversal/ratio/symlink/entries, XXE, billion laughs, JSON depth, pixel bomb, gzip bomb, parse timeout).
18. The SPA fixture is extracted only via `html_rendered` under `render=auto`; the renderer runs sandboxed without `--no-sandbox` and has no credentials or networks beyond `ss-egress`.
19. News and ecommerce profiles populate the documented `structured_data` fields from fixtures.

Security
20. The full SSRF suite in M passes, including redirect and DNS-resolution cases, with proof that targets received no request.
21. The worker cannot reach the internet or the fixture server except via the proxy (isolation test).
22. Per-domain rate limiting is enforced (test), including fallback when Redis is down.
23. robots.txt disallow is honored; 401/403 are final.
24. Logs contain no API keys, Authorization headers, URL query strings, or credentials (tests in Go and Python).
25. Artifact downloads carry `nosniff`, `attachment`, sandbox CSP, and octet-stream for raw.
26. `gofmt`, `go vet`, `ruff`, `mypy` are clean; no secrets in the diff (`.env` not committed).

Completion
27. Documentation in O is complete and matches the code (env defaults match `config` code).
28. Performance numbers in `docs/benchmarks/phase-7-extraction.md` come from the recorded script run.
29. The final report lists changed files, migrations, commands, verbatim test summaries, and limitations.
30. No item in R was implemented.

## R. Explicit exclusions

AI summarization, LLM or NLP enrichment (Phase 9) · dashboard/UI changes of any kind (Phase 8) · renaming analytics-api · general user accounts, OAuth, RBAC (Phase 8; Phase 7 has API keys only) · crawling or following discovered links · authenticated sources, custom request headers, cookies, or API credentials for targets · scheduled or recurring extraction · cancel endpoint, retention, deletion, and lifecycle policies (Phase 10) · Prometheus, tracing, or dashboards for extraction (Phase 11) · Kubernetes, autoscaling, cloud deployment, least-privilege DB roles, Kafka TLS/SASL (Phase 12) · a new analytics engine · changes to the `events` schema or the event pipeline · duplicate Kafka/PostgreSQL/Redis infrastructure · any automated test that depends on external websites.
