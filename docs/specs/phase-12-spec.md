# Phase 12 — Production Readiness, Cloud and Scalability: specification

Status: **decisions approved; 12.1–12.5 implemented ([phase-12.md](../phase-12.md)); no release yet** · Base: `main` (`0068f6a`), branch
`phase-12-production-readiness`
Implementer: Claude Code, milestone by milestone (12.1 → 12.5), each reviewed before the next.
Services are extended, not rewritten. `make up` (Compose) stays the development setup.

## 0. Decisions (user-approved 2026-12-10)

| # | Decision | Consequence |
|---|---|---|
| D1 | **Local Kubernetes cluster** in its own Colima virtual machine (4 CPUs, 6 GB; first planned with 8), started only when needed | The Compose stack and its data stay separate. kubectl and Helm are installed with Homebrew. The chart takes values for a cloud cluster with managed services, but nothing is tested in a real cloud, and no cloud resources are created. |
| D2 | **Make the stream processor safe to run as several copies** | Finished windows are computed from the stored events, not from one process's memory. |
| D3 | **Publish images from `main`** to `ghcr.io` after tests and scans pass: signed and versioned | The images are public, like the repository. Deployments reference images by digest. |
| D4 | **RPO 24 hours** | Daily database backup plus a copy of the object store, pruned automatically. The RTO target is 1 hour; the measured restore time is reported. |

## 1. Survey (2026-12-10)

**Already in place:** multi-stage builds; non-root users in all services except the dashboard; exact
Python and npm versions; internal-only networks for extraction; a hardened renderer (read-only,
no capabilities except `SYS_CHROOT`, seccomp, memory and process limits); health and readiness
endpoints; metrics in every service; leader locks for the sweeper, cleanup and migrations; a
shared login throttle.

**Problems that block safe scaling or recovery:**

| # | Finding | Where | Fixed in |
|---|---|---|---|
| F1 | With several processors, each overwrites the others' window totals; a restart loses the windows being counted | `store/windows.go`, `analytics/engine.go` | 12.1 |
| F2 | In a PostgreSQL outage, valid events go to `events.dlq` after 3 quick attempts, and there is no command to replay them | `consume/processor.go`, `retry.go` | 12.1 |
| F3 | The per-website connection limit counts per proxy process, so N proxies allow N times the connections | `egress-proxy/.../concurrency.go` | 12.1 |
| F4 | Kafka clients support no TLS or login, Go Redis clients no TLS, and the worker ignores `REDIS_PASSWORD` | all services | 12.1 |
| F5 | One worker type handles small pages and heavy documents alike | `extraction-worker` | 12.1, 12.3 |
| F6 | The dashboard's nginx starts as root and uses Docker's DNS address, which does not exist in Kubernetes | `dashboard/` | 12.1 |
| F7 | Go 1.23 and Alpine 3.20 no longer get security fixes; `postgres:16-alpine`, `redis:7-alpine` and `golang:1.23-alpine` are floating tags | Dockerfiles, Compose | 12.1 |
| F8 | Only the renderer has resource limits | Compose | 12.1 |
| F9 | CI runs no end-to-end, AI worker or security checks and builds no images; `main` is unprotected | `.github/` | 12.2 |
| F10 | No backups exist; no restore has ever been tested | — | 12.5 |

In the Phase 7 measurement, 3 workers were slower than 1 (18 vs 35 sources/s) on 2 CPUs. More
copies only help when there is spare CPU; 12.4 measures this again.

## 2. Service changes (12.1)

- **Windows (F1):** when a window's end plus the allowed lateness has passed, one processor (a row
  lock) computes it from `events` and upserts the same `metrics_windows` row as today. Missed
  windows are caught up after an outage, only as far back as complete raw events still exist, so
  retention can never shrink an existing total. Migration 0013 adds an index on `events (ts)`.
  Real-time figures in Redis are unchanged.
- **Outages (F2):** while PostgreSQL is unavailable the processor waits and retries without committing,
  so events stay in Kafka. Only bad events go to the DLQ. *Changes Phase 2 behaviour.* With event
  retention on, an outage longer than Kafka's 1 day still loses events.
- **Website limits (F3):** connection slots move to Redis with expiring leases, shared by all proxies.
  Without Redis, each proxy falls back to a stricter local limit.
- **Connections (F4):** optional TLS and SASL for Kafka, and TLS and password for Redis, in every
  service. Off by default.
- **Document workers (F5):** new topics `extraction.documents` and `extraction.documents.retry`. The API routes a URL there when its
  file extension or the OCR option marks it as a document. Same worker image; any worker can still
  process any type, so a wrong guess costs only efficiency.
- **Images (F6–F8):** supported Go and Alpine versions, base images pinned by digest, the dashboard as
  non-root with a configurable API address, health checks in every image, and resource limits,
  dropped capabilities and read-only file systems in Compose where the service allows it.

## 3. CI/CD (12.2)

| Stage | Contents |
|---|---|
| Every push | formatting, `go vet`, staticcheck, ruff, mypy, type checks, unit tests for all services including the AI worker, monitoring checks |
| Pull requests | end-to-end suites, `govulncheck`, `pip-audit`, `npm audit`, secret scan, CodeQL, image builds with a Trivy scan, Helm chart validation |
| `main` | the same, then multi-architecture images pushed to `ghcr.io` with an SBOM and a keyless signature |
| Deployment | validation on a temporary cluster in CI, then `staging` and `production` as manual GitHub workflow stages. Production needs approval and has no target until a cluster exists. |

Builds fail on critical or high vulnerabilities that have a fix. Exceptions are listed in a file with
a reason and an expiry date. Dependabot proposes updates; actions are pinned by commit. Workflow
tokens are read-only except in the publish job. Protecting `main` changes the repository's settings,
so it is proposed with the exact settings and applied only on the user's approval.

## 4. Kubernetes (12.3)

One Helm chart, `infrastructure/helm/streamscale`, with values for `local` and `production`.

| Workload | Copies | Scales on |
|---|---|---|
| analytics-api, dashboard | 2+ | CPU |
| stream-processor | 1–3 (partitions of `events`) | Kafka lag |
| extraction-worker (pages) | 1–6 | Kafka lag, pending jobs |
| extraction-worker (documents) | 0–3 | Kafka lag; higher memory limit |
| extraction-renderer | 1–3 | CPU and memory |
| egress-proxy | 2 | fixed |
| intelligence-worker | 0–1 | fixed; optional |
| migrations, topic setup | Helm jobs | — |

- **Autoscaling:** KEDA for lag and pending jobs, HPA for CPU and memory. Copies never exceed
  partitions; scale-down is slow to avoid flapping. Website limits hold however many workers run (F3).
- **Separate pools:** renderers and document workers have their own node selectors, tolerations,
  quotas and priority classes, so they cannot starve the API. On the one-node local cluster
  only limits and priorities take effect.
- **Infrastructure:** single-node PostgreSQL, Kafka, Redis and object store for `local` only.
  `production` requires external endpoints and refuses the built-in ones and development passwords.
- **Security:** the restricted Pod Security standard, with a documented exception for the renderer's
  browser sandbox; one service account per workload without API tokens; default-deny network
  policies, where only the egress proxy reaches the internet (plus the AI worker to its model
  server); TLS at the ingress; secrets from existing Kubernetes Secrets, never in values files.
- **Availability:** rolling updates, disruption budgets, probes, and graceful shutdown times longer
  than one extraction.

## 5. Load tests (12.4)

Event ingestion, Kafka throughput, Go processing, extraction (1, 3 and 6 workers), renderer
concurrency, database writes and API latency. Extraction uses local fixture pages only, never
external websites. Every result is stored in `docs/benchmarks/` with hardware, dataset size,
duration, throughput, p50/p95/p99, error rate and CPU/memory, together with the command that
produced it. The figures describe one laptop, not a production cluster.

## 6. Failure tests (12.4)

Scripted, repeatable, and run only against the test cluster, never against the Compose stack:

| Failure | Must hold afterwards |
|---|---|
| Kafka, PostgreSQL, Redis or object store down, then back | services recover without manual steps; no accepted event or job is lost |
| Worker, processor or renderer killed mid-work | work is retried; results are stored once |
| Network cut between services | same as an outage |
| Duplicate and delayed messages | totals unchanged; windows correct within the allowed lateness |

Each test compares what was sent with what was stored and records the recovery time.

## 7. Backup and recovery (12.5)

- Daily `pg_dump` (custom format) and object-store copy as Kubernetes CronJobs and as `make backup`,
  with checksums and pruning (default: 7 daily, 4 weekly). Compose backups go to a folder on the
  Mac, outside the Docker disk.
- `make restore-check` restores the latest backup into a temporary database and compares counts. One
  full restore drill is run and timed.
- Kafka is not backed up: its messages are short-lived, and unfinished extraction jobs are
  dispatched again from PostgreSQL. Events not yet processed are lost if Kafka's disk is lost.
- Backups contain account and extraction data. The guide covers encrypting and storing them off-site.

## 8. Milestones

| Milestone | Scope |
|---|---|
| **12.1 Scale-safe services and images** | F1–F8 with tests |
| **12.2 CI/CD and supply chain** | pipelines, scans, image publishing, deployment stages |
| **12.3 Kubernetes** | Helm chart, autoscaling, security, local cluster |
| **12.4 Load and failure tests** | measured results and recovery evidence |
| **12.5 Backup, docs, acceptance** | backups, restore drill, guides, architecture diagrams, acceptance review |

Asked for separately when they come up: installing tools and starting the new virtual machine
(12.3), pushing workflows and publishing the first images (12.2), changing GitHub repository settings
(12.2), and restarting the live stack on new images (12.1).

## 9. Acceptance criteria

1. One command deploys the whole system to an empty local cluster from versioned images; a second run
   changes nothing.
2. All containers run as non-root with limits and health checks; no secret is in an image, the chart
   or the repository.
3. Workers scale up with backlog and back down, within their limits, and the per-website limits hold
   with several workers and proxies (tested).
4. Several stream processors produce the same windows as one (tested).
5. Every failure in §6 is tested, with recovery and data consistency shown.
6. Network policies are shown to block what they should.
7. CI runs every stage in §3; known fixable critical or high vulnerabilities block a release.
8. Load results are measured, reproducible and complete; none are estimated.
9. A backup is restored and verified; the RPO and measured RTO are documented.
10. The deployment, security, operations and incident guides are complete; `make up` still works, and
    all earlier test suites pass.

## 10. Out of scope

Real cloud deployment, Terraform, multi-region setups, a service mesh, highly available databases
inside the cluster, and changes to application features.
