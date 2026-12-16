# Phase 14 — Visitor tracking: specification

Status: **decisions V1–V10 approved 2026-12-16; revised the same day for a cookie and countries; 14.1 to 14.4 implemented and [reviewed](../phase-14.md#acceptance-review-spec-5)**
Implementer: Claude Code, milestone by milestone (14.1 → 14.4), each reviewed before the next.
Needs: the `sites` table of [Phase 13](phase-13-spec.md).

**Goal:** the owner of a website adds one line to its pages. StreamScale then shows real page views and
visitors for that website, to that owner only.

## 0. Decisions (approved 2026-12-16)

| # | Question | Decision | Consequence |
|---|---|---|---|
| V1 | How are visitors recognised? | **With a cookie** on the visited website | Returning visitors are possible. Many countries require consent (V8). |
| V2 | What happens to the generated test data? | **Kept, but separate:** named *Demo analytics* and shown to admins only | Regular users see only their own websites. Changes today's rule that every user sees the same analytics. |
| V3 | Countries? | **Yes** (V9) | The collector needs a location database that someone updates. |
| V4 | How long is data kept? | **Single visits 7 days, daily totals 13 months** | Older periods show daily totals only. |
| V5 | Sales and payments? | **Not in Phase 14; only page views and named actions** (such as "signed up") | A browser script can be faked, so it must not be a source for revenue. That needs a server-side connection. |
| V6 | Where does it run? | **Built and tested locally; hosting is a separate approval** | Until it has a public HTTPS address, no real website can use it. |
| V7 | Who gets an account? | **Admins create accounts, as today** | No public sign-up. |
| V8 | Before a visitor agrees to the cookie? | **Page views are counted without a cookie or any other identifier** | *Visitors* covers only those who agreed; *page views* covers everyone. |
| V9 | Which location database? | **DB-IP Country Lite** (CC BY 4.0, monthly, no account) | Pages that show countries need a link to DB-IP.com. The file is not in the repository. |
| V10 | Are visitor hashes kept longer, to count visitors per month? | **No: deleted with the single visits after 7 days** | Exact visitors for a day and for periods within the last 7 days; none per month. |

## 1. Survey

**Reused:** Kafka, the stream processor's consuming, outage and dead-letter handling, the cleanup
pattern of event retention, accounts and per-owner access, the dashboard's charts.

**Why the existing analytics cannot simply be filled with real visits:**

| # | Finding | Where |
|---|---|---|
| G1 | Nothing accepts events from outside; only the generator writes to Kafka | — |
| G2 | Events and windows have no website or owner: all numbers are system-wide | `events`, `metrics_windows`, Redis keys |
| G3 | `user_id` must be a UUID and `region` is required; neither exists for a visit | `pkg/event` |
| G4 | Raw events are deleted after 2 days on the live system | `EVENTS_RETENTION_DAYS` |

So visits get **their own topic and tables**. The event pipeline and its numbers stay unchanged.

## 2. How it works

```
website page ── script ──▶ collector ──▶ Kafka site.events ──▶ stream-processor ──▶ PostgreSQL
                          (public)                             (second consumer)
owner ──▶ dashboard ──▶ analytics-api ──▶ PostgreSQL
```

**Script.** `<script defer src="https://HOST/s.js" data-site="KEY"></script>`, a few kilobytes, no
dependencies. It sends a page view, also on navigation inside single-page apps, and
`streamscale("signed-up")` for named actions. It never disturbs the page if StreamScale cannot be reached.
It removes parameters (except `utm_*`) and the path of the referring address before sending anything.

**Cookie and consent.** Nothing is stored in the browser until the website says that the visitor agreed:
`streamscale.consent(true)`, called by its consent banner, or `data-consent="granted"` on the line for websites
that need no consent. Then the script sets the cookie `_streamscale` for the website's own host: a random number, 13 months,
not renewed. `streamscale.consent(false)` deletes it. Without consent a page view has no visitor.

**Collector.** A new small Go service, separate from the API because it is open to everyone:
it has no access to accounts or sessions.

- `POST /collect`, at most 4 KB, answers `204` whether or not the visit is counted, so it reveals nothing.
- The site key is public by nature. A visit counts only if the page's host matches the website; this stops
  mistakes, not deliberate forgery, and the guide says so.
- Limits per address and per website; known bots, and browsers that send *Do Not Track* or *Global Privacy
  Control*, are not counted.
- The time is the collector's, not the browser's.
- It knows no websites: it passes on every well-formed key, and the processor drops keys that do not exist, are switched
  off or do not match the host. So the collector needs no database, and an outage of PostgreSQL loses no visit.
- If Kafka is unavailable, visits wait briefly in memory; beyond that they are lost and counted in a metric.

**Visitor.** The collector replaces the cookie's number with a hash of it and the site key. So the number itself is not
stored, and the same person has different hashes on two websites.

**Country.** Looked up from the IP address in the collector's own copy of the database. The address is used only for this
and for the limits, in memory; it is never stored, logged or sent to Kafka. Without the file, countries are unknown.

**Processing.** The processor stores visits in batches. The event ID from the collector makes repeated
delivery harmless. A day's totals are computed when the day ends in the website's time zone; if
late visits arrive, for example after an outage, that day is computed again.

## 3. What the owner sees

Per website and period: page views, visitors, returning visitors, pages, entry pages, referring websites, campaigns
(`utm_*`), countries, device type, browser, named actions, and visitors in the last 5 minutes.

Stored per visit: time, path **without parameters** (except `utm_*`), referring host, device type,
browser family, country, named action, visitor hash. Not stored: IP address, full browser string, full
referring address, anything typed on the page.

*Visitors* are exact for each day, and for a period within the last 7 days. For longer periods the dashboard shows visitors
per day and their daily average, never a total: adding up the days would count the same person several times.

*Returning visitors* are stored as a daily total, so they remain after the hashes are deleted: a visitor is new on the day
the cookie was set, and returning on every later day. For this the script also says whether it has just set the cookie (14.2).

## 4. Data and API

| Object | Contents |
|---|---|
| `sites` (extended) | site key, time zone, tracking on or off, last visit received (14.1) |
| `site_events` | single visits; deleted after V4's period |
| `site_daily` | totals per website, day and dimension; at most 1,000 entries per dimension, the rest as *other* |
| Kafka `site.events`, `site.events.dlq` | 3 partitions, by website |

| Method | Route | |
|---|---|---|
| PATCH | `/v1/sites/{id}` | time zone, tracking on or off, new key |
| GET | `/v1/sites/{id}/installation` | the line to add, and whether visits arrive |
| GET | `/v1/sites/{id}/stats?from=&to=` | totals and daily series |
| GET | `/v1/sites/{id}/stats/{dimension}` | pages, entry-pages, referrers, sources, mediums, campaigns, countries, devices, browsers, actions |
| DELETE | `/v1/sites/{id}/stats` | delete the collected data |

Deleting a website or its owner deletes all its visits and totals.

**Dashboard:** each website from Phase 13 gets a second tab, *Visitors*, with installation steps until the
first visit arrives.

## 5. Milestones and acceptance

| Milestone | Contents |
|---|---|
| 14.1 | site keys and settings (migration 0016), collector, countries, script with consent, limits |
| 14.2 | visit tables (migration 0017), processing, daily totals, retention, deletion, stats API |
| 14.3 | dashboard, installation steps, *Demo analytics* for admins (V2) |
| 14.4 | Helm chart, network rules, load and failure tests, privacy guide, acceptance review |

1. On a fixture website in a real browser, the numbers shown equal the visits made, by page, referrer and action.
2. Repeated delivery, a processor restart and a 5-minute PostgreSQL outage change no number.
3. No IP address, full browser string, cookie value or page parameter (except `utm_*`) appears in PostgreSQL, Kafka, Redis or logs;
   no cookie is set before consent.
4. Users see only their own websites; a wrong key or host changes nobody's numbers.
5. A flood against the collector does not slow down sign-in or the dashboard.
6. With StreamScale stopped, the fixture website works without visible errors.
7. The demo pipeline's numbers and suites are unchanged.
8. Throughput and memory of the collector are measured and documented.

## 6. Risks and what is outside this phase

- **Law.** The visitor hash is personal data in many countries, and the cookie usually needs consent. What exactly is
  needed, also for counting without a cookie, depends on the country and the website. The guide says what is collected; the owner decides,
  with legal advice where needed.
- **Accuracy.** Ad blockers hide visits, only visitors who agreed are counted as visitors, Safari deletes
  cookies set by scripts after about 7 days (so its users return as new visitors), and forged visits are possible. Numbers will differ from other tools.
- **Hosting.** A public address, domain, certificate, production cluster and backups elsewhere cost money
  and need a separate decision. Phase 12 was tested only on a local cluster.
- **Capacity.** The local Docker disk has about 8 GB free (2026-12-16), so expected visits and storage were measured in
  14.2: at most a few hundred MB per website ([phase-14](../phase-14.md#storage-and-speed-measured-2026-12-16)), so V4 stays.
