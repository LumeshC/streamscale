# Phase 12 — Production readiness

Specification, decisions and milestones: [specs/phase-12-spec.md](specs/phase-12-spec.md).
Done: **12.1**. Not done: image publishing and scans (12.2), Kubernetes (12.3), load and failure tests
(12.4), backups (12.5).

## Several stream processors

Any number of processors can run; up to 3 do work at once (the partitions of `events`). Finished
windows are computed from the stored events, by one processor at a time, so the totals do not depend
on how many run or restart ([phase-3.md](phase-3.md)). Late events are now added to their windows; before,
they were dropped.

Migration 0013 adds an index on `events (ts)` and the table `analytics_window_state`. Creating the index
blocks event writes until it is done.

## Database outages

When PostgreSQL is unavailable (down, starting, out of connections or disk, timing out), the processor
waits and tries again, at most 10 seconds apart. Offsets are not committed, so events stay in Kafka.
Before, valid events went to `events.dlq` after 3 quick attempts.

- An event goes to the DLQ only if it is invalid, or keeps failing while the database answers.
- `/metrics`: `streamscale_events_waiting_for_store`; alert `EventsWaitingForDatabase`.
- **Limit:** Kafka keeps events 7 days, or 1 day with event retention on. A longer outage loses events.

## Website limits

`EGRESS_DOMAIN_CONCURRENCY` now counts connections across all proxies. Each connection holds a slot in
Redis that expires after 30 seconds unless its proxy renews it, so a crashed proxy frees its slots.
If Redis is unavailable, each proxy allows one connection per domain. With `REDIS_ENABLED=false` the limit
is per proxy, as before. The request rate (`EGRESS_DOMAIN_RPS`) was already shared.

## Document workers

URLs that look like documents go to their own topics
([extraction/kafka.md](extraction/kafka.md)). Compose runs one kind of worker that reads everything;
separate workers come with Kubernetes. When upgrading, update the workers together with the API: an old
worker does not read the new topics, so documents would wait.

## Secure connections

Off by default. All services read the same variables; wrong or incomplete settings stop the service at
startup.

| Variable | Meaning |
|---|---|
| `KAFKA_TLS`, `KAFKA_TLS_CA_FILE` | `true` for TLS; CA file if the system does not trust the broker's |
| `KAFKA_SASL_MECHANISM`, `KAFKA_SASL_USERNAME`, `KAFKA_SASL_PASSWORD` | `SCRAM-SHA-512`, `SCRAM-SHA-256`, or `PLAIN` (only with TLS) |
| `REDIS_TLS`, `REDIS_TLS_CA_FILE`, `REDIS_USERNAME`, `REDIS_PASSWORD` | the same for Redis |
| `DATABASE_URL` | `sslmode=verify-full&sslrootcert=/path/ca.pem` for PostgreSQL |

## Images and Compose

- Go 1.26, Alpine 3.24, Node 24, nginx 1.30, Python 3.12.16, PostgreSQL 16.16 with pgvector 0.8.7, and
  Playwright 1.65 (a current Chromium for the renderer). Base images of our services, and the PostgreSQL,
  Redis, Kafka and object store images, are pinned by digest. Kafka stays at 3.8.0.
- Our services run as non-root with numeric user IDs, a read-only file system, no capabilities
  (the renderer keeps `SYS_CHROOT` for the browser sandbox) and memory and process limits. Every
  image of ours except PostgreSQL has a health check; Compose checks PostgreSQL itself.
- The dashboard finds the API through `DASHBOARD_API_URL` and takes its DNS server from the container.
- PostgreSQL, Redis, Kafka and the processor's and generator's health ports are published on 127.0.0.1
  only. The dashboard (3000) and API (8082) are unchanged.
- PostgreSQL and the object store still start as root in Compose, and the monitoring images are not pinned
  by digest.

## Tests

| Test | Shows |
|---|---|
| `TestWindowsFromEvents` | 3 concurrent processors store the same windows as the single in-memory engine; late events, deleted raw events and a 3-day stop |
| `TestProcessorsSurviveDatabaseOutage` | 2 processors, PostgreSQL frozen for 20 s, one processor stopped: 1,200 of 1,200 events stored and counted once, none in the DLQ |
| `TestConnectionLimitAcrossProxies` | 3 proxies never exceed 2 connections; slots of a dead proxy expire; behaviour without Redis |
| `TestSecureConnections` | Kafka with TLS and SCRAM, Redis with TLS and password; wrong passwords and plain connections are refused |

The hardened Compose setup was also run on 2026-12-10 as a separate project: all services healthy, 3
processors with windows equal to the stored events, and PDF, DOCX, XLSX, ZIP, image, CSV, HTML and
browser-rendered pages extracted. The Python workers' TLS and login were checked by hand against
the same kind of servers; only their settings have automated tests.
