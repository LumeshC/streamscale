# Phase 10 — Extraction Reliability and Data Lifecycle

Phase 10 makes repeated and concurrent extraction safe and cheap, tracks how pages change,
manages stored data over time (10.2) and recovers from failures (10.3). Specification and decisions:
[specs/phase-10-spec.md](specs/phase-10-spec.md). Phase 7 connectors and Phase 8 APIs are
extended, not rewritten: existing responses only gain fields.

## Documents and identity (10.1)

A **document** is one owner's canonical URL extracted with one profile, render mode, OCR
option and configuration version. Its key is SHA-256 of those six values.

- **Canonical URL** = the Phase 7 normalized URL with tracking parameters removed (`utm_*`,
  `fbclid`, `gclid`, `dclid`, `msclkid`, `mc_cid`, `mc_eid`, `_ga`, `igshid`, `ref_src`,
  `yclid`, `_hsenc`, `_hsmi`), the remaining parameters sorted and the fragment dropped. The
  URL actually fetched is still the one submitted.
- **Configuration version** (`EXTRACTION_CONFIG_VERSION`, `extraction-config/1`) is bumped
  when connector behaviour changes enough to invalidate old results; a new value starts new
  documents, so old results are never reused for the new behaviour.
- Documents are **per owner**: two users never share history, results or reuse.
- Phase 7 `Idempotency-Key` replays are unchanged (same key, same job).

## Duplicate submissions (decision D1)

For every URL of a submission, inside the submission's transaction and with the document
key locked (`pg_advisory_xact_lock`, keys sorted so concurrent submissions cannot deadlock):

| Situation | What happens | Fetch |
|---|---|---|
| The document was **fetched in the last `EXTRACTION_FRESHNESS_S`** (default 3600 s) | the source is created already **succeeded**, sharing the latest version's result (`change_kind: reused`, `reused_from_source_id`) | none |
| The document is **being extracted right now** (another source pending, queued, running or waiting to retry), or appears twice in this submission | the source is created as **`waiting`** (`joined_source_id`) and finishes with that extraction: its result is copied, or its terminal error is shared | none |
| `refresh: true`, or neither of the above | normal extraction | one |

- Freshness is measured from the document's last **real fetch** (`last_checked_at`), so reuses
  never extend it: after an hour the page is fetched again.
- Joined sources are completed in the leader's own transaction
  (`extraction_complete_followers`), and the worker publishes their `extraction.processed`
  events (stable message IDs), so AI features still run for them. Reused sources get AI
  requests from the API. If a leader disappears (its job deleted) or a follower was created
  just after the leader finished, the sweeper releases or completes it.
- A source still waiting when its job is listed counts as started (job `running`).

## Content hashing

| Hash | Over | Used for |
|---|---|---|
| `raw_hash` (Phase 7 `content_hash`) | the bytes as fetched | integrity, provenance |
| `normalized_hash` | the **normalized snapshot** | "same content" and versioning |

The snapshot (`normalizer/1`, stored per result) contains: the title; text split into
paragraphs with whitespace collapsed and **volatile tokens masked** — ISO date-times
(`⟨datetime⟩`), clock times (`⟨time⟩`) and relative times such as "5 minutes ago" or "just
now" (`⟨relative-time⟩`); metadata without fetch-time values (HTTP headers, status,
timings); structured data without fetch-time keys (`@timestamp`, `crawled_at`,
`fetched_at`, `retrieved_at`, `scraped_at`, `cache_buster`); and links canonicalized like
URLs, de-duplicated and sorted. Calendar dates ("4 March 2024") and content dates such as
`dateModified` are kept: a changed date is a real change.

## Versions and change detection

- `extraction_documents` (latest version, last fetch) and `extraction_versions` (one row per
  distinct normalized content: version number, both hashes, extraction time, connector and
  version, configuration and normalizer versions, change kind, change summary, how many
  extractions found it, last seen).
- When an extraction succeeds, the worker compares its normalized hash with the document's
  latest version **in the same transaction**: equal → no new version, `checks + 1`, the source
  is `unchanged`; different → version n+1 with a **change summary** against version n
  (title changed; paragraphs added, removed and changed with a similarity ratio; metadata
  and structured-data keys added, removed and changed with examples; links added and
  removed).
- **History is never overwritten.** Versions survive job deletion: their content goes with
  the job, but the hashes, dates and summaries remain (`content_available: false`).
- Sources show `document_id`, `version` and `change_kind` (`first`, `changed`, `unchanged`,
  `reused`) in job views and result summaries.
- Sources and results created before Phase 10 have no document; history starts with the
  first extraction after migration `0008_versions.sql`.

### API

| Route | Purpose |
|---|---|
| `POST /v1/extractions` | + `refresh` (boolean) |
| `GET /v1/documents?url=` | the caller's documents (optionally one URL's) |
| `GET /v1/documents/{id}` | the document and its versions, newest first |
| `GET /v1/documents/{id}/compare?from=&to=` | paragraph diff (long unchanged runs collapsed; ≤ 200 hunks), title, metadata, structured-data and link changes; `409 content_deleted` if a version's content went with its job |

Comparison diffs the **stored snapshots**, so the API never re-implements the masking rules,
and masked values (clock times, relative times) can never appear as changes.

### Dashboard

- Submit form: **Fetch again** (sends `refresh: true`).
- Job page: each URL's status shows `v3 · changed` / `v1 · reused`, linking to the history.
- Result page: the version, a note when the result was reused, and a **Version history**
  link.
- Document page: the versions table (what changed, how often seen, link to the stored result
  or "deleted") and **Compare versions** (defaults to the two newest versions with content;
  removed paragraphs struck through, added ones highlighted; all text rendered as text).

## Deleting jobs whose files are shared

A reused or joined source points at the files of the extraction it shares. The purge is
reference-aware: when a job is purged, every per-job file its results reference — in its own
folder or another job's — is deleted unless a result of another job still references it. So
deleting the original job keeps the files a reused result needs, and deleting the last job
that references them removes them. Content-addressed files (10.2) are never deleted by the
purge; the cleanup job removes them once nothing references them.

## Data lifecycle (10.2)

### Content-addressed storage

New raw, text and structured-data files are stored once per owner and content:
`extraction/v1/objects/{first 16 hex of sha256(owner)}/{sha256 of the bytes}`. `result.json`
(per attempt metadata) stays under the job's folder. Files written before 10.2 stay where
they are and keep working.

- `extraction_objects` (migration `0009_lifecycle.sql`) registers every stored file: owner,
  hash, kind, size, state (`pending` → `live` → `deleting`) and `last_referenced_at`.
- **References are the result rows' key columns** — no separate counters that could drift.
- The worker **reserves** the key before uploading (an existing `live` file is not uploaded
  again; a `pending` one, from an upload that never finished, is). Identical bytes from
  different URLs are therefore stored once.
- When an extraction's **normalized content equals the document's latest version**, the
  worker references that version's files instead of storing new ones, even though the raw
  bytes differ (clock times, tracking parameters). An unchanged refresh stores nothing.
- Per owner: two users never share a stored file.

### Cleanup job

Runs inside the sweeper's leader lock every `CLEANUP_INTERVAL_S` (default 3600 s), in this
order: result retention, raw-file retention, version retention, garbage collection.

**Garbage collection**: a file is deleted only if **no result references it** and **nobody
touched it for `CLEANUP_GRACE_S`** (default 3600 s). It is first marked `deleting` (row lock,
conditions re-checked), then deleted from S3, then forgotten. Races with the worker:

| Race | Outcome |
|---|---|
| A worker reserves or reuses a file at the same moment | its update of `last_referenced_at` waits for the row lock; either it touched the file first (not old enough: kept) or it sees `deleting` and the message is retried after a back-off without charging an attempt, then uploads the file again |
| An upload is in progress (`pending`, not yet referenced) | protected by the grace period (minimum 60 s) |
| S3 deletion fails | the rows stay `deleting`; the next run retries them |

### Retention (decision D2: all off by default)

| Variable | Effect |
|---|---|
| `RETENTION_RAW_DAYS` | results extracted earlier lose their raw file: the reference is cleared (`raw_expired_at` set), `GET …/artifacts/raw` returns 404 "raw file expired (retention)"; the result, text and structured data stay. A file another, newer result still references stays. |
| `RETENTION_RESULTS_DAYS` | jobs created earlier are deleted (two-phase delete, `delete_reason = retention`) |
| `RETENTION_VERSIONS_KEEP` | only the newest N version records per document are kept; the content of a pruned version stays as long as its job exists |

### Deleting a user (decision D3)

`make delete-user EMAIL=…` (asks you to type the email again; `--yes` for scripts), or the
signed-in user's **Delete my account** on the API keys page (`DELETE /v1/me`: session only,
password and typed `DELETE`, CSRF; a wrong password returns 403 and counts towards the
sign-in throttle). In **one transaction**: the user's jobs are marked deleting (sources
cancelled, `delete_reason`), the document history is deleted, and the account is deleted
(sessions and API keys cascade). The purge then removes job rows, results, links and AI
outputs; the cleanup removes the stored files (within `CLEANUP_GRACE_S` plus one interval).
The user row is locked first, so a submission running at the same moment either commits
first (and is deleted) or is refused (401).

### Storage report

`GET /v1/admin/storage` (admin users only): stored objects and bytes, pending uploads,
objects being deleted, unreferenced objects and bytes, jobs being deleted, expired raw files,
documents, versions, the retention settings and this API process's last cleanup run.

## Reliability (10.3)

### Dead letters

- `extraction.dlq` (retries exhausted, malformed messages; written by the worker and, for lost
  workers, the sweeper) and `intelligence.dlq` (malformed AI requests) were write-only until
  now. The analytics API runs a **DLQ recorder** (consumer group `API_DLQ_GROUP`,
  `streamscale-dlq-recorder`; `API_DLQ_RECORDER=false` turns it off) that stores every message
  in `dead_letters` (migration `0010_reliability.sql`): topic, partition, offset (unique: a
  re-delivered message is stored once), reason, failure class, error, attempts, job and source,
  key, headers and payload (≤ 64 KiB; longer payloads are cut and flagged). A message is
  committed only after it is stored; storage failures are retried, never skipped. Text
  PostgreSQL cannot hold is replaced; a record it still refuses is stored in a minimal form
  (position and payload), so one odd message cannot stop the recording. On a new
  consumer group the recorder starts from the oldest DLQ message still in Kafka.
- Dead letters **go with their job**: deleting a job or a user removes them, so a deleted
  user's URLs do not linger in the admin view.
- **Replay** (`POST /v1/admin/dead-letters/{id}/replay`, `make replay-dead-letter ID=…`), in one
  transaction with the row locked:

  | Dead letter | Replay |
  |---|---|
  | its source is still `failed` | re-queued with a fresh attempt budget (`EXTRACTION_MAX_ATTEMPTS` more, capped like Retry) and dispatched; the sweeper dispatches if Kafka is down (`requeued`) |
  | its source was retried or recovered meanwhile | only marked replayed (`already_recovered`) |
  | no source (malformed message) | the complete payload is republished to its original topic with `dlq.replayed_from` (`republished`); a cut payload cannot be replayed (409) |

  A resolved dead letter returns 409, so replays are idempotent.
- **Discard** marks it discarded (kept, with who and an optional note). Both actions are
  recorded in `extraction_events`.
- Admin views: `GET /v1/admin/dead-letters` (status, reason, topic filters; counts by status
  and reason), `GET /v1/admin/dead-letters/{id}` (with payload), the dashboard
  **Operations** page (admins only) and `make dead-letters`.

### Stale detection

Every sweep (leader-locked) also looks for work that stopped moving for
`EXTRACTION_STALE_JOB_S` (default 3600 s; must exceed the longest retry delay):

| Found | Action |
|---|---|
| a source `queued` (dispatched) longer than that with no lease — its Kafka message was lost | the same attempt is published again (same message ID) |
| a source `retry_scheduled` whose retry was due longer ago than that | the retry is published again |
| a job still queued/running whose status was never recomputed | recomputed |

Each recovery is a `stale_recovered` event. Duplicates are harmless: the worker's claim takes an
attempt only once (`attempts = n − 1`), so a late original message is discarded. Jobs that stay
stale are listed in `GET /v1/admin/stale` and on the Operations page with their URL counts by
status and the newest reliability events.

### Refresh a job

`POST /v1/extractions/{id}/refresh` (dashboard: **Fetch again** on a finished job) creates a new
job with the same URLs and settings and `refresh: true`: every URL is fetched, and a new
version is recorded only where the normalized content changed. The original job and all
versions stay; the new job records `refresh_of`. `Idempotency-Key` is honoured.

### Errors

- An **unknown host** fails at once as **`dns_not_found`** (permanent) instead of being retried
  as a connection failure. The proxy distinguishes "no such host" from temporary resolver
  failures (still transient). For HTTPS the code is also the reason phrase of the refused
  CONNECT (`HTTP/1.1 502 dns_not_found`), because clients only see the status line there.
  robots.txt of an unknown host reports the same code.

### Rate limiting

| Limit | Where | Behaviour |
|---|---|---|
| requests per second per domain (Phase 7) | egress proxy, shared through Redis | 429 `egress_rate_limited` (transient, `Retry-After`) |
| **concurrent connections per domain** (`EGRESS_DOMAIN_CONCURRENCY`, default 2) | egress proxy; shared by all proxies since Phase 12.1 | a request waits up to `EGRESS_DOMAIN_WAIT_MS` (5 s) for a slot, then 429 `egress_rate_limited`. A forward request holds its slot until the body is copied; an HTTPS tunnel holds it for its life (closed after `EGRESS_TUNNEL_IDLE_MS` idle) |
| **per-domain overrides** (`EGRESS_DOMAIN_LIMITS=example.com=1/1,…`) | egress proxy | rps / concurrency for that registrable domain (burst = ⌈rps⌉) |
| **robots.txt `Crawl-delay`** (StreamScaleBot or `*`, whole seconds, ≤ 60) | worker, shared through Redis | before a source is claimed the worker takes the host's next slot (`SET NX PX`); a host that is not due yet delays the message (the partition is paused until then, as for retries), no attempt is charged |

Limits: without Redis each proxy allows one connection per domain
([phase-12.md](phase-12.md#website-limits)). Crawl-delay uses cached robots.txt only, so the very
first fetch of a host is not delayed (its window starts when robots.txt is read); without Redis
each worker keeps its own windows. Fractional `Crawl-delay` values are ignored by Python's
robots parser.

### Crash and restart behaviour

| Failure | Recovery |
|---|---|
| worker crashes mid-attempt | lease expires → sweeper records `worker_lost`, schedules a retry (Phase 7) |
| Kafka loses or never delivers a dispatched message | stale detection re-publishes it |
| API crashes between commit and publish | `pending_dispatch` sweep (Phase 7) |
| API or recorder restarts | the recorder resumes from its committed offset; re-delivered DLQ messages are stored once |
| two admins replay the same dead letter | row lock: the second gets 409 |

## Configuration

| Variable | Default |
|---|---|
| `EXTRACTION_FRESHNESS_S` (analytics-api) | `3600`; `0` = always fetch |
| `EXTRACTION_CONFIG_VERSION` (analytics-api) | `extraction-config/1` |
| `RETENTION_RAW_DAYS` / `RETENTION_RESULTS_DAYS` / `RETENTION_VERSIONS_KEEP` | `0` (keep) |
| `CLEANUP_INTERVAL_S` | `3600` (60…604800) |
| `CLEANUP_GRACE_S` | `3600` (≥ 60) |
| `EXTRACTION_STALE_JOB_S` | `3600` (300…604800) |
| `API_DLQ_RECORDER` / `API_DLQ_GROUP` | `true` / `streamscale-dlq-recorder` |
| `EGRESS_DOMAIN_CONCURRENCY` / `EGRESS_DOMAIN_WAIT_MS` | `2` (0 = unlimited) / `5000` |
| `EGRESS_DOMAIN_LIMITS` | none |

## Tests (10.1)

| Suite | Covers |
|---|---|
| extraction worker unit | normalization: masked volatile tokens, same hash for whitespace/clock-time/tracking/link-order/fetch-metadata differences, different hash for real title/text/metadata/structured/link changes, change summaries, canonical links matching the API rules; snapshot stored on success; follower `processed` events with stable IDs |
| extraction worker integration (PostgreSQL) | first / unchanged (checks = 2) / changed (version 2 with summary, version 1 kept); followers completed with a successful leader (result copied, job recomputed) and failed with a failed one |
| Go unit | canonical URLs, document keys, snapshot diff (hunks, collapsing, keyed and link changes) |
| e2e | reuse within the hour (tracking parameters ignored, no fetch), refresh with unchanged content, refresh with changed content (version 2, summary, compare without clock times), history isolation between users, shared files kept until the last referencing job is purged, **6 concurrent submissions → 1 fetch** |
| dashboard | version labels and summaries, document page (versions, compare, text only), refresh on submit |

## Live check (10.1, 2026-11-24)

On the running stack after `make up` (migration 8 applied to the existing database; 10
existing jobs untouched): Wikipedia's Main Page extracted (version 1); resubmitted with
`?utm_source=test` → reused in 43 ms without a fetch; resubmitted with `refresh` → fetched,
**unchanged** (checks 2), although that page has live content; the document page shows the
history.

## Tests (10.2)

| Suite | Covers |
|---|---|
| extraction worker unit | identical bytes stored once; unchanged content references the previous version's files; a file being cleaned up is retried without charging an attempt |
| extraction worker integration (PostgreSQL) | registry states (pending → live, re-upload of unfinished uploads, `deleting` raises), `latest_version_objects` (per owner, none after raw expiry), nullable raw key |
| Go unit | cleanup order and defaults (nothing but garbage collection), retention cutoffs, legacy raw files, failures reported and rows kept for retry, cadence; storage report admin-only; expired raw artifact (404, not listed, text still served); `DELETE /v1/me` (CSRF, API keys refused, typed confirmation, wrong password = 403 + throttle, sessions and keys gone) |
| e2e | two URLs with identical bytes → one stored file; unchanged refresh stores nothing; purge leaves content-addressed files to the cleanup; kept within the grace period, deleted after it, referenced files kept; raw, version and result retention; account deletion removes jobs, documents, AI outputs, registry rows and files |
| dashboard | account deletion needs the password and `DELETE`, a wrong password keeps the session, not offered to API-key principals |

## Live check (10.2, 2026-11-30)

The local Docker disk had filled up (PostgreSQL and Kafka had stopped); after removing
untagged image layers, `make up` applied migration 9 to the existing database (13 jobs
intact). With a temporary account: `https://example.com/` stored 2 files (733 bytes); a
refresh (unchanged) and `https://example.com/?copy=1` (same bytes) stored nothing more.
`DELETE /v1/me` with a wrong password → 403; with the password → the account, its 3 jobs and 2
documents were removed, the other 13 jobs untouched, and its 2 files left unreferenced for
the cleanup after the grace period.

## Tests (10.3)

| Suite | Covers |
|---|---|
| egress proxy unit (`-race`) | per-domain concurrency (third connection waits, then 429 `egress_rate_limited`; a slot freed within the wait is taken; other domains unaffected), overrides (concurrency 1, 1 rps), `EGRESS_DOMAIN_LIMITS` parsing, `dns_not_found` for "no such host" vs `upstream_connect_failed` for temporary resolver errors, the code as CONNECT reason phrase |
| extraction worker unit | Crawl-delay parsing (bot-specific beats `*`, cap 60 s), reservation per host (memory, shared Redis, fallback), a message for a host inside its window is delayed **without being claimed or charged**, other hosts proceed; `dns_not_found` from the CONNECT status line and from robots.txt is permanent |
| Go unit | DLQ message parsing (headers, legacy `dlq.kind`, 64 KiB cut), payload views, admin-only routes, refresh without store support |
| e2e | retries exhausted → dead letter recorded → admin lists it (users get 403) → cause fixed → **replay re-queues and the URL succeeds** (attempt 4) → second replay 409; discard; dead letters deleted with their job; a **lost Kafka dispatch** recovered by stale detection with one attempt and a `stale_recovered` event; refresh creates a new job (`refresh_of`, `unchanged`, history kept, other users 404); an unknown host fails once as `dns_not_found`; **worker killed (SIGKILL) mid-fetch** → a new replica finishes the URL after the lease expires: one `worker_lost` attempt, one result, two fetches |
| dashboard | Operations page (admins only; dead letters as text; replay after confirmation; stale events; storage), **Fetch again** on a job |

## Live check (10.3, 2026-11-30)

After `make up`: migration 10 applied (13 jobs intact); the DLQ recorder joined with all six
DLQ partitions (both topics were empty: earlier messages were lost when Kafka stopped on a full
disk); the proxy runs with concurrency 2. With a temporary admin account:
`http://no-such-host-streamscale-live.example/` failed after **1 attempt** as `dns_not_found`
(permanent); `https://httpbin.org/status/503` failed after 3 attempts and appeared as an open
dead letter (`retries_exhausted`, `http_503`); replay re-queued it (attempt 4 of 6), a second
replay returned 409, and `dlq_replayed` appeared in the stale report; `https://example.com/` was
refreshed through `POST …/refresh` (`unchanged`, `refresh_of` set). Deleting the account removed
its 4 jobs, the dead letter and the event once the purge ran.

## Acceptance review (spec §8)

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | Repeated submissions within the window do no fetch; `refresh` fetches; `Idempotency-Key` unchanged | Met | e2e reuse/refresh (fetch counts from the fixture server); Phase 7 idempotency e2e unchanged; live (10.1) reuse in 43 ms |
| 2 | Concurrent duplicates produce one fetch | Met | e2e: 6 parallel submissions → 1 fetch |
| 3 | Unchanged content (volatile timestamps, tracking parameters) → no new version, no new stored copy | Met | normalizer unit tests; integration (checks = 2); e2e unchanged refresh stores nothing; live example.com |
| 4 | Changed content → new version with correct summary; history never overwritten without a policy | Met | integration (version 2 with summary, version 1 kept); e2e changed version; version retention only when configured |
| 5 | Compare API and dashboard show differences | Met | Go diff tests; e2e compare without clock times; dashboard compare test |
| 6 | Worker crashes, stale jobs and restarts recover without duplicate work or lost sources | Met | e2e worker SIGKILL mid-fetch (one result, one `worker_lost`), lost dispatch recovered with one attempt, Phase 7 lost-lease and stuck-dispatch tests; claim idempotency integration tests |
| 7 | Retry exhaustion → failed source + DLQ record; list, replay, discard | Met | e2e full cycle; live with httpbin 503; CLI `make dead-letters` / replay / discard |
| 8 | Per-domain rate and concurrency limits and Crawl-delay enforced | Met | proxy unit tests (rate, concurrency, overrides); worker Crawl-delay tests (delayed before claim). Not e2e-tested: a Crawl-delay on the shared fixture host would slow every other e2e test |
| 9 | Retention deletes exactly what it should; nothing by default | Met | Go unit (defaults run garbage collection only); e2e raw / version / result retention; live: defaults 0 |
| 10 | Job and user deletion remove rows, versions, AI data, objects, never objects still referenced | Met | e2e (shared files kept until the last reference, GC after grace, account deletion removes everything incl. AI rows and dead letters); live deletions |
| 11 | Failures visible | Met | source errors (`dns_not_found`, `worker_lost`), Operations page (dead letters, stale jobs, events, storage), `GET /v1/admin/*`, JSON logs |
| 12 | Phase 7–9 suites pass; responses only gain fields | Met | full regression below; OpenAPI changes additive |
| 13 | OpenAPI covers every new route; docs cover design, settings, limitations | Met | OpenAPI 1.6.0 with the router sync test; this document; README; `.env.example` |
| 14 | Nothing from the exclusions | Met | no AI features, Kubernetes or autoscaling |

Full regression at the end of 10.3: Go unit (27 packages), `go vet`, gofmt; extraction e2e
18/18; stream-processor and analytics e2e (migration up/down with 0010); extraction worker
unit 175 and integration 11; intelligence worker unit 66 and integration 6; renderer 15;
dashboard 75 tests and production build.

### Changed behaviour

- A refused HTTPS CONNECT now carries the egress code as its reason phrase (`502
  dns_not_found`, `403 blocked_destination`) instead of the standard text.
- Unknown hosts fail at once (`dns_not_found`, permanent) instead of three
  `upstream_connect_failed` attempts.
- At most 2 concurrent connections per domain by default (`EGRESS_DOMAIN_CONCURRENCY=0`
  restores no limit).

### Carried forward

- Concurrency limits are per proxy process; a shared (Redis) semaphore is needed before running
  several proxy replicas.
- Crawl-delay pauses the whole Kafka partition for up to 60 s (as retries do), delaying other
  hosts' messages on it; per-host queues would avoid that.
- Dead letters recorded before this milestone are not available (Kafka lost them).
- The local Docker disk (40 GB) filled up once; PostgreSQL and Kafka grow with the event
  generator, so watch `colima ssh -- df -h /var/lib/docker`.
