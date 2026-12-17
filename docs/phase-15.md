# Phase 15: a website's guide

Specification and decisions: [phase-15-spec](specs/phase-15-spec.md). **15.1 is done** (below); 15.2 (reliability) and
15.3 (AI guide) follow. For website owners: [guide](guides/website-reports.md).

## More information about the website (15.1)

A [website report](phase-13.md) now also contains:

| Part | `summary` field | Source |
|---|---|---|
| Load time on a phone and a computer | `speed` | the start page and the pages most pages link to, opened in Chromium |
| What customers look for (contact, opening hours, prices, privacy policy …) | `customers` | the HTML of all pages read |
| How the website appears in search results and shared links | `profile` | the start page |

All three are `null` in older reports. While load times are measured, the report has `measuring: true`.

### New checks

| Check | Group | Severity | Found when |
|---|---|---|---|
| `phone_slow`, `desktop_slow` | speed | warning | the largest content is visible after more than 2.5 s |
| `layout_shift` | speed | warning | content moves while loading: CLS above 0.1 on either device |
| `page_heavy` | speed | warning | more than 5 MB transferred |
| `files_missing` | speed | warning | files of the website itself answer 404, 410 or 5xx |
| `script_errors` | speed | info | scripts stop with an error |
| `phone_overflow` | mobile | warning | the page is wider than the phone's screen (not if the viewport tag is missing, which is its own finding) |
| `contact_missing` | customers | warning | no telephone, e-mail, form or contact page on any page read |
| `privacy_missing` | customers | warning | no link to a privacy policy on any page read |
| `text_thin` | search | info | fewer than 50 words |
| `share_image_missing` | search | info | no image declared for shared links |

2.5 s and 0.1 are Google's limits for "good"; 5 MB and 50 words are StreamScale's own.

### What the numbers mean

- Each page is opened **once per device**, with an empty cache and a simulated connection: phone 150 ms and 1.6 Mbit/s, computer
  40 ms and 10 Mbit/s. It is not what real visitors experienced, and the same page varies from one report to the next.
- The computer's processor is not slowed down, so pages with much script may be slower on a cheap phone.
- If StreamScale's own limits kept files away, the measurement is marked `incomplete` and not judged.
- A page that cannot be measured is listed with the reason. It never fails a report and is no finding.
- `not_found` means not on the pages read. `unknown` is the answer if something is recognised by its words and the website
  is not in English, German, French, Spanish, Italian, Portuguese, Dutch or Polish.
- In the comparison, what an older report had not looked at is "checked for the first time", never "new".

### Privacy and safety

- Only *whether* a telephone number, e-mail or postal address is there is stored, and on which page; never the number or address. Addresses of
  files are stored without parameters.
- The measuring browser reaches websites only through the egress proxy, with the same address checks as every page read.
- It uses a second entrance of the proxy (port 3129) with the limits of one browser: 12 connections and 50 requests a second
  per domain (burst 300). With the two connections of ordinary reads, waiting for our own limit would be reported as a slow website.
  One page is measured at a time per renderer.

### How it works

When a report has read its last page, the API adds rows of kind `browser` to the report's list (migration 0018) and sends
them as ordinary extraction jobs with the option `measure`. The worker checks `robots.txt`, reads the page and asks the renderer
(`POST /measure`), which starts a fresh Chromium per device. The numbers go to `site_report_pages.facts`; the checks stay in
`internal/sites/checks.go`, the new summary parts in `insights.go`. Time limit and cancel work as before.

| Setting | Default | Meaning |
|---|---|---|
| `SITE_REPORT_MEASURED_PAGES` | 3 | pages measured per report, 0 to 10; 0 switches it off |
| `RENDER_MEASURE_TIMEOUT_MS` | 45000 | longest time for one device |
| `EGRESS_VISIT_LISTEN_ADDR`, `EGRESS_VISIT_PROXY_URL` | set by Compose and Helm | the proxy's second entrance |

Metrics of the renderer: `streamscale_measure_total`, `streamscale_measure_seconds`.

### Upgrading

Update in this order: database migration 0018 (stream-processor), egress proxy, renderer, extraction worker, API, dashboard. An older worker
rejects jobs with the option `measure`, so the worker must come before the API.

### Tests

| Where | What |
|---|---|
| Renderer, real Chromium | good and faulty pages on both devices, early layout shifts, pages that never finish, go elsewhere or report false numbers |
| Worker unit | customer facts in 8 languages and in an unknown one, no numbers or addresses in the result, only known values from the renderer |
| API unit | every check at its limit, failed and incomplete measurements, nothing claimed for older reports |
| e2e `phase 15.1` | a fixture website with every new fault except `page_heavy`, `text_thin` and `contact_missing` (the last two: `phase 13.2`; `page_heavy`: unit); a page that browsers do not get; comparison with an older report; cancel and time limit while measuring; private addresses refused; neither telephone number, e-mail address nor file parameters in the database |
| Egress proxy e2e | measurements have their own connection slots |
| Dashboard | the new cards, older reports, progress, texts |

Run on 2026-12-17 in the test VM: renderer 28, worker 292 unit and 17 integration, dashboard 117, Go unit tests, lint, staticcheck, chart check,
and the complete end-to-end suites of the API (505 s), the processor (247 s) and the proxy pass.

### Known limits

- Not yet tried on the live stack or on a real website; every number so far comes from small fixture pages.
- A worker handles one page at a time, also while it is measured. With a single worker, other extraction jobs wait meanwhile (up to 90 s per
  page at the default). `SITE_REPORT_MEASURED_PAGES=0` avoids that; more workers shorten it.
- In the tests the renderer used up to 639 MiB while measuring (its limit in Compose is 1 GiB). Large pages rendered at the same time need
  more; this was not measured.
- A website whose certificate browsers reject cannot be measured.
