# Phase 13 — Website reports

Specification and decisions: [specs/phase-13-spec.md](specs/phase-13-spec.md). **13.1**: the
page-by-page scan. **13.2**: checks, findings and export. **13.3**: dashboard, comparison, metrics.
For users: [website reports guide](guides/website-reports.md).

## What a report does (13.1)

A user adds a website and starts a report. StreamScale reads the start page, follows the website's own
links and sitemaps, and lists every address with its state, HTTP status, response time, size, title and
distance from the start page.

```
POST /v1/sites                      {"url": "example.com", "authorized": true}
POST /v1/sites/{site_id}/reports    {"page_limit": 100}        (body optional)
GET  /v1/reports/{report_id}        progress and result
GET  /v1/reports/{report_id}/pages     ?kind=page|file|sitemap&status=failed
GET  /v1/reports/{report_id}/findings  ?check=broken_page&severity=problem
GET  /v1/reports/{report_id}/compare   what changed since the previous report
GET  /v1/reports/{report_id}/download  ?format=json, or ?format=csv&table=findings|pages
POST /v1/reports/{report_id}/cancel
```

`authorized` confirms that the user may have the website scanned. Since P0-2 the website must also be verified for more than one report of 25 pages ([p0-sites](p0-sites.md)). All routes are in
[openapi.yaml](../analytics-api/api/openapi.yaml) (API 1.8.0).

| Page state | Meaning |
|---|---|
| `read` | read |
| `redirect` | leads to another page of the website, which is listed itself |
| `external` | leads to another website; nothing there is followed |
| `failed` | answered with an error or could not be reached; see `http_status` and `error_code` |
| `not_read` | `robots.txt` forbids it, it is a file, or the report ended first |

A report ends with `all_pages_read`, `page_limit`, `time_limit`, `cancelled` or `start_page_failed`.

## Rules

- A website is the start address's host, with or without `www.`. If the start page redirects to another
  host, that host is scanned. Other subdomains are other websites.
- `http` and `https`, `www.` and tracking parameters do not make a new page.
- Files (PDF, images, scripts, archives …) are listed, not read.
- A page that fails for a passing reason (5xx, timeout) is tried twice, a missing one once. With a long `Crawl-delay`, the time limit can end a report early.
- `robots.txt` counts for every address on the way, redirects included. The same holds for ordinary extractions.
- A page that StreamScale's own limit for the website refused goes back into the queue: the website was never asked.
- A page is fetched again only if a worker crashed while reading it.

| Limit | Value |
|---|---|
| Pages per report | 100, up to 500 on request (`SITE_REPORT_PAGES`, `SITE_REPORT_MAX_PAGES`) |
| Duration | 60 minutes (`SITE_REPORT_TIMEOUT_S`) |
| Pages read at once, per report | 20 |
| Running reports | 1 per website, 3 per user |
| Addresses remembered | 5,000; 20 that differ only in parameters; 10 sitemaps. Beyond that: `truncated: true` |
| Links taken from one page or sitemap | 1,000 |
| Kept | the 10 most recent reports per website; 100 websites per user |

## Checks (13.2)

The checks run once, when a report ends, whatever ended it. The report then has a `summary`: findings per check
and severity, response time and HTML size (median, 95th percentile, largest), and the number of links to other
websites. There is no overall score (decision W3). Checks of load time and of what customers look for: [phase-15](phase-15.md#new-checks).

| Check | Group | Severity | Meaning |
|---|---|---|---|
| `broken_page` | links | problem | Page answers with an error (HTTP 4xx or 5xx, except refusals; with the pages that link to it) |
| `redirect_loop` | links | problem | Redirects never end (also more than 5 redirects) |
| `redirect_chain` | links | warning | Several redirects in a row (two or more) |
| `not_checked` | links | info | Page could not be read and was not checked (timeout, unreachable, refused (401, 403, 407, 429) or unreadable) |
| `title_missing` | search | problem | Title missing |
| `title_duplicate` | search | warning | Title used by several pages (not compared: pages with `noindex` or a canonical address elsewhere) |
| `title_long` | search | info | Title longer than 60 characters |
| `description_missing` | search | warning | Description missing |
| `description_duplicate` | search | warning | Description used by several pages (as for titles) |
| `heading_missing` | search | warning | No main heading (h1) |
| `heading_multiple` | search | info | Several main headings (h1) |
| `noindex` | search | warning | Page asks search engines to leave it out (robots tag or `X-Robots-Tag` header) |
| `canonical_elsewhere` | search | info | Canonical address points to another page |
| `robots_blocked` | search | info | Page blocked by robots.txt (also if it redirects to a blocked address) |
| `sitemap_missing` | search | warning | No sitemap found (neither `/sitemap.xml` nor one named in `robots.txt`) |
| `image_alt_missing` | accessibility | warning | Images without an alt attribute (an empty `alt` is fine; decorative images marked as such are skipped) |
| `language_missing` | accessibility | warning | Page language not declared |
| `viewport_missing` | mobile | warning | Viewport tag missing |
| `no_https` | security | problem | Page is not encrypted (HTTP) |
| `http_not_redirected` | security | problem | HTTP address does not lead to HTTPS (`http://` of the start page answers without leading to `https://`) |
| `insecure_content` | security | problem | Encrypted page loads unencrypted content (images, scripts, styles, frames, media, form targets) |
| `certificate_invalid` | security | problem | Browsers warn visitors: the certificate has expired or is for another host (since 2026-12-17) |
| `certificate_expiring` | security | problem | Certificate expires within 30 days |
| `hsts_missing` | security | warning | Strict-Transport-Security header missing |
| `csp_missing` | security | info | Content-Security-Policy missing (header or tag) |
| `nosniff_missing` | security | warning | X-Content-Type-Options header missing |
| `referrer_policy_missing` | security | info | Referrer-Policy missing (header or tag) |

A *problem* affects visitors now, a *warning* should be fixed, *info* is worth knowing.

What the report does not claim:

- **Response time** is how long StreamScale needed to fetch the page from where it runs, with redirects. It is not
  the load time in a browser, which is measured separately for a few pages ([phase-15](phase-15.md)).
- The security checks are ordinary page requests. They are not a security audit.
- A page that could not be read is `not_checked`, never broken or fine. After a limit or cancel, only the pages
  that were read are judged.
- A start page whose certificate has expired or is for another host ends the report with `start_page_failed` and the finding
  `certificate_invalid`. If only the issuer is unknown, it is `not_checked` with that reason.

## Comparison with the previous report (13.3)

`GET /v1/reports/{id}/compare` compares an ended report with the last *completed* one before it. Cancelled and failed
reports are passed over. `previous` is `null` if there is none, or if the website has moved to another host.

Two reports need not have read the same pages, so a difference alone proves nothing:

| Change | The finding is | and |
|---|---|---|
| `new` | only in this report | the previous report had looked at the same place |
| `first_checked` | only in this report | the previous report had not looked there |
| `resolved` | only in the previous report | this report looked there again, or the page no longer exists |
| `not_checked_again` | only in the previous report | this report did not look there |

- A page counts as no longer existing only if this report read everything it found (`all_pages_read`, not `truncated`) and
  no page that answered before failed to answer now, because it might have linked to the missing one.
- The same rule decides whether `added_pages` and `removed_pages` are given or `null` (cannot be told).
- A duplicate title or description is `resolved` only if this report saw the whole website: otherwise the other
  page with the same text may simply not have been read.
- Each list holds the first 200 entries, problems first; `count` is always complete.

The comparison is computed on request and not stored.

## Dashboard (13.3)

**Websites** lists the user's websites with their latest report. The page of a website starts, follows and cancels
reports, and shows overview, changes, findings by group, pages and exports. Its address contains the chosen report
(`?report=…`), so it can be bookmarked. Findings load when a line is opened.

## Metrics (13.3)

`streamscale_site_reports_started_total`, `_site_reports_ended_total{reason}`, `_site_report_steps_total{outcome}` and
`_site_report_duration_seconds` ([phase-11](phase-11.md#extraction-pipeline)), four panels in Grafana dashboard 3, and the alert
`SiteReportsFailing` with a [runbook](phase-11.md#sitereportsfailing).

## How it works

Migration 0015 adds `sites`, `site_reports`, `site_report_pages` and `site_report_findings`. The list of pages is also the list
of work: `pending` → `reading` → final state.

Every API process looks for reports with news every 2 seconds. For each one, a single transaction takes
over finished pages, adds the addresses they link to, and creates the next batch as an ordinary extraction
job (`purpose = 'site_report'`). Address checks, `robots.txt`, website limits, retries and crash recovery are
therefore those of extraction. If dispatching to Kafka fails, the sweeper repeats it.

Report jobs are invisible to the user: they are not in the extraction list, documents or search, and they get no
AI processing. When their pages have been taken over, the sweeper deletes them together with their files.
A cancelled page that a worker is holding is deleted after the worker's lease ends.

Failed pages of a report are results, not faults. They create no dead letters and are counted in
`streamscale_site_report_page_attempts_total` instead of the extraction metrics, so they raise no alerts.

For report pages the worker adds facts to the result (`metadata.audit`: title, headings, counts, five security
headers shortened to 200 characters, the certificate's end). It never stores cookies, and addresses of insecure
content are stored without parameters. Ordinary extractions are unchanged. The facts move to
`site_report_pages.facts`; which of them is a finding is decided in one place, `internal/sites/checks.go`. Each address
also counts the pages that link to it and remembers the first 10.

Deleting a website or an account deletes its reports and stops running ones.

## Upgrading

`make up` applies migration 0015 and updates the services. Update the extraction worker before anyone starts a
report: an older worker records no facts, so nothing is checked, and it sends failed pages to the dead letters.

## Duration

100 pages that answer in 200 ms take 27 s with one extraction worker and 21 s with three; a small user job started meanwhile
took 2–3 s instead of 0.25 s. Conditions and raw numbers: [benchmarks/phase-13-reports.md](benchmarks/phase-13-reports.md).

## Acceptance review (spec §5)

Reviewed 2026-12-16. Every check ran locally, with fixture websites. Live on the Compose stack since the same day (a report of an unreachable address was tried there); not yet run in CI.

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | Every reachable page up to the limit, none outside the website | **Met** | 13.1 "reads the whole website once and only the website", "page limit" |
| 2 | Every fault found; a faultless page has no findings | **Met** | 13.2 "every fault is found, where it is", "a faultless website has no findings" |
| 3 | A killed worker or API loses and repeats no page | **Met** | Worker killed (SIGKILL) in the middle of a report: all 30 pages read. API: 15 steps cut off in the database at random moments, also between commit and dispatch: all 100 pages read, each requested exactly once. A page that a killed worker was reading is requested again, but appears once |
| 4 | `robots.txt`, private-address block and website limits hold, redirects included | **Met** | 13.3 "a redirect does not lead a report to private or forbidden addresses" (this found and fixed a gap: redirects ignored `robots.txt`); limits: egress proxy tests, and the measured times |
| 5 | Endless links end at the limits with a notice | **Met** | endless calendar (`truncated`) and endless website (`page_limit`); dashboard tests check both notices |
| 6 | Users cannot see each other's websites or reports | **Met** | every route answers 404 to another user, the comparison and export included |
| 7 | Existing suites pass; lists, search and documents unchanged | **Met** | suites below; a report leaves the user's lists, search and documents empty |
| 8 | Time for 100 pages and its effect on a parallel job | **Met** | [phase-13-reports.md](benchmarks/phase-13-reports.md) |

Suites, 2026-12-16: Go unit tests, lint, staticcheck, chart and monitoring rule checks, secret scan; worker (243 unit, 17
integration), dashboard (98), and the complete end-to-end suites of the API (482 s) and the processor (193 s) pass.

### Found and corrected in 13.3

- With several workers, StreamScale's own per-website limit made pages count as failed; they are now read later.
- Redirects to addresses that `robots.txt` forbids were followed, in reports and in ordinary extractions.
- A website whose start page failed showed "0 problems" in the first version of the dashboard; it now shows no numbers.

### Carried forward

- Reports share the extraction queue with user jobs. If many users run reports, give them their own topic or workers.
- Pages rendered in the browser: an address that a script moves to is checked against `robots.txt` only afterwards (since 2026-12-17). The browser has
  opened it by then, but its content is not used.
