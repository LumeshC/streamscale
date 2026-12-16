# Phase 13 — Website report: specification

Status: **decisions W1–W5 approved 2026-12-16; 13.1–13.3 implemented, see the [acceptance review](../phase-13.md#acceptance-review-spec-5)**
Implementer: Claude Code, milestone by milestone (13.1 → 13.3), each reviewed before the next.
Companion: [Phase 14, visitor tracking](phase-14-spec.md). Phase 13 does not depend on it.

**Goal:** a signed-in user enters the address of a website. StreamScale reads its pages and shows
what is broken, missing or slow, page by page. The website needs no change.

**Not a goal:** visitor numbers. They cannot be read from outside a website (Phase 14).

## 0. Decisions to approve

| # | Question | Recommendation | Consequence |
|---|---|---|---|
| W1 | How many pages per report? | **100**, with a setting for up to 500 | Larger sites get a partial report that says so. |
| W2 | Which websites may be scanned? | **Any public website**, as extraction allows today | No proof of ownership. `robots.txt`, the per-website limits and the private-address block still apply. |
| W3 | One overall score? | **No.** Findings as *problem*, *warning* or *info*, with counts | No invented number that looks more exact than it is. |
| W4 | Browser measurements (load time in a browser, mobile layout)? | **Not in Phase 13** | Response time and page size are measured, not what a visitor's browser experiences. The report says so. |
| W5 | Check links to other websites? | **No, only links within the site** | Other websites get no requests because of a report. External links are counted. |

## 1. Survey

**Reused as it is:** address validation and the egress proxy (private addresses blocked; by default 5 requests per
second and 2 connections per website), `robots.txt` with `Crawl-delay`, Kafka dispatch, retries and
leases, the sweeper with its leader lock, per-owner access, deletion and retention.

**Missing today:**

| # | Gap | Where |
|---|---|---|
| G1 | Only submitted URLs are read; links are stored (`extracted_links`) but never followed | `extraction/service.go` |
| G2 | A job's URLs are fixed when it is submitted | `extraction/store.go` |
| G3 | Security headers are dropped; the result contract allows only 5 header names | `fetch.py`, `result.schema.json` |
| G4 | Headings, image descriptions, the mobile viewport tag and mixed content are not recorded | `connectors/html.py` |
| G5 | Every page of a job becomes a tracked document and appears in lists and search | `store.go`, `semantic_search` |

## 2. How a report works

1. `POST /v1/sites/{id}/reports` creates a report. It first reads the start page and the sitemap, if
   there is one. The worker fetches them through the egress proxy; the API has no internet access.
2. The pages are read in **batches**, at most 20 pages at once. Each batch is an ordinary extraction job with
   `purpose = 'site_report'`, so G2 needs no change to how jobs work.
3. Every 2 seconds the API takes over the pages that are done, adds new links of the same website and
   starts the next batch when 10 or fewer pages are left in flight, nearest pages first, until the page
   limit is reached or nothing is left. A row lock per report lets any number of API processes do this.
4. The checks in §3 run on the stored results, and the findings are saved.

Rules:

- **Same website** means the start address's host after redirects, with and without `www.`. Other
  subdomains count as external.
- URLs are compared in canonical form (no fragment, no tracking parameters). At most 20 variants of
  one path with different parameters are read, so calendars and filters cannot use up the limit.
- A report ends after 60 minutes at the latest, with the pages read so far and a clear notice.
- One running report per website and at most 3 per user. Pages are always fetched fresh.
- Report jobs have no document key, are left out of the extraction list, search and AI, and do not
  count against the user's submission limit. Starting a report counts as one submission.
  Small batches keep other users' jobs moving.
- Every step is one database transaction, so it can be repeated after a crash.

## 3. Checks

| Group | Findings |
|---|---|
| Links | pages that answer 4xx or 5xx, with the pages linking to them; redirect chains; redirect loops |
| Search engines | title missing, duplicate or longer than 60 characters; description missing or duplicate; no or several main headings; `noindex`; canonical address pointing elsewhere; no sitemap; blocked by `robots.txt` |
| Accessibility basics | images without an `alt` attribute; page language missing |
| Mobile basics | viewport tag missing |
| Security basics | no HTTPS; HTTP not redirected to HTTPS; certificate expires within 30 days; HSTS, CSP, `X-Content-Type-Options` or `Referrer-Policy` missing; HTTP content on an HTTPS page |
| Speed | response time per page (median, 95th percentile, slowest); HTML size |

- **Response time** is the time StreamScale needs to fetch the HTML, including redirects and download,
  from where it runs. It is not the load time in a browser.
- **Security basics** are passive: only normal page requests, no attack attempts. The report is not a
  security audit.
- A page that could not be read (timeout, refused) is reported as *not checked*, never as broken or fine.
- Pages built by JavaScript go through the existing renderer (`render = auto`).

The worker writes these facts to `metadata.audit` of the result. The contract allows extra metadata, so
it stays at v1. Security headers are stored as short values, and cookies are never stored.

## 4. Data and API

Migration 0015:

| Table | Contents |
|---|---|
| `sites` | `site_id`, `owner`, start URL, host, name; unique per owner and host. Phase 14 uses it too. |
| `site_reports` | status, page limit, counts, timings, reason for ending, summary |
| `site_report_pages` | one row per page: URL, depth, HTTP status, times, size, title, facts |
| `site_report_findings` | check, severity, page, details |
| `extraction_jobs` | new columns `purpose` (default `user`), `report_id` |

| Method | Route | |
|---|---|---|
| GET, POST | `/v1/sites` | list, add |
| GET, DELETE | `/v1/sites/{id}` | details; delete with all reports |
| GET, POST | `/v1/sites/{id}/reports` | history, start |
| GET | `/v1/reports/{id}` | progress and summary |
| GET | `/v1/reports/{id}/pages`, `/findings` | paginated |
| POST | `/v1/reports/{id}/cancel` | stop; keeps what was read |
| GET | `/v1/reports/{id}/download?format=json\|csv` | export |

All routes need a sign-in or API key. Another user's site or report answers 404. Deleting a user
deletes their sites and reports. The 10 most recent reports per website are kept.

**Dashboard:** a new page *Websites* (list, add), then one page per website with progress, a summary by
group, findings with the affected pages, a page table, the change since the previous report, and export.

## 5. Milestones and acceptance

| Milestone | Contents |
|---|---|
| 13.1 | migration, sites, page-by-page scan, limits, cancel, API |
| 13.2 | facts in the worker, checks, findings, export |
| 13.3 | dashboard, comparison with the previous report, metrics, guide, acceptance review |

1. From one URL, a report on a fixture website finds every reachable page up to the limit and no page
   outside the website.
2. The fixture website contains every fault in §3 at least once; each is found, and a faultless page has
   no findings.
3. A worker or API killed during a report neither loses nor repeats a page in the result.
4. `robots.txt`, the private-address block and the per-website limits hold during a report, redirects included.
5. Endless links (calendar, parameters) end at the limits with a notice.
6. Users cannot see each other's websites or reports.
7. Existing suites pass; extraction lists, search and documents are unchanged by a report.
8. The time for 100 pages is measured and documented, together with its effect on a parallel user job.

## 6. Risks

- **Load on other people's websites.** The existing limits stay on, the bot identifies itself, and users
  confirm that they may scan the website.
- **Websites that block bots** give an incomplete report; blocked pages are shown as *not checked*.
- **Storage:** every report stores up to 100 pages. Raw files of report pages are deleted once the report
  is finished; the facts stay.
