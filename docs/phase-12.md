# Phase 12 — Production readiness

Specification, decisions and milestones: [specs/phase-12-spec.md](specs/phase-12-spec.md).
Milestones: 12.1 (several copies, secure connections), 12.2 (CI/CD), 12.3 (Kubernetes), 12.4 (load and failure
tests), 12.5 (backups, guides, acceptance review below). What is open: [status table](../README.md#status).

## Several stream processors

Any number of processors can run; up to 3 do work at once (the partitions of `events`). Finished
windows are computed from the stored events, by one processor at a time, so the totals do not depend
on how many run or restart ([phase-3.md](phase-3.md)). Late events are now added to their windows; before,
they were dropped.

Migration 0013 adds an index on `events (ts)` and the table `analytics_window_state`. Creating the index
blocks event writes until it is done.

## Database outages

When PostgreSQL is unavailable (down, starting, out of connections or disk, timing out), or refuses the
processor (wrong password, missing database, table or permission), the processor waits and tries again, at most 10 seconds apart. Offsets are not committed, so events stay in Kafka.
Before, valid events went to `events.dlq` after 3 quick attempts.

- An event goes to the DLQ only if it is invalid, if PostgreSQL rejects its data, or if it keeps failing for
  another reason while the database answers.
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
  Redis, Kafka, object store and monitoring images, are pinned by digest.
- Our services run as non-root with numeric user IDs, a read-only file system, no capabilities
  (the renderer keeps `SYS_CHROOT` for the browser sandbox) and memory and process limits. Every
  image of ours except PostgreSQL has a health check; Compose checks PostgreSQL itself.
- The dashboard finds the API through `DASHBOARD_API_URL` and takes its DNS server from the container.
- PostgreSQL, Redis, Kafka and the processor's and generator's health ports are published on 127.0.0.1
  only. The dashboard (3000) and API (8082) are unchanged.
- PostgreSQL and the object store still start as root in Compose.

## CI/CD

| Workflow | Runs on | Contents |
|---|---|---|
| `checks.yml` | every push and pull request | gofmt, `go vet`, staticcheck, ruff, mypy, type checks, unit tests of all services, monitoring checks, Helm chart (lint, schemas, production guard, the release's digest file), backup and restore-retry tests, workflow lint |
| `verify.yml` | pull requests, Mondays, by hand | end-to-end and integration suites, the whole system on a temporary k3s cluster (`local.sh up`, then `tests.sh smoke`), govulncheck, pip-audit, npm audit, secret scan of the history, CodeQL, build and Trivy scan of every image |
| `release.yml` | `main` | both of the above, then publishing |
| `deploy.yml` | by hand, from `main` | checks the signatures of a version, then deploys. **No cluster exists, so it stops there with an error.** |

Most steps are `make` targets, so they run the same way on a Mac: `make lint`, `audit`, `scan-secrets`,
`scan-images [NAME=egress-proxy]`, `workflow-lint`. CodeQL runs only on GitHub, and
always over all code, also for a pull request.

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

**Kafka, Redis and the object store** run as our own small images (`infrastructure/docker/{kafka,redis,objectstore}`):
the upstream image pinned by digest, plus the Alpine updates. They are scanned and published like the others.
Versions since 2026-12-11: Kafka 4.3.2 (was 3.8.0), versitygw 1.12.0 (was 1.0.13), Redis unchanged at 7.4.12.
Since 2026-12-16 versitygw is compiled from its released source with our Go version: the released program contains seven
known Go vulnerabilities, and there is no newer release yet.
The tests use `confluent-local:8.3.3` (was 7.6.1, Kafka 3.6), and the secure-connection and topic tests use
`apache/kafka:4.3.2` directly. On 2026-12-11 `kafka-go` (writer and
consumer group with commits) and `confluent-kafka` (idempotent producer, consumer group) were also checked by hand
against the `streamscale-kafka:4.3.2` image.

**Kafka 4 needs the 12.2 builds of the Go services.** Services built before 12.2 use `kafka-go` 0.4.47, which
creates topics with a request version that Kafka 4 removed: at startup they wait for their topics until they give up,
and keep restarting. Update the services first (or together, as `make up` does), then Kafka. On 2026-12-11 the live
stack was switched to Kafka 4.3.2 with 12.1 services, the processor stopped, and Kafka was put back on 3.8.0 within a
minute; no event was lost. The 12.2 upgrade to `kafka-go` 0.4.51 already fixed this: it agrees on the request
version with the broker. `pkg/ktopic` now also uses `kafka.Client`, like the rest of the code, and
`TestEnsureTopicsOnKafka` runs topic creation against Kafka 3.8.0 and 4.3.2. At 08:21 UTC the same day the live stack moved to the 12.2 builds
and Kafka 4.3.2 together: no restarts or errors, all consumer lags 0, and every one-minute analytics window matched
its stored events. The extraction renderer followed at 08:26, once old rollback images had freed disk space. Kafka's `metadata.version` stays `3.8-IV0`, so going back to 3.8.0 stays possible until it is raised.

**Upgrading Kafka on an existing volume:** tested on 2026-12-11 on a separate test volume: Kafka 4.3.2 started on
3.8 data with every message, and 3.8.0 started again afterwards with the messages and consumer offsets written
by 4.3.2. This works because the cluster's `metadata.version` stays at 3.8 until someone raises it with
`kafka-features.sh upgrade`; after that, going back is no longer possible.

**Monitoring images** (optional, on 127.0.0.1 only) are pinned by digest at their current releases and do
not block builds: no Grafana release is free of known vulnerabilities. Scanned on 2026-12-11:

| Image | Fixable critical/high left |
|---|---|
| Grafana 13.0.2 (Alpine updates, unused Elasticsearch plugin removed, plugin downloads off) | 1 critical, 39 high, all in Grafana's own program |
| Prometheus 3.16.0, Alertmanager 0.35.1 | 1 high each (`golang.org/x/net`) |
| Tempo 2.10.11 | 2 high; Tempo 3 changes the storage design, so not adopted |
| Redis exporter 1.99.0, Kafka exporter 1.12.0 | 1 high each (`klauspost/compress`) |
| OpenTelemetry Collector 0.167.0, PostgreSQL exporter 0.21.1 | none |

The collector's core build no longer includes the `attributes` processor; URLs are now removed from traces with
`transform` (checked: a span sent with `url.full` reached Tempo without it). Prometheus 3, Alertmanager 0.35 and
Grafana 13 were started with the provisioned rules (20), dashboards (8) and data sources on 2026-12-11.

**Permissions.** Workflow tokens are read-only, except in the two publishing jobs of `release.yml`. Actions are
pinned by commit, and Dependabot proposes updates weekly, a week after each release.

### Before the first release

These change GitHub, so each needs the owner's approval:

1. *Done 2026-12-15:* push the branch and open a pull request
   ([LumeshC/streamscale#2](https://github.com/LumeshC/streamscale/pull/2)), the first real run of the workflows.
2. *Done 2026-12-15:* protect `main`: changes only through pull requests (no approvals needed, as there is one
   maintainer); `Checks passed` and `Verification passed` required on an up-to-date branch; no force pushes or deletion;
   also for administrators.
3. Create the environments `staging` and `production`, both only from `main`, with the owner as required
   reviewer for `production`. Without this, GitHub creates them unprotected on first use.
4. Turn on Dependabot alerts and security updates, and require actions pinned by commit.
5. *Done 2026-12-18 ([P0-4](p0-release.md)):* merge. `release.yml` then publishes the first images. New packages on a personal account start private;
   make each one public in its package settings.

## Kubernetes

One Helm chart, [`infrastructure/helm/streamscale`](../infrastructure/helm/streamscale), with
[`values-local.yaml`](../infrastructure/helm/streamscale/values-local.yaml) for the local test cluster and
[`values-production.yaml`](../infrastructure/helm/streamscale/values-production.yaml) as the template for a real one.
Compose stays the development setup.

**Local cluster (decision D1).** A Colima VM of its own, `streamscale-k8s` (k3s, 4 CPUs, 6 GB, 40 GB disk), with
KEDA 2.21.1. It does not share anything with the Compose VM: its own images, volumes and data.

```bash
infrastructure/k8s/local.sh up       # start the VM and KEDA, build the images in it, deploy
infrastructure/k8s/local.sh status
kubectl --context colima-streamscale-k8s -n streamscale port-forward svc/ss-dashboard 3000:8080
infrastructure/k8s/local.sh stop     # data stays on the VM's disk
```

`deploy` creates the namespaces, random secrets (once, never printed, labelled `local-only`), and the
renderer's seccomp profile on the node, then runs `helm upgrade --install --wait`. kubectl 1.37.4 and Helm 4.3.3
come from Homebrew. Colima's k3s has no ingress controller, so the local values turn the Ingress off.

| Workload | Copies (local) | Scales on |
|---|---|---|
| analytics-api, dashboard | 2–4 (2–3, 2) | CPU (HPA) |
| stream-processor | 1–3 | Kafka lag on `events` (KEDA) |
| extraction-pages (`EXTRACTION_WORKLOADS=web`) | 1–6 (1–3) | Kafka lag on `extraction.jobs`/`.retry`, unfinished sources in PostgreSQL (KEDA) |
| extraction-documents (`EXTRACTION_WORKLOADS=documents`) | 0–3 (0–2) | Kafka lag on `extraction.documents`/`.retry` (KEDA), 2 GiB memory limit |
| extraction-renderer | 1–3 (1–2) | CPU and memory (HPA) |
| egress-proxy | 2 | fixed |
| intelligence-worker | 0–1 | fixed, off unless `config.ai.ollamaUrl` is set |
| event-generator | 1 (local only) | fixed; the production guard refuses it |
| migrations, topics, bucket | Jobs | — |

- **Scaling.** The chart refuses a maximum above the topic's partitions. Scale-down waits 5 minutes after the
  last signal and removes one copy per minute; scale-up adds up to two copies every 30 s. A topic nobody has
  read yet counts all its messages as lag, so the document workers start from zero.
- **Setup jobs.** `MIGRATE_ONLY=true` makes the processor image apply the migrations and exit (the processors
  still migrate at start, under the existing lock). Job names carry a hash of their whole pod template: a second
  deploy with the same values leaves them alone, and a changed job runs again under a new name. The jobs are not
  Helm hooks, so `helm --wait` does not wait for them; the workloads retry until the jobs are done.
- **Separate pools.** Renderers and document workers have a lower priority class (`preemptionPolicy: Never`),
  their own quota, and `pools.heavy` node selectors and tolerations for a cluster with a separate node pool.
  On the one-node local cluster only the priority and quota take effect.
- **Pod security.** The `streamscale` namespace enforces the *restricted* standard. The renderer runs in
  `streamscale-renderer` at *baseline*: Chromium's sandbox needs `CAP_SYS_CHROOT` and a Localhost seccomp profile
  that allows user namespaces, both outside *restricted*. Everything runs as non-root with a read-only root
  filesystem, except Kafka, whose image writes its configuration at start. Each workload has its own service
  account, without an API token.
- **Network.** Both namespaces deny all traffic by default. The chart lists every allowed connection once
  (from, to, port) and writes the rule on both ends. Only the egress proxy reaches the internet, and never the
  private ranges; the AI worker reaches only `networkPolicy.modelServer`; KEDA reads Kafka and PostgreSQL;
  the ingress controller reaches only the dashboard.
- **Secrets.** Every password and key comes from an existing Secret (`streamscale-database`, `streamscale-redis`,
  `streamscale-s3`, optional Kafka login and API keys). Values files hold none.
- **Production.** `environment: production` (the default) refuses the built-in infrastructure, images without
  digests, an insecure session cookie, the event generator, a missing TLS secret, and the secrets created by
  `local.sh` or the Compose development keys. PostgreSQL, Kafka, Redis and S3 are external there.
- **Availability.** Rolling updates never go below the wanted copies; the API, dashboard and egress proxy keep
  one copy through voluntary disruptions; extraction workers get 3 (pages) and 5 (documents) minutes to finish
  their job when stopped.

### Checked on the local cluster (2026-12-11)

- **Deploy.** All 68 objects accepted by a server-side dry run; the only Pod Security warning is the renderer's
  `SYS_CHROOT` (expected, *baseline* namespace). The three setup jobs finished in 4 s, 17 s and 4 s. A second
  deploy with the same values changed no workload and restarted no pod.
- **Production guard.** A production dry run against the cluster was refused because its secrets came from
  `local.sh`; each guard (built-in infrastructure, insecure cookie, event generator, no TLS secret, no digests,
  no Kafka address, maximum above partitions) was refused with its own message.
- **Pipeline.** Generated events were stored and windowed with lag 0; two pages extracted through the renderer
  and egress proxy in about 6 s each.
- **Network.** From a page worker: Kafka, PostgreSQL, egress proxy and renderer reachable; the internet
  (example.com, 1.1.1.1) and the API refused. From the renderer: only the egress proxy. From the `default`
  namespace: PostgreSQL, Kafka, Redis and the dashboard refused. (kube-router rejects instead of dropping.)
- **Scaling, measured.** With the egress proxy stopped and 300 page sources queued, page workers went from 1 to
  3 within about 20 s. The stream processor, scaled to 3 by a paused-traffic backlog, came back to 1 in two steps
  (23:01:37, 23:02:29). The document worker started from 0 on first deploy and stopped again after about 5
  minutes. In the final run the 300 sources finished about 2 minutes after the proxy came back, and the page
  workers went 3 → 2 → 1 about 4 and 5 minutes after the queue emptied.

The scaling runs found three extraction-worker bugs, which affect Compose as well and are fixed:

1. The readiness check used the work loop's PostgreSQL connection from another thread. Under frequent probes
   two workers failed with `OutOfOrderTransactionNesting` and hung, while `/healthz` still passed. Readiness
   now has its own connection, and `/healthz` fails when the work loop has been silent for two leases (600 s),
   so a hung worker is restarted.
2. A partition paused for a retry that is not due stayed paused when a rebalance gave it back to the same
   worker (librdkafka keeps the pause; the worker had forgotten it). Every assigned partition is now resumed.
3. Sessions of deleted pods stayed open in PostgreSQL inside a transaction, holding a source's row lock for 40
   minutes; every later claim of that source waited. Worker sessions now set `lock_timeout=30s` and
   `idle_in_transaction_session_timeout=60s`, and PostgreSQL uses TCP keepalives, in the chart and in
   Compose.

After the fixes the same run (proxy stopped for 4 minutes, 300 sources) finished every source, with no lock
waits, no idle transactions and no dependency errors in the worker logs.

## Load and failure tests

Run against the local test cluster only; they stop databases and kill pods.

```bash
infrastructure/k8s/local.sh up               # the chart with values-local.yaml (testing.enabled)
infrastructure/k8s/tests.sh load             # about 15 minutes
infrastructure/k8s/tests.sh failure          # about 45 minutes; or name tests: failure kafka network
infrastructure/k8s/tests.sh smoke            # about 5 minutes; CI runs it on a temporary cluster
```

- **Tools.** [`loadtest/`](../loadtest) is a Go command that runs in the cluster (`ss-loadtest` pod). It
  sends events to Kafka, submits extraction jobs through the API as a signed-in test user, measures
  API latency, and checks results in PostgreSQL: every accepted event stored exactly once, every
  finished 1-minute window equal to the stored events of its minute, and every job finished with one
  result per succeeded source and no missing objects. A run's events belong to users derived from the
  run ID, so they are found through the `(user_id, ts)` index.
- **Fixture pages.** `testing.enabled` adds the e2e fixture server as `fixtures.test` at a fixed
  ClusterIP that the egress proxy may reach (`EGRESS_ALLOW_CIDRS`, exactly that address), and network
  rules for the loadtest pod. The production guard refuses it. `tests.sh setup` creates the test user;
  its random password exists only in the Secret `streamscale-loadtest`.
- **Results.** One JSON line per test in `docs/benchmarks/phase-12-load.jsonl` and
  `phase-12-failure.jsonl`, with the environment and peak CPU and memory per component;
  summaries in [benchmarks/phase-12-load.md](benchmarks/phase-12-load.md) and
  [benchmarks/phase-12-failure.md](benchmarks/phase-12-failure.md).

**Bug found: deadlocks between extraction workers (fixed by migration 0014).** A worker saving a
result inserts rows that reference the job, which takes a key-share lock on the job row, and then
`extraction_recompute_job` locked the same row `FOR UPDATE`. Two workers finishing pages of the same
job each held the first lock and waited for the second; PostgreSQL aborted one after 1 s, and that
worker backed off 10 s. In the load test 6 workers were 5 times slower than 1 (5.2 against 24.7
pages/s; 74 deadlocks in 30 minutes). The function now locks `FOR NO KEY UPDATE`, which still runs
one recompute per job at a time but does not conflict with key-share locks: 1, 3 and 6 workers then
gave 24.2, 41.7 and 33.2 pages/s with no deadlocks. `TestRecomputeJobDoesNotDeadlock` reproduces
the interleaving against real PostgreSQL and checks that the old lock deadlocks and the new one does
not. This also probably explains Phase 7's "3 workers slower than 1". The live Compose stack has the
fix since 2026-12-14.

## Backups (12.5)

Daily backups of PostgreSQL and the object store, with checksums, retention (7 daily, 4 weekly) and a
daily restore check; a timed restore drill. Everything is in the [backup guide](guides/backup.md).

- **The same scripts everywhere** ([`files/backup/`](../infrastructure/helm/streamscale/files/backup)):
  `backup-db.sh` dumps the database and, in the same snapshot, counts every table's rows and lists
  every object key the database references; `objects.py` copies the bucket, writes `SHA256SUMS`, prunes,
  and restores objects; `restore-check.sh` restores into a given database and compares;
  `restore-local.sh` runs that against a PostgreSQL started inside the container; `restore-db.sh`
  replaces a real database.
- **Compose:** `make backup`, `make restore-check`, `make backup-prune`, to `~/streamscale-backups/compose`.
- **Kubernetes:** `backup.enabled` adds a volume, the CronJobs `ss-backup` and `ss-restore-check` (the
  latter without any network access), network rules, and service accounts.
  `infrastructure/k8s/backup.sh now | check | restore STAMP --yes-replace-data | drill`.

Found while building it:

- The first version listed only objects in `extraction_objects`; result files are referenced from
  `extraction_results` (`result_object_key` and others). The list now covers every `*_object_key` column.
- A new pod's network rules take a few seconds in kube-router, so the first connection was refused;
  the scripts wait up to 2 minutes for the database.

Checked:

- Compose live stack: backup 20 s (4.6 million rows, 52 objects); restore check 41 s, all tables and objects equal.
- A copy with a changed object, one with a wrong row count, and one missing a referenced object each
  failed the restore check with the reason; a restore with another client connected was refused.
- The Compose restore commands of the guide, run against throwaway containers on their own network:
  stray data gone, every table equal, 52 objects back.
- Test cluster: backup 60 s (2.7 million rows, 15,203 objects); restore check 11 s.
- **Restore drill:** both data volumes deleted, restored and verified; **RTO 72 s** from the loss to the
  service back ([backup guide](guides/backup.md#restore-drill)). RPO 24 hours. Repeated on 2026-12-16 with more data
  (2.9 million rows, 17,225 objects) after the restore script changed: passed, RTO 102 s.
- A restore that fails and is repeated brings every application back with its earlier copies
  (2026-12-16, test cluster and an empty one; before, the repeated one left those without KEDA at 0).

## Acceptance review (spec §9)

As of 2026-12-16. Since then the first release was published (0.12.7, 2026-12-18), and its signed images ran on the local
cluster ([P0-4](p0-release.md)); points 1 and 7 were still waiting for that.

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | One command deploys the whole system to an empty local cluster from versioned images; a second run changes nothing | **Partly** | `local.sh up` deployed everything to a new, empty cluster (2026-12-16; the Helm release was ready in 21 s), and a second deploy left all 86 objects unchanged. CI repeats this on a temporary cluster. The images are built in the VM and tagged `local`: published, versioned images do not exist until the first release (needs your approval) |
| 2 | Non-root, limits and health checks; no secret in an image, the chart or the repository | **Met** | chart: restricted pod security, read-only roots, limits, probes; renderer and Kafka exceptions documented. Secret scans of the history and of every image pass. In Compose, PostgreSQL and the object store still start as root |
| 3 | Workers scale with backlog within limits; per-site limits hold with several workers and proxies | **Met** | scaling runs on the cluster (12.3), `TestConnectionLimitAcrossProxies` |
| 4 | Several processors produce the same windows as one | **Met** | `TestWindowsFromEvents`; load tests with 3 processors checked every window |
| 5 | Every failure in §6 tested, with recovery and consistency | **Met** | [phase-12-failure.md](benchmarks/phase-12-failure.md): 11 tests, all events stored once, windows equal, jobs complete; includes workers killed in mid-attempt and open connections cut |
| 6 | Network policies shown to block | **Met** | 12.3 checks from a page worker, the renderer and another namespace |
| 7 | CI runs every stage; fixable critical or high vulnerabilities block a release | **Partly** | all 37 checks passed on GitHub (2026-12-15, `db8e3b4`). The Helm chart check and the temporary cluster were added on 2026-12-16 and have passed on GitHub since. No release has been published yet, so the last step is unproven |
| 8 | Load results measured, reproducible and complete | **Met** | [phase-12-load.md](benchmarks/phase-12-load.md), commands and raw JSON lines |
| 9 | A backup restored and verified; RPO and measured RTO documented | **Met** | restore drills: RTO 72 s and 102 s, RPO 24 h ([backup guide](guides/backup.md#restore-drill)) |
| 10 | Deployment, security, operations and incident guides; `make up` works; earlier suites pass | **Met, one check left** | [guides](guides/); every suite passes (below). `make up` was not run again: it rebuilds and restarts the live stack. The Compose file validates, and the live stack runs |

Earlier test suites, 2026-12-14: Go unit tests (33 packages, uncached), staticcheck, lint, monitoring checks,
workflow lint, secret scan, worker (205), renderer (17), intelligence (84), dashboard (75), the Go e2e suites
(processor, API, proxy), `TestExtractionPipeline` (7 min), and the worker (11) and AI (7) integration tests.

### Carried forward

- ~~The first release~~: published 2026-12-18 ([P0-4](p0-release.md)). The environments are still missing (see "Before the first release").
- A real cluster for `deploy.yml`; backups copied off-site there.
- ~~Least-privilege database roles~~ ([P0-3](p0-roles.md)); a syscall filter for the parsers.

## Tests

| Test | Shows |
|---|---|
| `TestWindowsFromEvents` | 3 concurrent processors store the same windows as the single in-memory engine; late events, deleted raw events and a 3-day stop |
| `TestProcessorsSurviveDatabaseOutage` | 2 processors, PostgreSQL frozen for 20 s, one processor stopped: 1,200 of 1,200 events stored and counted once, none in the DLQ |
| `TestProcessorWaitsForRejectedLogin` | the database password changes while events arrive: they wait in Kafka, all are stored once it is right again, none in the DLQ |
| `test_restore_retry.py` | `backup.sh` against a simulated cluster: copies after a failed, a repeated and an abandoned restore |
| `make chart-check` | chart lint and schemas, the release's digest file, and each refusal of the production guard |
| `tests.sh smoke` | events, extraction, network policies, an unchanged second deploy, backup, failed and repeated restore |
| `TestConnectionLimitAcrossProxies` | 3 proxies never exceed 2 connections; slots of a dead proxy expire; behaviour without Redis |
| `TestRecomputeJobDoesNotDeadlock` | two workers finishing sources of one job: the old job lock deadlocks, migration 0014 does not |
| worker unit tests (205) | include a stalled work loop failing `/healthz` and partitions resumed after a rebalance |
| `TestSecureConnections` | Kafka with TLS and SCRAM, Redis with TLS and password; wrong passwords and plain connections are refused |

The hardened Compose setup was also run on 2026-12-10 as a separate project: all services healthy, 3
processors with windows equal to the stored events, and PDF, DOCX, XLSX, ZIP, image, CSV, HTML and
browser-rendered pages extracted. The Python workers' TLS and login were checked by hand against
the same kind of servers; only their settings have automated tests.
