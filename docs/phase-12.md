# Phase 12 — Production readiness

Specification, decisions and milestones: [specs/phase-12-spec.md](specs/phase-12-spec.md).
Done: **12.1**, **12.2** (the workflows are written; see "Before the first release"). Not done: Kubernetes
(12.3), load and failure tests (12.4), backups (12.5).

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

## CI/CD

| Workflow | Runs on | Contents |
|---|---|---|
| `checks.yml` | every push and pull request | gofmt, `go vet`, staticcheck, ruff, mypy, type checks, unit tests of all services, monitoring checks, workflow lint |
| `verify.yml` | pull requests, Mondays, by hand | end-to-end and integration suites, govulncheck, pip-audit, npm audit, secret scan of the history, CodeQL, build and Trivy scan of every image |
| `release.yml` | `main` | both of the above, then publishing |
| `deploy.yml` | by hand, from `main` | checks the signatures of a version, then deploys. **No cluster exists, so it stops there with an error.** |

Most steps are `make` targets, so they run the same way on a Mac: `make lint`, `audit`, `scan-secrets`,
`scan-images [NAME=egress-proxy]`, `workflow-lint`. CodeQL runs only on GitHub.

**Publishing.** Each image is built on an amd64 and an arm64 machine and pushed without a tag. It is
scanned, and only when all images pass are they signed and tagged `ghcr.io/lumeshc/streamscale/<name>:0.12.<run>`.
There is no `latest`. Every image carries an SBOM and build provenance. Signing is keyless: there is no
key to keep, and the signature names this repository's `release.yml` on `main`, recorded in Sigstore's public
log. `infrastructure/images.json` lists the images. To check one:

```bash
cosign verify ghcr.io/lumeshc/streamscale/analytics-api:0.12.1 --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity https://github.com/LumeshC/streamscale/.github/workflows/release.yml@refs/heads/main
```

**Vulnerabilities.** A build fails on:

- images: critical or high, with a fix available (also secrets found in an image);
- npm: critical or high, with a fix; CodeQL: rated 7.0 or higher;
- Go: any with a fix that our code reaches; Python: any with a fix (these tools give no severity).

Exceptions go in `infrastructure/security/exceptions.yaml` with a reason and an expiry date at most 90 days
ahead. There are none now. `.gitleaksignore` lists one false alarm, a made-up key in a unit test.

Our images install the security updates released since their base image, so two builds of one commit can
differ. Deployments therefore use digests.

`go-redis` stays at 9.17.3: compiling 9.24.1 needs 1.5 GB of memory instead of 0.5 GB, which made image builds
fail in a 4 GB Docker VM.

**Not covered:** the Kafka, Redis, object store and monitoring images are other projects' builds and do not
block ours. On 2026-12-10 the Kafka 3.8.0, Redis 7.4.12 and versitygw 1.0.13 images had fixable critical or
high findings. Choosing their versions is part of 12.3.

**Permissions.** Workflow tokens are read-only, except in the two publishing jobs of `release.yml`. Actions are
pinned by commit, and Dependabot proposes updates weekly, a week after each release.

### Before the first release

These change GitHub, so each needs the owner's approval:

1. Push the branch and open a pull request. This is the first real run of the workflows.
2. Protect `main`: changes only through pull requests (no approvals needed, as there is one
   maintainer); `Checks passed` and `Verification passed` required on an up-to-date branch; no force pushes or deletion;
   also for administrators.
3. Create the environments `staging` and `production`, both only from `main`, with the owner as required
   reviewer for `production`. Without this, GitHub creates them unprotected on first use.
4. Turn on Dependabot alerts and security updates, and require actions pinned by commit.
5. Merge. `release.yml` then publishes the first images. New packages on a personal account start private;
   make each one public in its package settings.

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
