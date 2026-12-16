# Phase 14.4: load and failure tests of visitor tracking

Measured 2026-12-16, 19:41–20:38 UTC, on the local test cluster. Every figure comes from
[`phase-14-visits.jsonl`](phase-14-visits.jsonl), one JSON object per test, written by
`infrastructure/k8s/tests.sh visits`. **These numbers describe one laptop, not a production cluster.**

| Environment | |
|---|---|
| Host | Apple M5, 10 CPUs, 16 GiB, macOS |
| Cluster | Colima VM `streamscale-k8s`: k3s v1.35.0, **4 CPUs, 6 GB**, one node, shared by every service and the load generator |
| Other load | the Compose stack in a separate 2-CPU VM |
| Code | commit `5762ea0` plus the uncommitted Phase 14 changes |
| Collector | limits as in `values.yaml` (10 visits/s per address, 200/s per website, 1 CPU and 256 MiB per copy) |

Reproduce: `infrastructure/k8s/local.sh up`, then `infrastructure/k8s/tests.sh visits` (about 40 minutes).

## Method

A tool in the cluster sends page views of made-up websites to the collector as a reverse proxy would: each with a random
visitor's address, half of them with a cookie. Not in the path: an ingress controller, TLS and the internet.

Because the collector answers every request the same way, four numbers are compared after each test: what the sender was answered, what the
collector counted as accepted, what is stored in PostgreSQL, and what the API tells the owner (page views and visitors), also from the daily totals.

## Throughput and memory of one collector

| Test | Sent | Answered | p50 / p95 / p99 | Accepted | Stored | Collector CPU | Memory, highest |
|---|---:|---:|---|---:|---:|---:|---:|
| As fast as possible, 64 clients, 200 websites, 60 s | 2,558,484 | 42,518/s | 1.0 / 4.6 / 8.3 ms | 2,556,091 | 2,556,091 | 48 s of CPU time | 56 MiB |
| 500/s for 120 s, 50 websites | 60,001 | 500/s | 0.10 / 0.21 / 0.45 ms | 60,001 | 60,001 | 9 s of CPU time | 56 MiB |

- 42,500/s is a lower bound for one copy: the load generator needed as much CPU as the collector. The 2,393 visits that were not
  accepted went over the limit of a website.
- About 19 µs of CPU time per visit at full speed. The processor stored them almost as fast as they came.
- In no test did a copy use more than 79 MiB.

## Floods

128 clients send as fast as they are answered for 90 s, from 100,000 addresses, to 2 to 3 copies. Meanwhile somebody
signs in every second, 4 clients load the pages of a signed-in user without pause, and another website has 5 visits a second.

| | Without a flood | One website flooded | Made-up keys |
|---|---:|---:|---:|
| Requests to the collector | — | 62,799/s | 44,480/s |
| Of these passed on to Kafka | — | 47,016 of 5.67 million | all 4.01 million |
| Sign-in p50 / p95 | 38 / 60 ms and 49 / 67 ms | 61 / 119 ms | 87 / 123 ms |
| API p95 / p99 | 0.9 / 1.6 ms and 1.0 / 1.7 ms | 2.3 / 4.7 ms | 4.3 / 8.1 ms |
| Failed sign-ins or API requests | 0 | 0 | 0 |
| Other website's visits stored | — | 301 of 301 | 301 of 301 |

The two values without a flood were measured just before each flood. The limits for passing were set before the first run: no errors, API p95 under 100 ms, sign-in p95 under 1 s.

**A flood is measurable but not noticeable:** sign-in took up to twice and the API up to four times as long, still 0.12 s and a few
milliseconds. Here everything shares 4 CPUs, also with the program that makes the flood.

Made-up keys pass the collector, because it does not know which websites exist; the processor drops them. So they could fill Kafka's disk. Since this
test both topics have a size limit (`kafka.visitsRetentionBytes`, 1 GiB per partition; Compose 0.5 GB).

## Failures

| Failure | While | Answered | Failed | Stored once |
|---|---|---:|---:|---:|
| Kafka stopped for 25 s plus its start | 200/s, 1 copy | 24,001 | 0 | 24,001 |
| PostgreSQL stopped for 5 minutes plus its start | 100/s | 36,001 | 0 | 36,001 |
| Stream processors killed twice without warning | 500/s | 30,001 | 0 | 30,001 |
| One of two collectors killed without warning | 200/s, two runs | 12,001 each | 0 | 12,001 each |
| Collector updated, first version, once | 200/s | 18,000 | **1** | 18,000 |
| Collector updated, corrected, four times | 500/s | 90,001 | 0 | 90,001 |

In every test the API's page views and visitors and the daily totals equalled what the visitors' side had sent.

**Fault found and fixed.** During an update single visits got no answer: 1 of 18,001, and in two harder runs (four
updates at 500/s; not in the JSON file) 2 of 90,001 and 3 of 90,001. The error was `EOF`: a stopping collector closed connections that the sender
was just using again. Now it goes on answering for 5 seconds and tells each sender to close the connection itself
(`COLLECTOR_DRAIN_S`). The failed run is still in the JSON file.

**Still possible:** a collector killed without warning loses what it had not yet passed to Kafka. The limit for passing was one second of visits;
in both runs nothing was lost. A Kafka outage of more than a minute loses visits; the collector's unit tests cover that.

## What is kept of a visitor

One visit with an address, a cookie, a browser string and a page parameter that occur nowhere else. Afterwards the test
searches the tables, the Kafka topics, every Redis key and the logs of all services:

| Found in | PostgreSQL | Kafka | Redis | Logs |
|---|---:|---:|---:|---:|
| IP address, cookie value, browser string, page parameter | 0 | 0 | 0 | 0 |
| Path and `utm_source` (must be found, so the search works) | yes | yes | no | no |
