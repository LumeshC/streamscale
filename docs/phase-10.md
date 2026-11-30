# Phase 10 — Extraction Reliability and Data Lifecycle

Phase 10 makes repeated and concurrent extraction safe and cheap, tracks how pages change,
and (in 10.2–10.3) manages stored data over time. Specification and decisions:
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

## Configuration

| Variable | Default |
|---|---|
| `EXTRACTION_FRESHNESS_S` (analytics-api) | `3600`; `0` = always fetch |
| `EXTRACTION_CONFIG_VERSION` (analytics-api) | `extraction-config/1` |
| `RETENTION_RAW_DAYS` / `RETENTION_RESULTS_DAYS` / `RETENTION_VERSIONS_KEEP` | `0` (keep) |
| `CLEANUP_INTERVAL_S` | `3600` (60…604800) |
| `CLEANUP_GRACE_S` | `3600` (≥ 60) |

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
