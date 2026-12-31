# Phase 14: visitor tracking

The owner of a website adds one line to its pages; StreamScale counts its page views and visitors.
Specification: [phase-14-spec](specs/phase-14-spec.md). [Acceptance review](#acceptance-review-spec-5).
No real website can use it before StreamScale has a public HTTPS address.

For website owners: [guide to visitor tracking and privacy](guides/visitor-tracking.md).

## Settings of a website (14.1)

```
PATCH /v1/sites/{site_id}                name, time_zone, tracking (on/off), new_key
GET   /v1/sites/{site_id}/installation   the line to add, and when the last visit arrived
```

Migrations 0016 and 0017. The key is public: everybody can read it in the website's pages. It says which website a visit
belongs to; it protects nothing. After `new_key` visits with the old key no longer count, and everybody
counts as a different visitor from then on.

## On the website

`snippet` of the installation:

```html
<script defer src="https://HOST/s.js" data-site="KEY"></script>
```

| What | How |
|---|---|
| Page view | by itself, also when a single-page app changes the path |
| Named action | `streamscale("signed-up")`, at most 50 characters |
| The visitor agreed to the cookie | `streamscale.consent(true)`, called by the website's consent banner |
| The visitor withdrew that | `streamscale.consent(false)` |
| The website needs no consent | `data-consent="granted"` in the line |

A website that calls `streamscale(…)` also adds `call_snippet` before its first call. Otherwise the call is an
error if the script has not loaded, for example when StreamScale cannot be reached.

**Without consent nothing is stored in the browser** and a visit has no visitor. With consent there is one cookie,
`_streamscale`: a random number for this host only, 395 days, not renewed. Do Not Track and Global Privacy Control
switch counting off altogether.

A website with a Content Security Policy must allow the collector's address in `script-src` and `connect-src`.

## The collector

A Go service of its own (`collector/`), because it is open to everyone. It has no database and no access to accounts.

| Stored per visit | Never sent on, stored or logged |
|---|---|
| time (the collector's), path, referring host, `utm_source`, `utm_medium`, `utm_campaign`, device type, browser family, country, action, hash of the cookie and the site key, whether the visitor came from outside the website, whether the cookie was just set | IP address, browser string, cookie value, other page parameters, the referring page's path |

Paths are kept as they are. If a website puts personal data in its paths (`/users/jane@example.com`), it ends up in the statistics.

- `POST /collect` always answers 204, so it reveals nothing. What became of a visit is in the metric
  `streamscale_collector_requests_total{outcome}`: `accepted`, `invalid`, `bot`, `opted_out`, `address_limited`, `site_limited`, `queue_full`.
- A visit must come from a page of the host it names (the browser's `Origin`). This stops mistakes, not forgery.
- It does not know which websites exist. The processor drops unknown keys, switched-off websites and wrong hosts.
- While Kafka is unavailable, up to 20,000 visits wait for at most 60 s. Beyond that they are lost: `streamscale_collector_visits_lost_total`.
- The limits are per collector process; with several, each has its own.

| Variable | Default | |
|---|---|---|
| `COLLECTOR_PUBLIC_URL` (API) | Compose: `http://localhost:8084` | where websites reach the collector; empty: no snippet |
| `COLLECTOR_TRUSTED_PROXIES` | none | CIDRs of your reverse proxies. **Behind a proxy this must be set:** otherwise all visitors share one address, one limit and one country |
| `COLLECTOR_ADDRESS_RPS`, `_BURST` | 10, 60 | per IPv4 address or IPv6 /64 |
| `COLLECTOR_SITE_RPS`, `_BURST` | 200, 1000 | per website |
| `COLLECTOR_SPIKE_VISITS` | 300 | per hour from one network, and at least half: a notice for the owner ([P2-6](p2-6-visitor-limits.md)) |
| `COLLECTOR_COUNTRY_DB` | none | path of the MMDB file |
| `COLLECTOR_COUNTRY_DB_URL` | none | the collector downloads that file itself every month; `{month}` stands for `2026-12` |
| `COLLECTOR_DRAIN_S` | 0, chart: 5 | seconds of answering after the signal to stop, so that updates lose no visit |

## Statistics (14.2)

```
GET    /v1/sites/{site_id}/stats?from=2026-12-01&to=2026-12-16       totals, every day, visitors of the last 5 minutes
GET    /v1/sites/{site_id}/stats/{dimension}?from=&to=&limit=10      pages, entry-pages, referrers, sources, mediums,
                                                                     campaigns, countries, devices, browsers, actions
DELETE /v1/sites/{site_id}/stats                                     all visits and totals; the website stays
```

Days are those of the website's time zone. Without `from` and `to`: the last 7 days. At most 400 days.

| Period | Numbers |
|---|---|
| within the last 7 days, today included | live, from single visits; somebody who came on three days is one visitor |
| longer or older | from daily totals, for today about a minute old; `visitors` is null and `visitors_per_day` the average, because visitors of different days cannot be told apart any more. Days before the first one with statistics do not lower the average |

- **Visitors** are those who agreed to the cookie. **Returning** visitors have a cookie from before the period.
- **Entry pages and referrers** count page views that came from outside the website. An empty referrer: the browser named none.
- A new **time zone** moves the days of the last 6 days; older totals keep their old days.
- Deleting the website or its owner's account deletes all of this too. Backups keep it until they are deleted themselves.

## Dashboard (14.3)

*Websites* is the start page. Every website has two pages: *Report* (Phase 13) and *Visitors* (`/websites/{id}/visitors`).

- **Until the first visit** *Visitors* shows the line to add, how consent works, and how to count actions. It looks for
  the first visit every 5 seconds and then changes to the statistics by itself.
- **Afterwards:** page views, visitors, returning visitors and visitors of the last 5 minutes; page views and visitors per day
  as chart or table; pages, referring websites, countries, devices, browsers, campaigns and actions. Today, 7, 30, 90 days or
  13 months; the address keeps the choice (`?days=30`). The numbers are renewed every 30 to 60 seconds.
- **Settings:** time zone, counting on or off, new key, deleting the statistics, and the code for the website again.

The former *Analytics* page shows generated test events. It is now called **Demo analytics** (`/demo-analytics`) and is **for admins only**
(V2). The API enforces it too, since 1.11.0: `/v1/demo/*` (then `/metrics/*`, `/errors` and `/anomalies`) answers 403 to the sessions and
keys of other users. Service keys (`EXTRACTION_API_KEYS`) still work there, because only the operator can create them.

## How visits are stored (14.2)

The stream processor has a second consumer for `site.events`, apart from the one for the demo events: neither waits for the other.

- Visits are stored in batches of up to 500. The event ID is the primary key, so a repeated delivery changes nothing.
- While PostgreSQL is unavailable visits wait in Kafka, at most 3 days and 1 GiB per partition (Compose: 0.5 GB), about 3 million visits per GiB. What cannot be read, or what a working
  database refuses, goes to `site.events.dlq` (6 days). The same one can
  be there twice if a processor stops at that moment.
- A changed day is computed again from its visits, at most once a minute. So late visits need no special treatment.
- Per day and dimension the 1,000 most viewed values are kept by name, the rest as one number.
- A visit that is more than 5 days late is dropped: its day may already be partly deleted.

| Variable | Default | |
|---|---|---|
| `SITE_VISITS_RETENTION_DAYS` (processor **and** API, same value) | 7 | days of single visits with the visitor hashes, today included; 3 to 90 |
| `SITE_TOTALS_RETENTION_MONTHS` (processor) | 13 | months of daily totals; 4 to 120 |
| `SITE_VISITS_PER_DAY` (processor) | 500000 | visits stored per website and day (UTC); the others are dropped; 0 = no limit |

Metrics: `streamscale_site_visits_total{outcome}` (`stored`, `duplicate`, `unknown_key`, `switched_off`, `other_host`, `too_late`, `daily_limit`,
`malformed`, `failed`), `streamscale_site_visits_waiting`, `streamscale_site_totals_runs_total{outcome}`,
`streamscale_site_day_compute_seconds`, `streamscale_site_retention_deleted_total{kind}`.

## Storage and speed (measured 2026-12-16)

Generated visits in a throwaway PostgreSQL on the development machine: 3,000 different pages, 300 referring websites, one visitor for
about four visits. `VISITS_PER_DAY=100000 go test ./stream-processor/e2e -run TestSiteVisitsStorage -v` repeats it.

| One website with | 1,000 visits a day | 100,000 visits a day |
|---|---|---|
| a single visit, with indexes | 283 bytes | 252 bytes |
| daily totals per day | 0.29 MB | 0.58 MB |
| computing a day | 0.02 s | 0.79 s |
| → single visits of 7 days (calculated) | 2 MB | 176 MB |
| → totals of 13 months (calculated) | 115 MB | 230 MB |

Storing: about 42,000 visits a second in batches of 500, without Kafka. With 700,000 stored visits of one website the API answered in
0.2 to 0.6 s. The totals grow with the number of different pages and referrers a day, not with the visits; a website with 50
pages needs far less than 115 MB.

**So 7 days and 13 months (V4) fit:** the local disk has 5.5 GB free, and one website needs at most a few hundred MB.

## Kubernetes and monitoring (14.4)

- **Chart:** `workloads.collector`, off unless turned on ([how](guides/deployment.md#visitor-tracking)). Its own host name and
  Ingress with only `/s.js` and `/collect`, 2 to 4 copies, a CPU limit. It can reach Kafka and the egress proxy, nothing else.
  Production refuses it without its host, TLS secret and trusted proxies.
- **Stream processor:** KEDA also scales it on waiting visits (`visitsLagThreshold`).
- **Monitoring:** Grafana dashboard 9 and the alerts `VisitsLost`, `VisitsWaiting`, `VisitsFlood`, `VisitsRefused`, `VisitTotalsFailing` and
  `CountryDatabaseOld`, each with a [runbook](phase-11.md#visitslost).
- **Load and failure tests:** [results](benchmarks/phase-14-visits.md). One collector took at least 42,500 visits a second with at most 79 MiB
  of memory; outages of Kafka (25 s) and PostgreSQL (5 min), killed processors and collectors lost nothing.

## Countries

`make country-db` downloads DB-IP Country Lite (about 4 MB, unpacked 8 MB) to `geo/`, which is not part of the repository. There is a
new one every month; the collector takes it within seconds, without a restart. In Kubernetes every collector downloads it itself. Without the file
countries are unknown.

The data is **IP Geolocation by [DB-IP](https://db-ip.com)**, licence CC BY 4.0. Every page that shows countries must carry
that link; the *Visitors* page does.

## Known limits

- Visitor numbers cover only people who agreed. Safari deletes cookies set by scripts after about 7 days, so its users
  then count as new.
- `www.example.com` and `example.com` count as one website, but each has its own cookie.
- iPads that ask for desktop pages count as desktop Safari.
- **A flood uses up the website's day.** Since 2026-12-17 at most 500,000 visits are stored per website and day (UTC), about 140 MB (calculated from the
  measured size); before, a flood could fill the disk. But the limit cannot tell false visits from real ones: once it is reached, the rest of the day
  is missing from that website's statistics, and its *Visitors* page says so. Other websites are not affected.
- A collector that is killed without warning loses what it had not yet passed on, usually under a second of visits.

## Acceptance review (spec §5)

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | In a real browser the numbers shown equal the visits made, by page, referrer and action | **Met** | e2e `phase 14.2`: Chromium as six people, API numbers equal; 14.3 by hand in the dashboard |
| 2 | Repeated delivery, a processor restart and a 5-minute PostgreSQL outage change no number | **Met** | `TestSiteVisits`; [cluster tests](benchmarks/phase-14-visits.md#failures) |
| 3 | No IP address, full browser string, cookie value or page parameter in PostgreSQL, Kafka, Redis or logs; no cookie before consent | **Met** | [search in the cluster](benchmarks/phase-14-visits.md#what-is-kept-of-a-visitor), e2e `phase 14.1` and `14.2`. An ingress controller in front may log addresses; the guides say so |
| 4 | Users see only their own websites; a wrong key or host changes nobody's numbers | **Met** | e2e `phase 14.1` and `14.2`, `TestSiteVisits`, flood with made-up keys |
| 5 | A flood does not slow down sign-in or the dashboard | **Met, with a note** | no errors; sign-in p95 0.12 s instead of 0.06 s, API p95 at most 4.3 ms instead of 1 ms. Measurable, not noticeable ([floods](benchmarks/phase-14-visits.md#floods)) |
| 6 | With StreamScale stopped the website works without visible errors | **Met** | e2e `phase 14.1` |
| 7 | The demo pipeline's numbers and suites are unchanged | **Met** | all earlier suites pass; the smoke test counts the demo events as before |
| 8 | Throughput and memory of the collector measured and documented | **Met** | [results](benchmarks/phase-14-visits.md#throughput-and-memory-of-one-collector) |

**Not tested:** an ingress controller with TLS in front of the collector, and a real website on the internet. Both need a public address (V6).

## Tests

| Suite | Covers |
|---|---|
| `collector` unit (`-race`) | what is kept of a message; valid, invalid and refused messages; limits per address, network and website, and their memory; proxies; browser families and bots; Kafka outages of 40 s and 2 min, and stopping with and without Kafka; a broken or newer country file |
| e2e `phase 14.1` | settings, installation and access by another user; a real Chromium visits a website as six different people: the messages in Kafka equal what they did, cookies exist exactly while there is consent, the website works without StreamScale, and no address, parameter, browser string or cookie value is in Kafka or the collector's log |
| `visits` unit (`-race`, 14.2) | unreadable messages; one refused visit does not take the others of its batch with it; waiting for the database; nothing is committed if the processor stops while it waits |
| e2e `TestSiteVisits` | two processors, 1,200 visits of two websites in different time zones, every tenth delivered twice; PostgreSQL away for 5 minutes (`OUTAGE_SECONDS=300`, otherwise 20 s), one processor stopped in the middle; unknown key, wrong host, switched-off website, unreadable and too late visits: every total equals a separate count of the same visits |
| e2e `TestSiteTotalsAndRetention` | days with 23 and 25 hours, late and repeated visits, visits during the computation, 1,300 different pages, and which visits and totals are deleted when |
| e2e `phase 14.2` | the real processor and API: the statistics equal what the browser of 14.1 did; periods, returning visitors, a new time zone, access by another user, deletion of the statistics, the website and the account; nothing that identifies a visitor is in the database or the processor's log |
| e2e `phase 14.3`, `auth` and API unit | demo analytics: 401 without a sign-in, 403 for users and their keys, 200 for admins and service keys |
| `country` and `collector` unit (14.4) | monthly download: not published yet, server down, broken files; connections closed properly when stopping |
| `make chart-check` (14.4) | the collector reaches only Kafka and the proxy, knows no other passwords, and production refuses incomplete settings |
| `tests.sh visits`, `tests.sh smoke` (14.4) | load, floods, failures and privacy in the test cluster; smoke also runs in CI |
| dashboard `phase14.test.tsx` | installation until the first visit, periods, no total of visitors beyond 7 days, values, settings, deletion only after a confirmation, one failing card, another user's website, demo analytics for admins only |

14.3 was also tried by hand on 2026-12-16: the complete Compose stack in a VM of its own, a test website, Chromium on
desktop and phone sizes, light and dark. The first visit replaced the installation steps by itself, and the numbers equalled
what was clicked.

The complete e2e suite needs about 2 GB of memory. Next to a running StreamScale in a 4 GB VM that is too much: on
2026-12-16 the live Kafka was killed for lack of memory during a run and restarted. Use a VM of its own:

```
colima start -p streamscale-test --cpu 4 --memory 5 --disk 30 --activate=false
export DOCKER_HOST=unix://$HOME/.colima/streamscale-test/docker.sock TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock
docker build -t streamscale-postgres:16-pgvector infrastructure/docker/postgres
make test-e2e
```
