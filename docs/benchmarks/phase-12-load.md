# Phase 12.4 — load tests on the local cluster

Measured 2026-12-12 on the local test cluster. Every figure comes from
[`phase-12-load.jsonl`](phase-12-load.jsonl), one JSON object per test, written by
`infrastructure/k8s/tests.sh load`. **These numbers describe one laptop, not a production cluster.**
Extraction uses local fixture pages only, never external websites.

## Environment

| | |
|---|---|
| Host | Apple M5, 10 CPUs, 16 GiB, macOS |
| Cluster | Colima VM `streamscale-k8s`: k3s v1.35.0, **4 CPUs, 6 GB**, one node. Every pod shares those 4 CPUs: PostgreSQL, Kafka (one broker), Redis, the object store, the services, the fixture server and the load generator |
| Other load | The Compose stack ran in a separate 2-CPU VM on the same Mac |
| Code | commit `d516df3` plus the 12.4 changes (migration 0014 for the extraction runs) |
| Settings | `values-local.yaml`; the event generator was stopped during the tests; the fixture host `fixtures.test` has a per-site limit of 200 requests/s and 32 connections (real websites keep 5/s and 2) |
| Resources | `kubectl top` (metrics-server) every 5 s; it reports averages over about 15 s, so short tests have only 2–3 samples and their peaks are approximate |

Reproduce: `infrastructure/k8s/local.sh up`, then `infrastructure/k8s/tests.sh load` (about 15 minutes).

## Events: Kafka, processing and database writes

The load tool sends events to the `events` topic (3 partitions, batches of 200, 4 producers, acks
from all replicas), then waits until every event is stored in PostgreSQL and checks that each
finished 1-minute window equals the stored events of its minute.

| Test | Sent | Kafka accepted | Batch ack p50 / p95 / p99 | All stored after | Stored per s | Event → stored p50 / p95 / p99 | Windows |
|---|---:|---:|---|---:|---:|---|---|
| Burst, 1 processor | 100,000 | 274,866/s | 2.1 / 3.7 / 8.9 ms | 53.1 s | 1,885 | 26.6 / 50.1 / 52.2 s | all equal |
| Burst, 3 processors | 100,000 | 189,990/s | 2.7 / 6.4 / 13.9 ms | 25.5 s | 3,921 | 11.6 / 23.0 / 24.5 s | all equal |
| Steady 1,000/s for 120 s, 1 processor | 120,000 | 1,002/s | 2.1 / 2.9 / 11.0 ms | 119.9 s | 1,001 | 66 / 150 / 785 ms | — |

- Every event was stored exactly once in all three tests; none went to the dead-letter queue.
- In a burst, Kafka accepts events far faster than they are stored. The latency is the time the
  events waited in Kafka, not processing time.
- 3 processors stored 2.1 times as fast as 1. Peak CPU during the 3-processor burst: processors
  774m, PostgreSQL 857m, Kafka 351m, 2.2 CPUs in total.
- At 1,000 events/s, one processor keeps up with a p99 under 1 s, using about 0.2 CPU (PostgreSQL
  0.18, Kafka 0.13).

## API latency

GET requests to the dashboard's read endpoints (`/metrics/overview`, `/metrics/events?interval=1m`,
`/metrics/regions`, `/metrics/revenue`, `/metrics/event-types`, `/v1/extractions`) from N clients for
60 s, signed in as a test user. The API had 3 copies.

| Clients | Requests/s | p50 | p95 | p99 | Errors |
|---:|---:|---:|---:|---:|---:|
| 8 | 5,532 | 1.2 ms | 3.1 ms | 4.8 ms | 0 of 331,925 |
| 32 | 5,265 | 5.2 ms | 13.8 ms | 21.3 ms | 0 of 316,118 |

The slowest endpoint was `/metrics/revenue` (p99 6.2 ms at 8 clients, 28.9 ms at 32). With 32
clients throughput did not grow and latency rose about 4 times: the node's CPUs were saturated, with
PostgreSQL at 2.2 CPUs and the API at 0.85.

## Extraction: 1, 3 and 6 page workers

300 fixture pages (`article.html` with unique query strings) in 3 jobs of 100, static fetch. The path:
API → PostgreSQL → Kafka → worker → egress proxy → fixture server → parser → object store and
PostgreSQL. A 50-page warm-up is not recorded. Workers were pinned with KEDA's `paused-replicas`.

| Workers | Succeeded | Pages/s | Submit → done p50 / p95 / p99 | Attempts |
|---:|---:|---:|---|---:|
| 1 | 300 / 300 | 24.2 | 5.9 / 11.7 / 12.2 s | 300 |
| 3 | 300 / 300 | 41.7 | 3.5 / 6.6 / 7.0 s | 300 |
| 6 | 300 / 300 | 33.2 | 5.1 / 8.2 / 8.6 s | 300 |

- Each page was attempted once, and every result row points to stored objects.
- 6 workers were slower than 3. Workers alone peaked at about 1 CPU, and the whole node at 1.2 or
  more, on a 4-CPU node; this run does not show the cause.
- **Before migration 0014** ([`phase-12-load-before-0014.jsonl`](phase-12-load-before-0014.jsonl)) the same
  test gave 24.7, 19.6 and 5.2 pages/s. Workers finishing pages of the same job deadlocked in
  PostgreSQL (74 deadlocks in 30 minutes), and each deadlock cost the worker a 10 s back-off. This
  probably explains Phase 7's "3 workers slower than 1" as well. See phase-12.md.

## Browser rendering

40 pages of `spa.html` with `render: always`, 3 page workers; each renderer copy renders 2 pages at a
time.

| Renderers | Succeeded | Pages/s | Submit → done p50 / p95 / p99 |
|---:|---:|---:|---|
| 1 | 40 / 40 | 3.2 | 6.4 / 11.3 / 12.2 s |
| 2 | 40 / 40 | 4.0 | 5.0 / 9.5 / 10.1 s |

A second renderer added 24%. Each test lasted only 10–12 s, so its resource samples are rough.
