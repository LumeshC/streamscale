# Phase 10 — Extraction Reliability and Data Lifecycle: specification

Status: **approved decisions; implementation milestone by milestone** · Base: branch
`phase-8-dashboard-integration` (`1b4ddcb`)
Implementer: Claude Code, milestone by milestone (10.1 → 10.2 → 10.3), each reviewed before the next.
Phase 7 connectors and Phase 8 APIs are extended, not rewritten; existing responses keep their shape.

## 0. Decisions (user-approved 2026-11-24)

| # | Decision | Consequence |
|---|---|---|
| D1 | **Reuse recent results for 1 hour.** A submission whose document (owner + canonical URL + profile + configuration version) was extracted successfully in the last hour reuses that version without fetching. `refresh: true` always fetches. | `EXTRACTION_FRESHNESS_S` (default 3600; 0 = always fetch). After the window the page is fetched again; unchanged normalized content creates no new version and no new stored copy. |
| D2 | **Keep until deleted by default.** | Retention settings exist for raw files, old versions and whole results (all default 0 = keep); the cleanup job enforces them once set. Nothing is removed without a configured policy or an explicit delete. |
| D3 | **User deletion: admin CLI and self-service.** | `make delete-user EMAIL=…` and `DELETE /v1/me` (password re-entered, typed confirmation), plus a dashboard button. Removes the user's jobs, results, versions, files, AI outputs, keys and sessions. |

Defaults (not user decisions; recorded for review):
- **Versions are per owner.** Two users extracting the same URL get separate histories and
  separate stored copies, so one user's deletion never affects another's data.
- **Content-addressed storage per owner.** Raw files and text artifacts are stored once per
  `(owner, content hash)` under `extraction/v1/objects/…` with reference rows; a reused or
  unchanged version adds a reference, not a copy. Job deletion removes references; the
  cleanup job deletes objects whose last reference is gone (after a grace period, so an
  in-flight worker is never surprised).
- **Diffs are computed by the worker** when a new version is stored, against the previous
  version's stored text (first 256 KiB), structured data, metadata and links.

## 1. Identity and idempotency

- **Canonical URL**: Phase 7 normalization (scheme/host case, default ports, IDN, dot
  segments) plus: tracking parameters removed (`utm_*`, `fbclid`, `gclid`, `dclid`, `msclkid`,
  `mc_cid`, `mc_eid`, `_ga`, `igshid`, `ref_src`), remaining query parameters sorted, and the
  fragment dropped. The submitted URL is still the one fetched; the canonical URL is identity.
- **Document key** = SHA-256 of `{owner, canonical_url, profile, render, ocr, config_version}`.
  `config_version` (`EXTRACTION_CONFIG_VERSION`, starts at `extraction-config/1`) is bumped when
  connector behaviour changes enough to invalidate old results.
- **Request idempotency (Phase 7) is unchanged**: `Idempotency-Key` replays return the same job.
- **Concurrent duplicates**: two submissions of the same document while one is still being
  extracted produce one fetch: the second source waits for (joins) the in-flight one instead of
  fetching again (`extraction_sources.joined_source_id`), unless `refresh: true`.

## 2. Content hashing

- `raw_hash` (Phase 7 `content_hash`, bytes as fetched) is kept.
- **`normalized_hash`** = SHA-256 over a canonical JSON of: title; extracted text with
  whitespace collapsed and volatile tokens masked (ISO and common date-times, clock times,
  relative times such as "5 minutes ago"); structured data with fetch-time values removed
  (for example `@timestamp`, `crawled_at`, cache-busting tokens; content dates such as
  `dateModified` are kept, because a changed modification date is a real change); links
  canonicalized (tracking parameters removed) and sorted; selected
  metadata (language, author, canonical URL; not HTTP dates, ETags, cookies or request IDs).
  The normalizer has its own version (`normalizer/1`), stored with each version.
- Unchanged `normalized_hash` ⇒ no new version, no new stored copy; the latest version's
  `last_checked_at` and `checks` are updated.

## 3. Versions and change detection

- `extraction_documents(document_id, owner, document_key, canonical_url, profile, render, ocr,
  config_version, latest_version, created_at, last_checked_at)`.
- `extraction_versions(document_id, version, source_id, normalized_hash, raw_hash,
  extracted_at, connector_name, connector_version, config_version, normalizer_version,
  change_kind (first|changed), change_summary jsonb, checks, last_checked_at)`.
- **Change summary** (stored, compact): text paragraphs added/removed/changed and a similarity
  ratio; metadata keys added/removed/changed; structured-data JSON paths added/removed/changed;
  links added/removed; title changed. Changes that disappear after volatile masking are not
  changes.
- **Compare API**: `GET /v1/documents/{id}/versions`, `GET /v1/documents/{id}/versions/{v}`,
  `GET /v1/documents/{id}/compare?from=&to=` (paragraph-level diff, capped at 200 hunks).
- Every source view gains `document_id`, `version`, `reused`, `change_kind`.

## 4. Job reliability (gaps over Phase 7)

Already present and kept: bounded retries with exponential backoff and jitter, error
classes, `extraction.dlq`, leases, the sweeper (lost workers, stuck dispatch).

New:
- **DLQ processing**: a DLQ consumer records every `extraction.dlq` / `intelligence.dlq`
  message in `dead_letters` (topic, partition, offset, reason, error, job/source IDs, payload
  ≤ 64 KiB); admin API and CLI to list, **replay** (re-queue the source with a fresh attempt
  budget, idempotent) or **discard** them; counts by reason on `/v1/admin/dead-letters`.
- **Stale detection**: the sweeper also finds jobs whose non-terminal status has not changed
  for `EXTRACTION_STALE_JOB_S` (default 3600) and sources stuck in `queued` without a Kafka
  delivery; it re-dispatches what can be safely re-dispatched (idempotent message IDs),
  recomputes job status, and records a `stale_recovered` event; anything it cannot fix is
  surfaced as `stale` in the admin view.
- **Safe reprocessing**: `POST /v1/extractions/{id}/refresh` re-extracts every source with
  `refresh` semantics (new versions only on change); reprocessing never deletes the previous
  version.
- **DNS "no such host"** becomes permanent (`dns_not_found`) instead of retrying (carried
  from Phase 8).

## 5. Rate limiting

- Per-domain request rate exists in the egress proxy (`EGRESS_DOMAIN_RPS`, burst).
- **New**: per-domain concurrency (`EGRESS_DOMAIN_CONCURRENCY`, default 2) in the proxy; a
  request that cannot get a slot within `EGRESS_DOMAIN_WAIT_MS` returns a classified
  `rate_limited` error (transient, retried with backoff).
- **New**: robots.txt `Crawl-delay` honored per host (capped at 60 s) via the worker's Redis
  cache: a message for a host that is not due yet is delayed, not fetched.
- Configurable per-domain overrides (`EGRESS_DOMAIN_LIMITS="example.com=1/1,…"` as rps/concurrency).

## 6. Data lifecycle

| Setting | Default | Effect |
|---|---|---|
| `RETENTION_RAW_DAYS` | 0 (keep) | delete raw files older than N days (results and text stay) |
| `RETENTION_VERSIONS_KEEP` | 0 (keep all) | keep only the newest N versions per document |
| `RETENTION_RESULTS_DAYS` | 0 (keep) | delete whole jobs (rows, versions, files, AI outputs) older than N days |
| `CLEANUP_INTERVAL_S` | 3600 | cleanup job cadence (leader-locked) |
| `CLEANUP_GRACE_S` | 3600 | unreferenced objects are deleted only after this |

- Cleanup is idempotent, leader-locked, batched, and logs what it removed; `GET
  /v1/admin/storage` reports objects, bytes and pending deletions.
- User deletion (D3) runs the Phase 8 two-phase delete for every job, then removes the user's
  documents, versions, AI rows, keys, sessions and account; objects go through the same
  reference-counted cleanup.

## 7. Milestones

| Milestone | Scope |
|---|---|
| **10.1 Identity, hashing, versions, change detection** | canonical URL, document key, normalized hash, documents/versions, freshness reuse, `refresh`, concurrent-duplicate joining, change summaries, versions and compare API, dashboard version history and compare |
| **10.2 Storage and lifecycle** | content-addressed objects with references, cleanup job and grace period, retention settings, user deletion (CLI, `DELETE /v1/me`, dashboard), storage report |
| **10.3 Reliability and rate limiting** | DLQ consumer, admin API/CLI and dashboard view, stale detection and recovery, refresh endpoint, `dns_not_found`, per-domain concurrency and overrides, Crawl-delay; crash/restart tests; docs and acceptance review |

## 8. Acceptance criteria

1. Repeated submissions of the same document within the freshness window do no fetch; with
   `refresh` they fetch; Phase 7 `Idempotency-Key` behaviour is unchanged.
2. Concurrent duplicate submissions produce one fetch (test with parallel requests).
3. Unchanged content (including pages differing only in volatile timestamps or tracking
   parameters) creates no new version and no new stored copy.
4. Changed content creates a new version with a correct change summary (text, metadata,
   structured data, links); history is never overwritten without a retention policy.
5. Compare API and dashboard show the differences between two versions.
6. Worker crashes, stale jobs and restarts recover without duplicate work or lost sources (tests).
7. Retry exhaustion ends in a failed source and a DLQ record; DLQ entries can be listed,
   replayed and discarded (tests).
8. Per-domain rate and concurrency limits and Crawl-delay are enforced (tests).
9. Retention policies delete exactly what they should; nothing is deleted by default (tests).
10. Job and user deletion remove rows, versions, AI data and stored objects, and never objects
    still referenced by another job (tests).
11. Failures are visible: source errors, DLQ view, stale view, storage report, logs.
12. Phase 7–9 suites pass; existing API responses only gain fields.
13. OpenAPI covers every new route; docs cover the design, settings and limitations.
14. Nothing from the exclusions (new AI features, Kubernetes, autoscaling).
