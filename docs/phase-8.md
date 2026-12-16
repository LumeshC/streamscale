# Phase 8 — Unified API and Dashboard Integration

Spec and decisions: [docs/specs/phase-8-spec.md](specs/phase-8-spec.md).
Status: **8.1 (backend) implemented**; 8.2 (dashboard) and 8.3 (hardening) follow.

## Accounts and sign-in (decision D1)

- **Local accounts** in PostgreSQL (`users`). Passwords are hashed with Argon2id
  (m = 19 MiB, t = 2, p = 1, random salt, PHC string) and must be at least 12
  characters. At most 4 password checks run at once per API process (each needs 19 MiB);
  a sign-in that waits longer than 2 s gets `429` (`busy`) with `Retry-After: 5` and does not count
  as a failed attempt. There is no self-service sign-up: an operator creates accounts.

  ```bash
  make create-user EMAIL=you@example.com ROLE=admin   # prompts for the password
  make list-users
  ```

  `streamscale-admin` ships in the API image (`create-user`, `disable-user`,
  `enable-user`, `list-users`). Passwords come from a hidden prompt or stdin, never
  from command-line arguments. Disabling a user ends their sessions and stops their
  keys.
- **Sessions:** `POST /v1/auth/login` sets `ss_session` (HttpOnly, SameSite=Lax,
  Secure unless `API_COOKIE_SECURE=false`) and returns a CSRF token, also set in the
  readable `ss_csrf` cookie.
  - Only SHA-256 hashes of session and CSRF tokens are stored.
  - Lifetime is 12 h absolute and 2 h idle; the idle window slides at most once a
    minute.
  - Logout deletes the session; expired sessions are cleaned up every 10 minutes.
- **CSRF:** session-authenticated `POST`/`DELETE` requests must send
  `X-CSRF-Token`; otherwise `403 csrf_failed`. Bearer requests are exempt (no
  ambient credentials).
- **Sign-in failures:**
  - Wrong password and unknown email return the same `401` with the same message,
    and take the same time (an unknown email is checked against a dummy hash).
  - After 5 failures for an email within 15 minutes: `429` (Redis, with an
    in-process fallback).
- **API keys:**
  - **Per-user keys** (`ssk_…`) come from `POST /v1/auth/keys`. The token is shown
    once; only its hash and a 12-character prefix are stored. Keys can be revoked.
  - **Phase 7 `EXTRACTION_API_KEYS`** keep working as service principals (`key:<id>`).

## Ownership

Every job belongs to a principal: `user:<uuid>` (session or that user's keys) or
`key:<id>` (service key). Every extraction route, search and export is scoped to it;
another principal gets `404`. Migration 0006 backfilled existing jobs to
`key:<api_key_id>`, so Phase 7 clients keep seeing exactly their own jobs.
Idempotency keys are scoped per owner.

## Endpoints (decisions D2, D4)

The browser calls `/api/v1/...`; nginx and Vite strip `/api`.

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/auth/login` · `/v1/auth/logout` | |
| GET | `/v1/auth/me` | |
| GET, POST | `/v1/auth/keys` | `POST` returns the token once |
| DELETE | `/v1/auth/keys/{key_id}` | |
| POST | `/v1/extractions` | 1–100 URLs (single and batch); returns `202` immediately |
| GET | `/v1/extractions` | filters `status`, `created_from`, `created_to`; keyset cursor |
| GET | `/v1/extractions/{id}` | job + sources |
| DELETE | `/v1/extractions/{id}` | cancel + permanent delete (D3), `202` |
| GET | `/v1/extractions/{id}/result` | per-source summaries |
| POST | `/v1/extractions/{id}/retry` | failed sources only; `409 nothing_to_retry` / `retry_limit` |
| GET | `/v1/extractions/{id}/download?format=json\|csv` | export |
| GET | `/v1/extractions/{id}/sources/{sid}/result` · `/artifacts/{name}` | unchanged |
| GET | `/v1/search?q=` | full-text search over your results |

`/metrics/*`, `/errors` and `/anomalies` return the same data as before but need the same
session or API key as everything else since 2026-12-15 (API 1.7.0; this replaces decision D2).
Only `/health` (probes) and `/openapi.yaml` are public.

The dashboard has **one sign-in page** in front of every page: until there is a session, any
address shows the sign-in form, nothing else is loaded, and signing in opens the address that was
asked for.

## Delete (decision D3)

1. `DELETE` → `202`. The job becomes `deleting` and its sources `cancelled`; it
   disappears from every read and from search at once. Workers can no longer claim
   its sources, and an in-flight worker's guarded write fails, so its result is
   dropped.
2. The sweeper purges the job once no source holds a live lease: it deletes the
   object prefix `extraction/v1/{job_id}/`, then the rows (cascade), then the prefix
   again to catch late writes. The e2e verifies that both rows and objects are gone.

## Retry

Failed sources get `EXTRACTION_MAX_ATTEMPTS` more attempts (at most 10 in total). They
are committed as `pending_dispatch` **before** attempt n+1 is published, then marked
`queued`. If publishing fails, the sweeper re-dispatches them with the correct attempt
number.

The e2e found two bugs that are now fixed:
- **Retry race:** publishing before the commit let the worker discard the message
  while the row still said `failed`.
- **Wrong attempt number:** the sweeper always re-dispatched with attempt 1.

## Search

PostgreSQL full-text search (`simple` configuration, web-search syntax) over
`extraction_results.search_tsv`, using a GIN index. The worker writes the title plus
up to 256 KiB of text in the same transaction as the result. Snippets come from
`ts_headline`, with matches between `[[` and `]]` (plain text; the dashboard renders
them without HTML). Results are owner-scoped, exclude deleted jobs, are ranked by
`ts_rank`, and stop at 500 (offset cursor). This is not semantic search.

## Export

- `format=json`: every source with its full `extraction-result/1` document.
- `format=csv`: one row per source. Cells that start with `= + - @ tab CR` are
  prefixed with `'` to prevent spreadsheet formula injection.

Both are attachments with `nosniff`, and both have the long-download time budget.

## Configuration

| Variable | Default |
|---|---|
| `API_COOKIE_SECURE` | `true` (Compose: `false` for http://localhost) |
| `API_SESSION_TTL_H` / `API_SESSION_IDLE_MIN` | `12` / `120` |
| `API_LOGIN_MAX_FAILURES` / `API_LOGIN_WINDOW_MIN` | `5` / `15` |

## Tests (8.1)

| Suite | Covers |
|---|---|
| `internal/auth` | Argon2id hash/verify, malformed hashes, length policy; env keys; login and cookie flags; no tokens or passwords logged; identical failure messages; throttling and window reset; disabled users; idle and absolute session expiry with sliding; CSRF (missing, forged, valid, safe methods, Bearer exempt); per-user keys (shown once, listing without secrets, use, revoke, service keys forbidden); logout |
| `internal/extraction` | Phase 7 suite on the new principal model, plus list filters, result summary, retry (409s, attempt n+1, validation, ownership), retry with Kafka down + sweeper attempt number, delete (ownership, hidden, idempotent), CSV injection guard and JSON export, search (paging, validation, scoping, auth) |
| OpenAPI sync | every `/v1` operation documented, with success and 401 responses; spec validates |
| worker | search text written and capped on a UTF-8 boundary; DB integration: a persisted result is full-text searchable |
| e2e | new Phase 8 subtest (two users plus a service key): CSRF, ownership, search scoping, retry recovering a failed source on attempt 2, exports, per-user key, list filters and keyset paging (added in 8.3), permanent delete of rows and objects, logout; plus every Phase 7 subtest |
| migrations | 0006 on a v4 database with data and concurrent migrators; on the live database (3 jobs backfilled to `key:local`) |

## Dashboard (8.2)

The dashboard is still one React app served by nginx, which falls back to `index.html`
for client-side routes. It calls only analytics-api through `/api/*`; there is no mock
data at runtime.

| Route | Sign-in | What it shows |
|---|---|---|
| `/` | no | Phase 6 analytics dashboard, unchanged |
| `/login` | no | Email and password form; `?next=` returns you to the page you asked for |
| `/extractions` | yes | Overview tiles (your 100 most recent jobs), submit form, history with status and date filters and "Load more" |
| `/extractions/:job` | yes | Progress, every URL with status, type, attempts and error details; Retry failed, Export JSON/CSV, Cancel & delete |
| `/extractions/:job/sources/:source` | yes | Result preview for the source type: metadata, warnings, article/product/table/sheet/archive/image views, text, links, downloads |
| `/search` | yes | Full-text search; matches highlighted; the query and type filter live in the URL |
| `/keys` | yes | Create (token shown once), list (prefix only) and revoke personal API keys |

How it behaves:

- **Session.** On load the app calls `/v1/auth/me`. Any 401 later (for example, an
  expired session) sends you to sign-in with "Your session ended". Mutating requests send
  the `ss_csrf` cookie value as `X-CSRF-Token`; the session cookie itself is HttpOnly and
  never visible to scripts.
- **Validation.** The submit form checks URLs with the same rules as the API (http(s)
  only, no credentials, ports 80/443 only, no private, loopback or link-local addresses, no internal
  hostnames, at most 100 per batch, duplicates flagged by line). Server field errors such as
  `urls[3]` are shown as "Line 4: …". The server stays the authority.
- **Polling.** A job page polls every 2 s for the first 10 polls, then 5 s until 30 polls,
  then 10 s, and **stops** once the job is in a terminal state. The history list refreshes
  every 5 s only while a job on screen is still running.
- **Untrusted content.** Extracted text, titles, snippets and metadata are rendered as
  React text, never as HTML. Search highlights come from `[[…]]` markers that are split
  into `<mark>` elements, so HTML in the snippet stays literal text. Links are limited to
  http(s), open in a new tab with `rel="noopener noreferrer nofollow"`, and remote images
  are linked rather than loaded.
- **Delete** asks for confirmation (focus starts on Cancel) and says the data cannot be
  recovered.

## Tests (8.2)

| Suite | Covers |
|---|---|
| `lib/urls.test.ts` | URL policy (schemes, credentials, ports, IPv4/IPv6 private and loopback, hex IP forms, internal hostnames), batch parsing, duplicates, the 100-URL limit |
| `api/extraction.test.ts` | CSRF header on mutations only, the 401 event, 204 handling, `/api` prefixing for download links |
| `pages/phase8.test.tsx` | every address shows only the sign-in form until signed in, and loads no data; analytics opens after sign-in and closes on sign-out or expiry; login validation, generic failure and `?next=`; session-expiry notice; submit validation and server error mapping; job polling stops at a terminal status; error details, retry, delete confirmation; job load errors with request ID; result preview escaping and `javascript:` links not linked; article, product and CSV views; search highlighting without HTML injection, empty and validation states; key shown once, then revoked |

Browser check against the live stack (`make up`): sign in, rejected metadata address,
a real job on `https://example.com/` through to its result preview, search, the keys page,
then 375 px in dark and light mode with no horizontal page scroll and no console errors.

## Hardening (8.3)

- **Response headers for the dashboard** (`dashboard/security-headers.conf`, included in
  nginx's page and asset locations): a strict Content-Security-Policy (`default-src 'self'`,
  scripts and styles only from the same origin, no inline scripts, no objects,
  `frame-ancestors 'none'`, `base-uri 'none'`, `form-action 'self'`),
  `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`,
  `Cross-Origin-Opener-Policy: same-origin` and a restrictive `Permissions-Policy`.
  `/api/*` responses keep the API's own headers; downloads are already served as
  sandboxed attachments with `nosniff`. Checked in the browser: charts, inline style
  values (progress bars) and every page render with no CSP violations.
- **Code splitting.** The analytics page (with the chart library) and the extraction
  pages are loaded on first use. Main bundle: 156 KB (51 KB gzip), down from 624 KB; the
  analytics chunk is 445 KB and the extraction pages 30 KB. The Vite size warning is gone.
- **README** now covers accounts, the extraction workflow in the dashboard and with
  `curl` (session + CSRF, personal keys), and the auth settings. Every documented call was
  run against the live stack.

## Regression (8.3, 2026-11-23)

All suites were run one after another on the 2-vCPU Colima VM; every one exited 0.

| Suite | Result |
|---|---|
| `make test-unit` | 25 Go packages ok, including `internal/auth` and `internal/extraction` |
| `make test-e2e` | stream-processor e2e ok (80.7 s), analytics-api e2e ok (53.6 s) |
| `make test-extraction-e2e` | 8/8 subtests pass, including Phase 8; re-run after adding the list checks (61.8 s) |
| `make worker-test` / `worker-test-integration` | 159 passed / 6 passed |
| `make renderer-test` | 15 passed |
| `make lint` | ruff and `mypy --strict` clean (worker and renderer) |
| `make dashboard-test` | typecheck + 61 tests passed |

## Acceptance review (spec §6)

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | Analytics routes unchanged and open; existing suites pass | Met then; since 2026-12-15 they need a sign-in, by request | analytics-api and stream-processor e2e pass; `/` renders without sign-in (frontend test + browser). Changes to existing tests: the migration test now drops the 0006 tables when downgrading and expects 6 versions; `App.test.tsx` imports `Dashboard` from its new module (one line) |
| 2 | Phase 7 env-key clients keep working | Met, with two documented changes | Phase 7 e2e subtests pass with env keys. Without any credential the routes now return `401` instead of `503`, and `DELETE` on a job is now a real operation instead of `405` |
| 3 | Login, logout, me, throttling, expiry, cookie flags | Met | `internal/auth` tests; e2e logout; live check (HttpOnly cookie, 200/401) |
| 4 | CSRF on session mutations; Bearer unaffected | Met | auth unit tests; e2e submit without the token → 403; README `curl` run with a personal key |
| 5 | Per-user keys shown once, prefix only, revoke → 401, hashes only | Met | auth unit tests; Keys page test; live check: revoked key → 401 |
| 6 | Ownership on every route | Met | unit ownership tests; e2e: other user and service key → 404, search and list scoped |
| 7 | Single and batch submission, 202 | Met | SubmitForm tests; browser: a real job ran end to end |
| 8 | Auto-refresh stops at terminal states | Met | JobPage fake-timer test (no requests after the terminal status) |
| 9 | Results per source type | Met | ResultView tests (text, article, product, CSV, links, warnings); browser preview of a real result |
| 10 | Safe downloads and exports | Met | handler tests (attachment, `nosniff`, CSV injection guard); e2e exports; live CSV download |
| 11 | Retry re-processes failed sources | Met | e2e: the flaky source succeeds on attempt 2 |
| 12 | Delete cancels work and removes rows and objects | Met | e2e checks PostgreSQL rows and the object store after the purge |
| 13 | Search returns only the caller's results, with snippets | Met | e2e: Alice gets snippets with markers, Bob gets nothing |
| 14 | List filters and pagination (unit + e2e) | Met | `TestListFilters` and cursor unit tests; e2e paging added in 8.3 |
| 15 | OpenAPI complete and valid | Met | OpenAPI sync test in `make test-unit` |
| 16 | Dashboard states, labels, responsive, no runtime mocks | Met | page tests (loading, empty, error with request ID, validation); browser at 375 px dark and light; the app calls only `/api/*` |
| 17 | Test coverage across layers | Met | see the regression table |
| 18 | No secrets in the repo; nothing sensitive logged | Met | tracked-file scan found no passwords, tokens or private keys; `.env` is git-ignored; auth tests assert passwords and tokens are not logged |
| 19 | Docs: setup, environment, API examples, workflow | Met | README "Accounts and the extraction workflow" and Configuration; every `curl` call there was run against the live stack |
| 20 | Nothing from the exclusions | Met | no new services, no SSO, no sign-up or e-mail reset, no WebSockets/SSE, no AI or semantic search |

### Observations (not Phase 8 regressions)

- A URL whose domain does not exist is reported by the egress proxy as `connect_failed`,
  which the worker treats as transient, so it fails only after every retry instead of
  at once. Classifying DNS "no such host" as permanent would be a small Phase 7 change.
- The 2-hour idle limit signs people out overnight; the dashboard shows the sign-in page
  (the "session ended" notice appears only when a session expires while a page is open).
