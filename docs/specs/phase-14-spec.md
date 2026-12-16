# Phase 14 — Visitor tracking: specification

Status: **proposed 2026-12-16; decisions V1–V7 need approval; nothing is implemented**
Implementer: Claude Code, milestone by milestone (14.1 → 14.4), each reviewed before the next.
Needs: the `sites` table of [Phase 13](phase-13-spec.md).

**Goal:** the owner of a website adds one line to its pages. StreamScale then shows real page views and
visitors for that website, to that owner only.

## 0. Decisions to approve

| # | Question | Recommendation | Consequence |
|---|---|---|---|
| V1 | How are visitors recognised? | **Without cookies:** a hash that changes every day | Visitors are counted per day. "Returning visitors" and exact visitors per month are not possible. |
| V2 | What happens to the generated test data? | **Kept, but separate:** named *Demo analytics* and shown to admins only | Regular users see only their own websites. Changes today's rule that every user sees the same analytics. |
| V3 | Countries? | **Later.** It needs a location database from a third party (licence, updates) | Phase 14 shows no countries. |
| V4 | How long is data kept? | **Single visits 30 days, daily totals 25 months** | Older periods show daily totals only. |
| V5 | Sales and payments? | **Not in Phase 14; only page views and named actions** (such as "signed up") | A browser script can be faked, so it must not be a source for revenue. That needs a server-side connection. |
| V6 | Where does it run? | **Built and tested locally; hosting is a separate approval** | Until it has a public HTTPS address, no real website can use it. |
| V7 | Who gets an account? | **Admins create accounts, as today** | No public sign-up. |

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
`streamscale("signed-up")` for named actions. It stores nothing in the browser and never disturbs
the page if StreamScale cannot be reached.

**Collector.** A new small Go service, separate from the API because it is open to everyone:
it has no access to accounts or sessions.

- `POST /collect`, at most 4 KB, answers `204` whether or not the visit is counted, so it reveals nothing.
- The site key is public by nature. A visit counts only if the page's host matches the website; this stops
  mistakes, not deliberate forgery, and the guide says so.
- Limits per address and per website; known bots, and browsers that send *Do Not Track* or *Global Privacy
  Control*, are not counted.
- The time is the collector's, not the browser's.
- If Kafka is unavailable, visits are lost and counted in a metric. There is no second store.

**Visitor hash.** `HMAC(daily secret, site, IP address, browser)`. The secret is random, lives only in
Redis and is deleted after the day, so the hash cannot be traced back later. The IP address is never
stored, logged or sent to Kafka. If Redis loses the secret, that day's visitors are counted too high;
the day is marked.

**Processing.** The processor stores visits in batches. The event ID from the collector makes repeated
delivery harmless. A day's totals are computed when the day ends in the website's time zone; if
late visits arrive, for example after an outage, that day is computed again.

## 3. What the owner sees

Per website and period: page views, visitors per day, pages, entry pages, referring websites, campaigns
(`utm_*`), device type, browser, named actions, and visitors in the last 5 minutes.

Stored per visit: time, path **without parameters** (except `utm_*`), referring host, device type,
browser family, named action, visitor hash. Not stored: IP address, full browser string, full
referring address, anything typed on the page.

For several days, *visitors* is the sum of the daily numbers, and the dashboard labels it that way.

## 4. Data and API

| Object | Contents |
|---|---|
| `sites` (extended) | site key, time zone, tracking on or off, last visit received |
| `site_events` | single visits; deleted after V4's period |
| `site_daily` | totals per website, day and dimension; at most 1,000 entries per dimension, the rest as *other* |
| Kafka `site.events`, `site.events.dlq` | 3 partitions, by website |

| Method | Route | |
|---|---|---|
| PATCH | `/v1/sites/{id}` | time zone, tracking on or off, new key |
| GET | `/v1/sites/{id}/installation` | the line to add, and whether visits arrive |
| GET | `/v1/sites/{id}/stats?from=&to=` | totals and daily series |
| GET | `/v1/sites/{id}/stats/{dimension}` | pages, referrers, campaigns, devices, browsers, actions |
| DELETE | `/v1/sites/{id}/stats` | delete the collected data |

Deleting a website or its owner deletes all its visits and totals.

**Dashboard:** each website from Phase 13 gets a second tab, *Visitors*, with installation steps until the
first visit arrives.

## 5. Milestones and acceptance

| Milestone | Contents |
|---|---|
| 14.1 | migration, site keys, collector, script, limits |
| 14.2 | processing, daily totals, retention, deletion, stats API |
| 14.3 | dashboard, installation steps, *Demo analytics* for admins (V2) |
| 14.4 | Helm chart, network rules, load and failure tests, privacy guide, acceptance review |

1. On a fixture website in a real browser, the numbers shown equal the visits made, by page, referrer and action.
2. Repeated delivery, a processor restart and a 5-minute PostgreSQL outage change no number.
3. No IP address, full browser string or page parameter (except `utm_*`) appears in PostgreSQL, Kafka, Redis or logs.
4. Users see only their own websites; a wrong key or host changes nobody's numbers.
5. A flood against the collector does not slow down sign-in or the dashboard.
6. With StreamScale stopped, the fixture website works without visible errors.
7. The demo pipeline's numbers and suites are unchanged.
8. Throughput and memory of the collector are measured and documented.

## 6. Risks and what is outside this phase

- **Law.** Storing no cookies and no IP addresses reduces what is collected, but whether consent or a notice is
  needed depends on the country and the website. The guide says what is collected; the owner decides,
  with legal advice where needed.
- **Accuracy.** Ad blockers hide visits, people behind one address with the same browser count as one, and forged
  visits are possible. Numbers will differ from other tools.
- **Hosting.** A public address, domain, certificate, production cluster and backups elsewhere cost money
  and need a separate decision. Phase 12 was tested only on a local cluster.
- **Capacity.** The local Docker disk is 85% full (2026-12-16, 5.8 GB free), so expected visits and storage are measured in
  14.2 before V4 is final.
