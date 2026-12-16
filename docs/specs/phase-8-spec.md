# Phase 8 — Unified API and Dashboard Integration: specification

Status: **approved for implementation** · Base: branch `phase-7.1-extraction` (`827d1f0`)
Implementer: Claude Code, milestone by milestone (8.1 → 8.2 → 8.3), each reviewed before the next.

## 0. Decisions (user-approved 2026-11-22)

| # | Decision | Consequence |
|---|---|---|
| D1 | **Local accounts**: users in PostgreSQL, Argon2id hashes, httpOnly session cookie + CSRF token; first admin via a CLI command | No new services. API keys become per-user (DB), for scripts. Phase 7 `EXTRACTION_API_KEYS` env keys keep working (backward compatible) as service principals. |
| D2 | **Sign-in only for extraction** (replaced 2026-12-15: one sign-in for everything) | `/health`, `/metrics/*`, `/errors`, `/anomalies`, `/openapi.yaml` and the analytics dashboard stay open and byte-for-byte compatible. `/v1/extractions*`, `/v1/search`, `/v1/auth/keys*` require a principal. |
| D3 | **DELETE = cancel + permanently delete data** | Two-phase: mark the job `deleting` (sources `cancelled`, hidden immediately), then the sweeper purges DB rows and stored objects once no worker can still write. Irreversible. |
| D4 | **One submit endpoint** | `POST /v1/extractions` accepts 1–100 URLs; the dashboard has single and batch forms over it. No `/batch` alias. |

Defaults (not user decisions; recorded for review):
- **Paths.** The browser calls `/api/v1/...`; nginx (prod) and Vite (dev) already strip `/api` → the API serves `/v1/...`. No duplicate `/api` routes in Go.
- **Real-time:** polling (no WebSocket/SSE exists). The job view polls at 2 s, backs off to 10 s, and stops at a terminal state or when the tab is hidden (existing `usePolling` behavior).
- **Search:** PostgreSQL full-text search (`websearch_to_tsquery`, `simple` config: language-agnostic) over title + extracted text of the caller's results. Not semantic (excluded).
- **Routing:** a ~60-line in-house router (History API) instead of adding react-router; nginx already falls back to `index.html`.

## 1. Mapping of the requested endpoints

| Requested (browser path) | Served (API path) | Notes |
|---|---|---|
| `POST /api/v1/extractions` | `POST /v1/extractions` | exists (7.1); owner = principal |
| `POST /api/v1/extractions/batch` | — | D4: same endpoint |
| `GET /api/v1/extractions` | `GET /v1/extractions` | + filters `status`, `created_from`, `created_to` |
| `GET /api/v1/extractions/{id}` | exists | |
| `GET /api/v1/extractions/{id}/result` | **new** | per-source result summaries for the job (per-source full result route stays) |
| `POST /api/v1/extractions/{id}/retry` | **new** | re-queues failed sources (optional `source_ids`) |
| `DELETE /api/v1/extractions/{id}` | **new** | D3 |
| `GET /api/v1/extractions/{id}/download` | **new** | job export `?format=json|csv` (artifact downloads per source exist) |
| `GET /api/v1/search` | **new** `GET /v1/search` | D2: authenticated, owner-scoped |
| (auth) | **new** `POST /v1/auth/login`, `POST /v1/auth/logout`, `GET /v1/auth/me`, `GET/POST /v1/auth/keys`, `DELETE /v1/auth/keys/{id}` | D1 |

## 2. Milestones

| Milestone | Scope |
|---|---|
| **8.1 Backend** | migration 0006; principals (session, per-user key, legacy env key); auth endpoints, CSRF, login throttling, `streamscale-admin` CLI; ownership by principal; list filters; job result summary; retry; cancel + delete (two-phase purge in the sweeper); export json/csv; search (worker writes search text); OpenAPI; unit + integration tests |
| **8.2 Dashboard** | router, auth (login/logout, session expiry), Extractions overview, single + batch submit with validation, history with filters + pagination, job detail with auto-refresh (stops at terminal), result preview per source type, artifact + export downloads, error details, retry, delete with confirmation, search, API keys page; analytics dashboard unchanged; component/form/API/state tests |
| **8.3 Hardening** | full regression, browser check (desktop, 375 px, dark mode), README/docs, acceptance review |

## 3. Data model (migration `0006_accounts_search.sql`, additive)

- `users(user_id uuid pk, email text unique (lower-cased), password_hash text, role text check (admin|user), disabled bool, created_at, last_login_at)`
- `sessions(token_hash bytea pk (sha256), user_id fk cascade, csrf_hash bytea, created_at, expires_at, idle_expires_at, user_agent text ≤ 200)`
- `api_keys(key_id text pk, user_id fk cascade, name text, key_hash bytea unique, prefix text, created_at, last_used_at, revoked_at)`
- `extraction_jobs.owner text` (principal: `user:<uuid>` or `key:<env key id>`); backfill `key:` || `api_key_id`; index `(owner, created_at desc, job_id desc)`; status check adds `deleting`.
- `extraction_sources.status` check adds `cancelled`.
- `extraction_results.search_tsv tsvector` (GIN index) + `search_text text` (≤ 256 KiB, for snippets); backfill from title + excerpt.
- `extraction_recompute_job()` ignores jobs in `deleting`.

## 4. Auth design (D1)

- **Passwords:** Argon2id (`golang.org/x/crypto/argon2`), m = 19 MiB, t = 2, p = 1, 16-byte salt, PHC-encoded string. Minimum 12 characters. Constant-time verification; a dummy hash is checked when the user is unknown, to avoid user enumeration by timing.
- **Login throttling:** after 5 failures per (email, IP) in 15 min → `429 rate_limited` (Redis, with in-process fallback).
- **Sessions:** 32-byte random token in the `ss_session` cookie (`HttpOnly`, `SameSite=Lax`, `Secure` per `API_COOKIE_SECURE`, default true; Compose sets false for http://localhost). Only the SHA-256 is stored. Absolute lifetime 12 h, idle 2 h (`API_SESSION_TTL_H`, `API_SESSION_IDLE_MIN`). Logout deletes the row.
- **CSRF:** login returns `csrf_token` (and sets a readable `ss_csrf` cookie). Every state-changing request authenticated by the session cookie must send `X-CSRF-Token` equal to the session's token → else `403 csrf_failed`. Bearer-key requests are exempt (no ambient credentials).
- **Principals:** session → `user:<id>`; per-user API key → `user:<id>`; legacy env key → `key:<id>`. Every extraction read and write is scoped to the principal (others → 404).
- **Admin CLI:** `streamscale-admin create-user --email --role` (password from stdin or a prompt; never an argument), `disable-user`, `list-users`. Shipped in the API image; `make create-user EMAIL=…`.
- **Errors:** `401 unauthorized` (with `WWW-Authenticate: Bearer`), `403 csrf_failed`, `429 rate_limited`; login failures always say "invalid email or password".

## 5. Behavior of the new extraction endpoints

- **Retry** (`POST …/{id}/retry`, body `{"source_ids": [...]}` optional): eligible sources are `failed`. Each gets `max_attempts = attempts + EXTRACTION_MAX_ATTEMPTS` (capped at 10) and status `queued`, and a job message is published for `attempt = attempts + 1`. Nothing eligible → `409 nothing_to_retry`; at the attempt cap → `409 retry_limit`. Returns `202` with the job.
- **Delete** (D3): `202 {"status": "deleting"}`. The job is hidden from every read at once (reads return 404), and its sources become `cancelled` (claims and guarded worker writes then fail). The sweeper purges the job when no source holds a live lease: it deletes the S3 prefix `extraction/v1/{job_id}/`, deletes the DB rows (cascade), then deletes the prefix again to catch late writes. Repeating a DELETE is idempotent (202).
- **Job result summary** (`GET …/{id}/result`): `{job_id, status, sources: [{source_id, url, status, source_type, title, text_excerpt (≤ 500), text_length, link_count, warnings_count, error, result_href, artifacts}]}`.
- **Export** (`GET …/{id}/download?format=json|csv`): streams an attachment. json = an array of `extraction-result/1` documents (text inline ≤ 64 KiB, otherwise null + truncated flag); csv = one row per source (`url, status, source_type, content_type, title, text_length, error_code, error_message`). Fields are quoted, and cells that start with `= + - @` are prefixed with `'` (CSV injection).
- **Search** (`GET /v1/search?q=&source_type=&job_id=&limit=&cursor=`): `q` is required, 2–200 characters. Owner-scoped, ranked by `ts_rank`, with snippets from `ts_headline` (plain-text markers). Offset cursor, at most 500 results. Results of jobs in `deleting` are excluded.
- **List filters:** `status` (job status), `created_from` / `created_to` (RFC 3339), with the existing keyset cursor.

## 6. Acceptance criteria

1. Existing analytics dashboard and `/metrics/*`, `/health`, `/errors`, `/anomalies` responses unchanged and unauthenticated; the existing suites pass unmodified.
2. Phase 7 env-key clients keep working (same responses for their own jobs).
3. Login/logout/me work; wrong credentials → 401 (generic message); throttling → 429; session expiry (absolute and idle) enforced; cookie flags correct.
4. CSRF enforced for session-authenticated mutations; Bearer requests unaffected.
5. Per-user API keys: created (shown once), listed (prefix only), revoked (then 401); only hashes stored.
6. Every extraction route enforces ownership across users, per-user keys and legacy keys (another principal → 404).
7. Single and batch submission from the dashboard; job IDs return immediately (202).
8. Statuses refresh automatically and polling stops at terminal states (frontend test).
9. Results viewable per source type (text, structured data, links, warnings, errors).
10. Artifact and job export downloads (json, csv) work and are safe (attachment, nosniff; CSV injection guarded).
11. Retry re-queues failed sources and they are processed again (e2e).
12. Delete cancels pending work and permanently removes rows and stored objects (e2e checks the DB and the object store).
13. Search returns the caller's matching stored results with snippets, never another user's (e2e).
14. List filters and pagination work (unit + e2e).
15. Every new endpoint is in OpenAPI; the sync test passes; the spec validates.
16. Dashboard: loading, empty, error, validation and responsive states; accessible labels; no mock data at runtime.
17. Tests: Go unit (auth, authorization, pagination, retry, delete, export, search), Go e2e, worker tests (search text), frontend tests (components, forms, API client, states, result rendering).
18. No secrets in the repo; passwords and keys never logged.
19. Docs: README frontend/backend setup, environment variables, API examples, extraction workflow.
20. Nothing from the exclusions is implemented.

## 7. Exclusions

AI summarization; semantic or vector search; Kubernetes; autoscaling; a second frontend or
API service; OAuth/OIDC and SSO; self-service sign-up and password reset by email (admins
create users via CLI); RBAC beyond admin/user; WebSockets/SSE; retention policies
(Phase 10); metrics dashboards for extraction (Phase 11).
