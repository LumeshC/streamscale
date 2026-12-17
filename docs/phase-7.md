# Phase 7 — Universal Extraction Engine (milestones 7.1–7.3)

Spec: [docs/specs/phase-7-cursor-spec.md](specs/phase-7-cursor-spec.md). This document
describes what is implemented:
- **7.1:** the pipeline, the security model, and the `html`, `rest_api`, `json`, `xml` and `csv` connectors.
- **7.2:** the `pdf`, `docx`, `xlsx`, `image` (+ optional OCR) and `zip` connectors, the parser sandbox and the archive rules.
- **7.3:** the isolated JavaScript renderer (`extraction-renderer`), the `html_rendered` connector with `render=auto|never|always`, and the `news` and `ecommerce` profiles.

## Architecture

```
client ──Bearer key──▶ analytics-api (Go, :8082)
                         ├─ GET /metrics/* … (read-only pool, unchanged)
                         └─ /v1/extractions/* (separate write pool, extraction tables only)
                               │ 1 tx: job + sources (pending_dispatch) → produce extraction.jobs → queued
                               │ sweeper (leader via advisory lock): re-dispatch, expired leases
                               ▼
Kafka extraction.jobs / extraction.retry ──▶ extraction-worker (Python, group streamscale-extraction-worker)
                                               │ every HTTP request via egress-proxy (no other route out)
                                               ├─▶ object store  s3://streamscale-extraction/extraction/v1/...
                                               ├─▶ PostgreSQL    extraction_* tables
                                               └─▶ extraction.completed / .failed / .processed / .dlq

egress-proxy (Go): forward proxy + CONNECT; validates the IP actually dialed (pkg/netguard),
                   port allowlist, per-domain rate limit (Redis), byte/time caps.
```

| Component | Language | Why |
|---|---|---|
| `/v1/extractions` in **analytics-api** | Go | One API (no duplicate service). Metrics routes keep their read-only pool; extraction uses a separate read-write pool. |
| **egress-proxy** (new) | Go | DNS-rebinding-proof SSRF defense needs a check on the IP actually being connected. `net.Dialer.Control` provides that; Python's HTTP stack and Chromium do not. See [adr-001](extraction/adr-001-egress-proxy.md). |
| **extraction-worker** (new) | Python | Project preference for document processing. All connectors share one framework. |
| **objectstore** | versitygw (S3 API) | Raw bytes and large artifacts. See "Object storage" below. |
| **extraction-renderer** (7.3) | Python + Playwright/Chromium | JavaScript rendering, isolated. See "Renderer isolation" below. |

Shared code:
- `pkg/netguard`: the URL and IP policy.
- `pkg/extraction/contract`: Go types plus the **JSON Schemas**, the single source of truth that both languages validate against.
- `extraction_recompute_job()`: a SQL function both languages call to derive job status.

## Processing flow (per Kafka message)

1. Decode and validate against `job.schema.json`. An invalid message or an unknown `schema_version` goes to `extraction.dlq` and the offset is committed.
2. If `not_before` is in the future, pause that partition, seek back, and resume when due. Other partitions keep flowing.
3. **Claim** with `UPDATE … WHERE attempts = n-1 AND status IN (pending_dispatch, queued, retry_scheduled)` (or an expired lease). This sets the lease. A worker re-claiming its own live lease after an infrastructure error does **not** consume an attempt.
   - If the claim fails and the source already holds this attempt's outcome, the message is a redelivery after a crash: re-publish the outcome with the same deterministic `message_id`s, then commit.
   - Any other failed claim is stale: skip and commit.
4. Check robots.txt, fetch through the proxy (manual redirects, each hop re-validated and, since Phase 13, checked against robots.txt), classify, then extract.
5. Store artifacts under deterministic keys, so retries overwrite rather than duplicate: `extraction/v1/{job}/{source}/attempt-{n}/{raw,result.json,text.txt,structured.json}`.
6. Persist in **one transaction**, guarded by `lease_owner` and `attempts`. If the guard matches no row (`lease_lost`), the transaction rolls back.
7. Produce the outcome messages (acks=all), then commit the offset.

| Outcome | Source status | Messages |
|---|---|---|
| Success | `succeeded` | `completed` + `processed(succeeded)` |
| Transient, attempts left | `retry_scheduled` | `failed(will_retry)` + `retry(attempt+1, not_before)` |
| Permanent (404, robots, blocked, too large…) | `failed` | `failed` + `processed(failed)`. **No DLQ**: a failure of the source is a normal outcome. |
| Transient, attempts exhausted | `failed` | `failed` + `processed(failed)` + `dlq` (original bytes, `dlq.*` headers) |
| Malformed message | none | `dlq` only |

**Worker infrastructure errors** (PostgreSQL, the object store, Kafka) are not charged to the source:
- The worker retries 3 times in process (0.5 / 1 / 2 s).
- If that fails, it does not commit the offset, seeks back, reports `/readyz` 503, and waits 10 s before trying again.

**Delivery is at-least-once.** Consumers of `completed`, `failed` and `processed` deduplicate on `message_id`, which is UUIDv5 of `source_id:attempt:message_type` and identical in Go and Python.

**Sweeper** (in analytics-api; only the replica holding `pg_try_advisory_lock(7420018)` runs it):
- Re-dispatches `pending_dispatch` sources older than 30 s, for example when Kafka was down at submit time.
- Turns expired worker leases into a `worker_lost` transient failure (retry or DLQ). It publishes before committing, so a failed commit means re-publishing the same IDs.

## Renderer isolation (7.3)

`extraction-renderer` runs Chromium headless through Playwright 1.52.0 (the official
image of the same version).

- **Network:** only on `ss-egress`. It can reach egress-proxy, and the worker can reach
  it. Every browser request, including subresources and the page's own `fetch()` calls,
  goes through the proxy. `bypass="<-loopback>"` removes Chromium's implicit proxy
  bypass for localhost. The e2e proves both: the SPA fixture's requests to `127.0.0.1`
  and to an internal hostname were refused by the proxy, and a direct TCP connect from
  the renderer fails.
- **Chromium sandbox on:** Playwright disables it by default, so `chromium_sandbox=True`
  is set and no process has `--no-sandbox`. That requires:
  - Playwright's seccomp profile (`extraction-renderer/seccomp_profile.json`, pinned
    from the v1.52.0 tag). It is Docker's default allow-list plus `clone`/`unshare`/`setns`
    for user namespaces.
  - `CAP_SYS_CHROOT` as the **only** capability in the bounding set, so the sandbox can
    chroot inside its own namespace. The browser runs as `pwuser` with **zero effective
    capabilities** (verified in the e2e).
- **Container:** read-only root with a `/tmp` tmpfs, `no-new-privileges`, 1 GiB memory,
  256 PIDs. No credentials or other networks. No host ports.
- **Browser:** a new context per page. Downloads, service workers and permissions are
  off; HTTPS errors are not ignored. Images, media and fonts are not loaded; dialogs are
  dismissed. The User-Agent is the honest `StreamScaleBot`. The browser is recycled
  every 100 renders, with 2 concurrent renders by default.
- **Limits:** the renderer clamps requested timeouts and HTML sizes to its own limits
  (`RENDER_TIMEOUT_MS`, `RENDER_MAX_HTML_BYTES`).

## Status model

- Source: `pending_dispatch → queued → running → succeeded | failed | retry_scheduled → running …`
- Job (derived by `extraction_recompute_job`, row-locked): `queued`, `running`, `succeeded`, `partially_succeeded`, `failed`.

## Retries

`delay = min(30 s × 4^(attempt−1), 600 s)` ±20% jitter. An origin `Retry-After` overrides this, capped at 600 s. At most `EXTRACTION_MAX_ATTEMPTS` attempts (default 3, max 10). Only `transient` errors retry. Error classes come from `pkg/extraction/contract/schemas/v1/error_codes.json`, which both languages load.

**Content the database cannot hold.** NUL characters, lone surrogates, `NaN` and `Infinity` in a
page are replaced (U+FFFD or `null`) before saving, and the result carries a `content_cleaned`
warning; the stored raw file is unchanged. If PostgreSQL still refuses a result, that source
fails at once with `unstorable_content`. Only real outages are retried without charging an
attempt, so one page cannot block the queue.

## Object storage

The spec named MinIO. **MinIO's images can no longer be pulled anonymously**: Docker Hub reports "repository does not exist" and quay.io returns 401. Compose therefore runs **versitygw** (Apache-2.0, POSIX backend), pinned to `v1.0.13`, which passed bucket, put/get, metadata and head checks.

The Go client is `minio-go` (Apache-2.0, a generic S3 client) and the Python client is `boto3`. Both use only standard S3 calls with path-style addressing, so AWS S3 or any S3-compatible store can replace versitygw by changing `S3_*` settings.

The store is not published on the host. Raw objects are always stored, and served, as `application/octet-stream`.

## Database (migration `0005_extraction.sql`, additive only)

| Table | Key | Notes |
|---|---|---|
| `extraction_jobs` | `job_id` | owner `api_key_id`; unique `(api_key_id, idempotency_key)`; status and counts checked by constraints |
| `extraction_sources` | `source_id` | unique `(job_id, position)` and `(job_id, normalized_url)`; lease columns; sweeper index |
| `extraction_attempts` | `(source_id, attempt)` unique | one row per attempt, with the Kafka coordinates of the message |
| `extraction_results` | `source_id` | latest successful attempt; JSONB `structured_data` inline only if ≤ 256 KiB |
| `extracted_links` | `(source_id, position)` | ≤ 1000 per source; kind checked |

`store.Migrate` now holds `pg_advisory_lock(7420017)` for the whole run, so concurrent starters apply each version once. A test covers this with 8 concurrent migrators running against a database at v4 that already holds data. The processor still owns the schema; analytics-api and the worker never migrate.

## Configuration

Every variable, with its default, is in `.env.example` and in [extraction/kafka.md](extraction/kafka.md) / [extraction/security.md](extraction/security.md). The main ones:

| Variable | Default |
|---|---|
| `EXTRACTION_API_KEYS` | empty: `/v1/extractions` returns 503 |
| `EXTRACTION_MAX_URLS_PER_JOB` / `EXTRACTION_MAX_ATTEMPTS` | `100` / `3` |
| `EXTRACTION_RETRY_BASE_S` / `EXTRACTION_RETRY_MAX_S` | `30` / `600` |
| `EXTRACTION_FETCH_TIMEOUT_S` / `EXTRACTION_MAX_RESPONSE_BYTES` | `30` / `26214400` |
| `EXTRACTION_RESPECT_ROBOTS` | `true` |
| `EGRESS_DOMAIN_RPS` / `EGRESS_DOMAIN_BURST` | `5` / `20` |
| `EGRESS_ALLOW_CIDRS` | empty; **tests only**, logged at ERROR when set |

## Local development

```bash
make extraction-key            # prints a key and the EXTRACTION_API_KEYS line
echo 'EXTRACTION_API_KEYS=local:<hash>' >> .env
make up
curl -s -X POST localhost:8082/v1/extractions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"urls":["https://example.com/"]}'
curl -s localhost:8082/v1/extractions/$JOB_ID -H "Authorization: Bearer $KEY"
make extraction-logs
```

## Tests

| Suite | Command | Covers |
|---|---|---|
| Go unit | `make test-unit` | `netguard` (every range, numeric tricks, IDNA, redaction); contract (Go messages vs. schemas, deterministic IDs, catalog); egress-proxy (loopback blocked by default, exact allowlist, resolved-private, mixed answers, **DNS rebinding**, dial-time recheck, CONNECT, idle tunnels, byte caps, per-domain limits plus Redis fallback, no paths/queries in logs); API (auth, all-errors validation, 413/415, idempotency, Kafka-down → `pending_dispatch`, ownership 404, artifact headers, timeout exemption, sweeper messages valid against the schemas) |
| Python unit (7.3) | `make worker-test` | news profile (JSON-LD `@graph`, boilerplate excluded), ecommerce (JSON-LD, microdata + OpenGraph), generic vs. requested profiles, the `auto` render heuristic, renderer client error mapping, worker render paths (auto renders, never does not, auto falls back to static on failure, always retries) |
| Renderer | `make renderer-lint renderer-test` | request validation and limit clamping, error status mapping, capacity, health |
| Python unit (7.2) | `make worker-test` | pdf (metadata, link annotations, encrypted → `encrypted_document`), docx (headings, tables, hyperlinks; DTD-injected → `archive_unsafe`), xlsx (sheets, types, hyperlinks), image (EXIF with GPS stripped, OCR on/off, pixel bombs), zip (mixed bundle, nested archive listed; zip-slip, absolute, drive, backslash, symlink, encrypted, ratio bomb, entry count, size limits, lying declared sizes); sandbox (normal output, hang killed, memory limit, error and crash propagation without payload) |
| Python unit | `make worker-test` | consumer loop (commit only after success; infrastructure errors → seek back, no commit; delayed retries pause/resume the partition); classification (magic vs. header, extension not decisive), the 5 connectors (XXE, billion laughs, JSON depth bomb, link/row/page caps), fetch (redirect re-validation, loops, gzip bomb, status mapping, egress mapping, no query in logs), robots, the worker flow (success, retry, Retry-After, delay, exhausted → DLQ, permanent → no DLQ, malformed → DLQ, redelivery republish, stale skip, infrastructure error without charging an attempt, lease loss) |
| Python integration | `make worker-test-integration` | `db.py` against real PostgreSQL: claim/re-claim, stale attempts, retry → exhausted, lease loss rolls back, expired leases |
| Go e2e (existing) | `make test-e2e` | Phases 1–6; also applies 0005; concurrent `Migrate` |
| Go e2e (Phase 7) | `make test-extraction-e2e` | real API → Kafka → worker container → egress-proxy → fixture server → PostgreSQL + object store; a 24-URL batch (now including PDF, mislabeled PDF, DOCX, XLSX, JPEG, ZIP; encrypted PDF, zip-slip and DTD-injected DOCX rejected; extracted text and GPS-free EXIF checked through the API) with every outcome; a 30-URL batch; **rendering** (SPA via `auto`, `never`, `always`), news and ecommerce profiles, the browser's loopback and internal requests refused by the proxy, renderer isolation (non-root, CapEff 0, CapBnd = SYS_CHROOT only, no `--no-sandbox`, no direct network); the SSRF suite; DLQ and retry topics; exactly one terminal event per source; the **sweeper** (stuck `pending_dispatch` dispatched; expired lease → `worker_lost` → retry succeeds on attempt 2; exhausted → failed + DLQ); worker network isolation |

## Deviations from the spec (7.1)

| Spec | Implemented | Reason |
|---|---|---|
| MinIO for local object storage | versitygw `v1.0.13` | MinIO images are no longer anonymously pullable (Docker Hub: repository does not exist; quay.io: 401). The code is S3-generic. |
| `aws-sdk-go-v2` in the API | `minio-go` v7.0.84 (Apache-2.0, generic S3 client) | Smaller dependency tree, compatible with Go 1.23. Only standard S3 calls are used. |
| Job status SQL in each service | One SQL function, `extraction_recompute_job()`, in 0005 | One implementation for Go and Python. |
| Python mirror of the error catalog | Both languages load `schemas/v1/error_codes.json` | No mirror to drift. |
| `extruct` for the ecommerce profile | In-house JSON-LD + microdata + OpenGraph parsing (lxml) | extruct pulls in a large dependency tree (rdflib etc.) mostly for RDFa, which the spec does not need. |
| Seccomp profile only | Seccomp profile **plus `cap_add: SYS_CHROOT`** with `cap_drop: ALL` | Chromium's sandbox must chroot inside its user namespace; Docker's profile only allows `chroot` when the container holds that capability. The browser user still has no effective capabilities. |

## Known limitations (7.1)

- Rendering waits for `load` plus up to 2 s of network idle; content that appears later (infinite scroll, user interaction) is not captured.
- News extraction quality depends on trafilatura's heuristics; unusual layouts can miss paragraphs (the full visible-text length is kept in metadata).
- No OCR for scanned PDFs (images only). OCR is off by default (`EXTRACTION_OCR_ENABLED`).
- The sandbox limits memory and CPU (rlimits) but has no syscall filtering; container isolation is the outer boundary.
- `tesseract-ocr` comes from Debian bookworm packages and is not version-pinned.
- API keys only (no users or roles); metrics routes stay unauthenticated (sign-in since 2026-12-15).
- Raw objects are kept indefinitely; retention and deletion come in Phase 10.
- The object store runs as root inside its container (versitygw image default); local development only.
- A worker rebalanced away while holding a live lease leaves the source `running` until the lease expires (300 s). The sweeper then charges one `worker_lost` attempt.
- ~~robots.txt without wildcards~~ Solved on 2026-12-17: `robots_rules.py` follows RFC 9309 (`*` and `$`, the most specific rule decides, groups)
  and replaces Python's `urllib.robotparser`.
- No least-privilege DB roles: all services use one database user (Phase 12).

## Acceptance review (spec Q1–Q30, milestone 7.4)

Run 2026-11-22 on branch `phase-7.1-extraction`. Every row cites a test or a
recorded check.

| # | Criterion | Status | Evidence |
|---|---|---|---|
| Q1 | Stack healthy; dashboard loads; `/health`, `/metrics/*` unchanged; `POST /metrics/events` → 405 | PASS | `make up`: every service healthy; live checks (overview 200, POST 405, dashboard `/api/health` 200); dashboard/ unchanged since `main` |
| Q2 | Existing unit, e2e and dashboard tests pass, none weakened | PASS | `make test-unit` (24 packages, race), `make test-e2e` (processor 80.7 s, API 53.9 s), dashboard 24/24. The OpenAPI sync test became method-aware and kept every GET check |
| Q3 | 0005 applies to v4 with data and to empty DBs; concurrent `Migrate` safe | PASS | `TestPhase7MigrateConcurrentAndUpgrade` (8 concurrent migrators on v4 + data); the live upgrade of the local DB (785k events) |
| Q4 | Single and ≥ 25-URL batches → 202, one source each; invalid batch → 400 with every error, nothing created | PASS | e2e single URL, 24-URL and 30-URL batches; `TestSubmitValidation` |
| Q5 | 401 / 503 without keys / other key → 404 | PASS | `TestAuth`, `TestOwnershipAndNotFound` |
| Q6 | Idempotent replay, 409 on conflict | PASS | `TestIdempotency`; e2e replay |
| Q7 | Kafka down at submit → `pending_dispatch` → swept later | PASS | `TestSubmitWithKafkaDownStaysPending`; e2e sweeper subtest (real SQL) |
| Q8 | OpenAPI documents every extraction operation; sync test; spec valid | PASS | `TestOpenAPIMatchesRouter`; `openapi-spec-validator`: OK |
| Q9 | Jobs flow through Kafka, worker, PostgreSQL + object store, `completed` + `processed` | PASS | e2e (reads the topics) |
| Q10 | Results match `extraction-result/1`; raw + result.json at documented keys; messages < 64 KiB, no content | PASS | worker validates every result; `test_success_flow` checks keys; e2e raw download + hash; size asserted in Go and Python |
| Q11 | Transient → bounded retries → failed + DLQ; permanent → no retry, no DLQ; malformed → DLQ | PASS | e2e `/slow` (3 attempts, 2 retry messages, DLQ), `/status/404` (1 attempt); `test_malformed_messages_go_to_dlq` |
| Q12 | Redelivery: one attempt row per attempt, one result per source, shared `message_id` | PASS | `test_redelivery_republishes_same_message_ids`, DB integration tests, e2e (one distinct terminal event per source) |
| Q13 | Worker infrastructure failures consume no attempt and commit no offset | PASS | `test_infra_error_does_not_consume_attempt`, `test_persistent_infra_error_never_commits_and_seeks_back`, DB re-claim test |
| Q14 | Job status transitions | PASS | e2e (succeeded / partially_succeeded / failed), DB integration |
| Q15 | All 11 connectors + 2 profiles tested with local fixtures | PASS | Python unit suites (157), e2e |
| Q16 | Classification by magic bytes, headers, content; mislabeled and extension-only cases | PASS | `test_classification`, `test_magic_bytes_beat_header_with_warning`, `test_extension_alone_is_not_decisive`, e2e mislabeled PDF |
| Q17 | Archive and parser bombs | PASS | zip rules (8 cases), lying sizes, XXE, billion laughs, JSON depth, pixel bombs, gzip bomb (unit + e2e), sandbox timeout and memory kill |
| Q18 | SPA only via `html_rendered` under `auto`; sandbox without `--no-sandbox`; renderer networks/credentials | PASS | e2e rendering + isolation subtest (CapEff 0, CapBnd = SYS_CHROOT, 0 `--no-sandbox`, no direct path) |
| Q19 | News and ecommerce fields from fixtures | PASS | `test_news_profile`, `test_ecommerce_*`, e2e |
| Q20 | SSRF suite incl. redirect and DNS, targets not reached | PASS | e2e SSRF subtests; proxy `TestHostnameResolvingToPrivateIsBlocked` / `TestDNSRebindingBlocked` assert zero upstream hits; worker redirect tests assert the blocked hop was never requested |
| Q21 | Worker (and renderer) have no route except via the proxy | PASS | e2e direct-connect checks from both containers |
| Q22 | Per-domain rate limit incl. Redis fallback | PASS | `TestRateLimitPerDomain`, `TestRedisLimiterFallsBackWhenRedisDown` |
| Q23 | robots.txt honored; 401/403 final | PASS | robots unit tests, e2e `/private/`, `test_http_status_mapping` |
| Q24 | No keys, Authorization headers, query strings or credentials in logs | PASS | Go (`TestAuth`, proxy log tests) and Python (`test_no_query_strings_in_logs`, worker test) |
| Q25 | Artifact headers (nosniff, attachment, sandbox CSP, octet-stream raw) | PASS | `TestResultAndArtifacts`, e2e raw download |
| Q26 | gofmt, vet, ruff, mypy clean; no secrets in the diff | PASS | 0 gofmt files, 0 vet findings; ruff/mypy strict clean for worker and renderer; `.env` not tracked, key hash absent from the diff |
| Q27 | Docs complete; env defaults match code | PASS | `.env.example` cross-checked against every config loader: 1 wrong default (`S3_ENDPOINT` 9000 → 7070) and 10 undocumented variables found and fixed in 7.4 |
| Q28 | Benchmark numbers only from the recorded run | PASS | [`benchmarks/phase-7-extraction.md`](benchmarks/phase-7-extraction.md) + raw JSON from `make test-extraction-perf` |
| Q29 | Report: files, migrations, commands, verbatim results, limitations | PASS | milestone reports and this document |
| Q30 | Nothing from the exclusions implemented | PASS | no AI/LLM/Kubernetes code; dashboard/ and `pkg/event` unchanged since `main` |

### Found and fixed during 7.4
- `S3_ENDPOINT` defaulted to the MinIO port (9000) in Go and Python; it is now 7070. Compose set it explicitly, which hid the drift.
- Ten settings read by code were missing from `.env.example`.
- A race in the e2e test (not in the product): the worker publishes after its database commit, so the test could read Kafka just before the final DLQ message arrived. The test now waits for the messages, as a real consumer would.

### Open items carried forward (not Phase 7 blockers)
- Horizontal scaling is **not demonstrated**. On the 2-vCPU Colima VM, 3 workers were slower than 1 (18.4 vs 35.4 sources/s). Re-measure on representative hardware (Phase 11/12).
- Metrics routes and the dashboard are unauthenticated (sign-in since 2026-12-15). One DB user for all services; Kafka plaintext (Phase 12). Raw-object retention (Phase 10).
