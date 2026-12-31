# Phase 15: a website's guide

Specification and decisions: [phase-15-spec](specs/phase-15-spec.md). **15.1, 15.2 and 15.3 are done**
(below). For website owners: [reports](guides/website-reports.md), [reliability](guides/website-reliability.md).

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

- Live on the Compose stack since 2026-12-17. Two real pages were measured there directly with the renderer (example.com 5 s, books.toscrape.com 8 s for
  both devices; renderer peak 679 MiB, no memory kill). A complete report of a real website has not been made yet.
- A worker handles one page at a time, also while it is measured. With a single worker, other extraction jobs wait meanwhile (up to 90 s per
  page at the default). `SITE_REPORT_MEASURED_PAGES=0` avoids that; more workers shorten it.
- Fixed on 2026-12-17, found by the checks on GitHub: each measurement left dead browser processes behind, which counted towards the
  container's process limit (256). With the old image and one simple page the 8th measurement in a row failed; on GitHub one hung
  for 170 s and held up other reports. The renderer's image now starts with `tini`, which clears them (45 measurements in a row, no growth), and the limit
  in Compose is 512, because normal use already peaked at 234. The live stack runs the new renderer image since 2026-12-18.
- In the tests the renderer used up to 639 MiB while measuring (its limit in Compose is 1 GiB). Large pages rendered at the same time need
  more; this was not measured.
- A website whose certificate browsers reject cannot be measured.

## Reliability (15.2)

The owner switches regular checks on for a website (tab **Reliability**, or `PATCH /v1/sites/{id}` with `monitoring: true`); they are
off by default. Then the API process opens the start page every 5 minutes, records outages, and starts a weekly report.

### What a check says

| Result | When |
|---|---|
| Up | the last address, after at most 5 redirects, answers below 400 |
| Down | 404, 410, 5xx and other errors; no answer within 20 s; unknown host; refused or lost connection; endless redirect; expired or wrong certificate; the expected text is missing |
| Unknown | 401, 403, 407 or 429 (the website answers, but not to StreamScale); certificate of an unknown issuer; page longer than 2 MB without the expected text in them; StreamScale's own limits, address rules or connection |

- A failed check is repeated after 20 s. Only the second failure counts.
- If there is no proper answer at all, the reference addresses are asked. If none of them answers, StreamScale itself is offline: unknown.
- Unknown checks count neither as up nor as down. **Uptime = up / (up + down)**, rounded down, so 100 % means no failed check.
- **Expected text** (optional, up to 200 characters): the start page must contain it, its title included. Case and spaces do not matter. It tells a page
  that says "Sorry, out of order" with status 200 from a good one. Text that a script adds later is not seen.
- Times without checks (computer asleep, StreamScale stopped) are gaps. The dashboard shows how many possible checks were not made,
  counted only while the checks were switched on (table `site_watches`). For times before the update to migration 0020 this is known only for the
  checks that were switched on then.
- An outage begins with the first failed check and ends with the next successful one. If more than three checks are missing in between,
  or the checks are switched off, its end is unknown: "at least" is then written before its length.

### The week

Every Monday between 3 and 5 in the website's time zone (always at the same minute for a website) an ordinary report starts, with the
page limit of the last one. If StreamScale is not running then, it starts as soon as it runs again. If a report is already running, it
waits 5 minutes. When it has ended, the last complete week, Monday to Sunday, is compared with the one before:

| Item | Better or worse from (StreamScale's own limits) |
|---|---|
| Uptime | 0.1 percentage points |
| Median answer time | 20 % and 100 ms |
| Main content of the start page visible on a phone | 20 % and 500 ms |
| Findings | one new or resolved |

After the checks are switched on, the first weekly report comes at least a day later.

### How it works

`internal/sites`: `probe.go` (one check), `monitor.go` (the loop), `monitor_store.go` (checks, outages, uptime), `weeks.go` (weekly report), `reliability.go` (API).
Migration 0019 adds `site_monitors`, `site_checks`, `site_outages` and `site_weeks`. Every API process looks for due checks every 5 s and claims them
with `FOR UPDATE SKIP LOCKED`, so a check is made once however many processes run; at most 64 run at a time per process. A check that is running while
the process stops is dropped and leaves a gap.

Checks go through the egress proxy's entrance for visits (port 3129), with the same address rules as every page read, also after a redirect. They
identify themselves as `StreamScaleBot` and send no data. The reference addresses see only that this StreamScale asks for them, and only if a website fails.

| Setting | Default | Meaning |
|---|---|---|
| `SITE_CHECK_INTERVAL_S` | 300 | time between two checks, 60 to 3600 |
| `SITE_CHECK_REFERENCE_URLS` | `https://example.com/,https://www.cloudflare.com/` | asked if a website does not answer |
| `EGRESS_VISIT_PROXY_URL` | set by Compose and Helm | without it there are no checks, and switching them on answers `409 checks_unavailable` |

API: `GET /v1/sites/{id}/reliability?period=24h|7d|30d`, `GET /v1/sites/{id}/weeks`, and `monitoring` in every website (OpenAPI 1.13.0).
Kept: checks 35 days, outages and weekly summaries 13 months. They are deleted with the website or the account.
Metrics: `streamscale_site_checks_total`, `streamscale_site_check_errors_total`, `streamscale_site_checks_overdue`; alert
[SiteChecksStopped](phase-11.md#sitechecksstopped).

### Upgrading to 15.2

Database migration 0019 (stream-processor), then API, then dashboard. Nothing else changes. Nothing is checked until an owner switches it on.

### Tests of 15.2

| Where | What |
|---|---|
| API unit | every result through a proxy with real TLS: certificates, redirects, cookies, refusals, time-outs, own connection lost, proxy gone; week limits; time zones and daylight saving; states |
| e2e `phase 15.2` | off by default; other users; two API processes check once; outage begins and ends; refusal, redirect to a private address, pause and own lost connection are no outage; switched off during an outage; deletion; one weekly report also after a restart, its numbers, time zone change, waiting for a running report |
| Monitoring | the alert fires after 15 minutes and not while catching up |
| Dashboard | switching on, outages, gaps, weekly summaries, texts, warnings in the list and on the report |

Run on 2026-12-17 in the test VM: Go unit tests, lint, staticcheck, chart and monitoring checks, dashboard 125, and the complete end-to-end suites of
the API (549 s and 53 s) and the processor (251 s) pass. Single checks of real websites through the egress proxy (example.com, github.com,
books.toscrape.com, an unknown host, certificates of badssl.com) gave the right results.

### Known limits of 15.2

- Live on the Compose stack since 2026-12-17. No website has been watched for days, and no weekly report has come at its real time; the tests set the date.
- All checks come from one place. A problem of only some visitors or countries is not seen, and while this computer sleeps nothing is checked.
- Only the start page is checked. An error page with status 200 counts as up unless the owner has set an expected text.
- Outages are shown in the dashboard only (decision A3); nobody is called.
- With one process, 64 checks at a time and the longest possible check (two attempts of 20 s and 20 s between them, while the reference addresses answer at once),
  about 320 websites that are all down fit into 5 minutes. This is calculated, not measured.

## AI guide (15.3)

On an ended report the owner can ask for three things, each only when asked (decision A4). The free local model of
Phase 9 (Ollama, `llama3.2:3b` by default) writes; StreamScale decides what may be said.

| | The model | StreamScale |
|---|---|---|
| **What to do first** | chooses up to 5 findings, orders them, writes why each matters to customers | the findings, their repair steps (`how`, one text per check, written for this phase), severities, counts and example pages |
| **Titles and descriptions** | a title (10 to 60 characters) and a description (70 to 160) for up to 5 pages whose title or description is missing, too long or used twice | picks the pages; marks names and numbers it saw nowhere on the page ("check before using") |
| **Questions** (at most 300 characters) | chooses the finding or fact of the report that answers | tells it in its own words: what was found, where, what to do. If nothing in the report fits: "The report does not say." (before [P1-4](p1-4-ai-quality.md) the model wrote the answer) |

Decisions of 2026-12-18 (C1 to C4): questions are answered from the report only; suggestions may be worded freely (only lengths are enforced, unknown
words are marked); English; an optional one-line description of the business per website (`business`, at most 120 characters), which the plan and the
suggestions use to say why something matters to its customers.

### Checks of every reply

- A schema, then the rules above. A reply that breaks one gets **one** repair request that names the problem; a second failure ends the run as
  `invalid_model_output`. Nothing unchecked is stored.
- A plan names only findings of its report, each once, problems first. Its texts may use only numbers that are in the report, also converted to
  seconds, kilobytes or megabytes and rounded.
- The repair steps are never shown to the model, so it cannot change them.
- Text of the website (titles, headings, the first words of a page) is untrusted. It goes to the model inside `<report>` tags with the
  instruction to ignore instructions in it; the question goes inside `<question>` tags. The dashboard shows all model text as plain text.
- Telephone numbers and e-mail addresses are masked in what the worker now records of a page (its first heading and first 300 characters),
  as in 15.1.

### How it works

- `POST /v1/reports/{id}/guide` (`plan` or `suggestions`) and `POST /v1/reports/{id}/questions`; `GET /v1/reports/{id}/guide` shows the newest of each
  ([OpenAPI](../analytics-api/api/openapi.yaml) 1.15.0). Only the report's owner, only ended reports.
- The API stores the run in `site_guide_runs` (migration 0021) together with everything the model may see. The intelligence worker claims runs
  like its other AI runs: lease, up to 3 attempts with back-off, the daily token limit (`AI_DAILY_TOKEN_LIMIT`), the shared rate limit and
  `ai_usage`. A worker that stops is replaced by the sweeper (every 30 s).
- One plan and one set of suggestions per report and input: asking again returns it, a failed one is made again. A new business line makes them
  "stale" and the next request makes new ones.
- One open question per report; `SITE_GUIDE_QUESTIONS_PER_DAY` (30) per user and UTC day. Plans and suggestions: `SITE_GUIDE_RUNS_PER_DAY` (20)
  made per user and UTC day; one already made is shown again without counting (`429 guide_limit` beyond).
- The intelligence worker takes guidance and document runs in turn, so that an owner does not wait behind a batch of documents.
- Deleted with the report, the website and the account.
- Without the AI service, runs wait; after a minute the dashboard says that the AI has not started yet. Reports are not affected.
- Metrics: `streamscale_ai_runs_total{feature="guide_plan"|"guide_suggestions"|"guide_answer"}` and the other AI metrics.

### Upgrading to 15.3

Stream processor first (migrations 0021 and 0022, additive), then the extraction worker (records heading and first words), the intelligence worker, the API
and the dashboard. Reports made before keep working; their suggestions have only the title and description to go by.

### Tests of 15.3

| Where | What |
|---|---|
| API unit | every check has repair steps; findings summed up by severity and count; the input hash follows the business line; facts keep only what was measured; business line and question checked |
| Intelligence worker unit (`test_guide.py`) | invented finding, wrong order, invented number, too short, repeated finding rejected with one repair request; numbers in seconds allowed; suggestion lengths and unique titles; words to check; answers name facts or say the report does not tell; the fake provider passes its own checks; the runner retries an absent model and fails a bad reply |
| Extraction worker unit | first heading and first words recorded, telephone numbers and e-mail addresses masked |
| e2e `phase 15.3` | plan of `faults.test`: problems first, StreamScale's repair steps, the same plan again without a new run, a new one after the business changed; suggestions keep their lengths; questions answered or not, the daily limit; another user sees nothing; a run whose worker stopped is made again; deleting the website deletes the guidance |
| Dashboard | made only on request; AI text as text (an `<img onerror>` stays text); stale and failed runs; the AI service not answering; words to check; questions and the daily limit; the business line; hidden by an older API |

Run on 2026-12-18 in the test VM: Go unit tests, lint, staticcheck, chart check, extraction worker unit (331), intelligence worker unit (105),
dashboard (135) and its build, the egress proxy tests, and the complete extraction end-to-end suite (612.9 s, 57 subtests) pass. Live on the Compose stack since 2026-12-18.

### Review of 2026-12-18

A review of the whole phase found nothing to fix in 15.1, 15.2 and the gap fixes. Fixed in 15.3 (migration 0022, additive; OpenAPI 1.15.1):

| Found | Now |
|---|---|
| Saving the business line did not offer a new plan until the page was reloaded | the guide is read again at once |
| A refused question was erased from its field | it stays, to be asked again |
| The first word of every suggested description was marked "check before using" | a capital at the start of a text or sentence is not taken for a name |
| Website text could close the `<report>` tag of the prompt | `<`, `>` and `&` in it are sent as JSON escapes |
| Telephone numbers such as "Call us on 030 1234567" or "0161 496 0000" were not masked in the recorded first words | masked as well (runs of 7 digits from a `+` or `0`, otherwise 9) |
| Plans and suggestions had no limit per user, so one user could use up the shared daily token limit | `SITE_GUIDE_RUNS_PER_DAY` |
| Guidance waited until no document run was due | runs are taken in turn |

Seen and left: since the daily visit limit (gap fixes), every stored batch of visits updates its website's row, not only once in 10
seconds; with several stream processors the limit can be passed by a few visits of one batch.

### Known limits of 15.3

- The end-to-end tests use the fake provider. How well `llama3.2:3b` chooses and explains was not measured; a small model's reply is more often
  refused by the checks and then fails after one repair. A larger local model (`AI_TEXT_MODEL`) can be set.
- The checks catch invented findings and numbers, not every wrong statement in words.
- A question cannot be about the page text, by decision C1.

## Gaps closed on 2026-12-17

Known limits of earlier phases that were repaired together. Migration 0020 (additive), OpenAPI 1.14.0.

| Gap | Now |
|---|---|
| `robots.txt`: no wildcards, the first matching rule counted instead of the most specific one, an empty line ended a group (Phase 7) | own reader after RFC 9309, for pages, reports, sitemaps and `Crawl-delay` |
| A broken certificate was reported as "could not connect" and tried again (Phase 13) | errors `certificate_expired`, `certificate_wrong_host`, `certificate_unknown` and `tls_failed`, not repeated. The first two are the new finding `certificate_invalid` (problem); an unknown issuer stays "not checked", because browsers may still accept it |
| An address that a script moves to was not checked against `robots.txt` (Phase 13) | checked; a forbidden page's content is not used |
| A flood of visits could fill the disk (Phase 14) | [`SITE_VISITS_PER_DAY`](phase-14.md#how-visits-are-stored-142), with a notice for the owner |
| "Not made" checks included times when they were switched off (15.2) | only times while they were on |
| An error page with status 200 counted as reachable (15.2) | optional expected text |
| About 80 websites that are all down fit into 5 minutes (15.2) | about 320 (calculated) |

**Upgrading:** stream processor first (migration 0020), then worker, API and dashboard.

Still open, each a project of its own: database accounts with fewer rights per service, and access rules for Kafka; a system call filter for the document
parsers; a separate queue for website reports, so that they do not hold up other extractions; metrics of the host and log search.

**Tests,** 2026-12-17 in the test VM: Go unit tests, lint, staticcheck, chart and monitoring checks, worker unit tests (329), dashboard (127), and the complete
end-to-end suites of the API (757 s and 53 s) and the processor (247 s) pass. New: `gaps_test.go`, `test_robots_rules.py`, `TestSiteVisitsDailyLimit`,
`TestExpectedText`. Live on the Compose stack since 2026-12-17.
