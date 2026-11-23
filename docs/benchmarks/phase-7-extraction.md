# Phase 7 — extraction measurements (milestone 7.4)

Measured 2026-11-22 at commit `2f101c5` (+ the 7.4 changes). **Local fixture pages
only.** These numbers are not internet throughput and not capacity claims.

## Environment

| | |
|---|---|
| Host | Apple M5, 10 CPUs, 16 GiB, macOS |
| Docker | Colima VM, **2 vCPUs, 4 GiB**, Ubuntu 24.04 |
| Contention | Every container in the test shares those 2 vCPUs: Kafka, PostgreSQL, object store, egress-proxy, renderer, fixture server and 1 or 3 workers. The Compose stack was stopped during the run. |
| Settings | Defaults, except: egress per-domain limit 100 rps / burst 200 (one fixture host); Redis disabled (robots cache in process) |

## End-to-end (`make test-extraction-e2e` stack, `make test-extraction-perf`)

The workload is `article.html` with unique query strings. It goes through the full
path: API → Kafka → worker → robots.txt (cached) → egress-proxy → fixture server →
classification → `news` profile in the parser sandbox → object store + PostgreSQL →
outcome events. A warm-up run is excluded. Raw output:
[`phase-7-extraction.json`](phase-7-extraction.json).

| Metric | 1 worker | 3 workers |
|---|---:|---:|
| Single-URL submit latency p50 / p95 (50 requests) | 8.4 / 13.1 ms | 9.7 / 15.9 ms |
| 100-URL batch submit latency | 33.0 ms | 40.7 ms |
| 100-URL batch: time until every source is terminal | 2.82 s | 5.42 s |
| Throughput (sources / s) | 35.4 | 18.4 |
| Fetch time per source p50 / p95 (worker) | 13 / 14 ms | 18 / 43 ms |
| Extract time per source p50 / p95 (worker, incl. sandbox) | 6 / 6 ms | 9 / 18 ms |
| Source submit → done p50 / p95 | 1.37 / 2.56 s | 4.20 / 5.09 s |
| Sources succeeded | 100 / 100 | 100 / 100 |


**3 workers were slower than 1 here.** Per-source fetch and extract times rose as well,
which fits CPU contention on a 2-vCPU VM shared by all services, but this run does not
prove the cause. The result says nothing about scaling on hardware with spare CPUs.
Scaling should be re-measured in Phase 11/12 on representative infrastructure.

## Microbenchmarks (`make bench-extraction`, host CPU, 3 runs each)

| Benchmark | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| `netguard.NormalizeURL` (mixed URLs incl. IDNA) | 459–526 | 442 | 8 |
| `netguard.Policy.AddrAllowed` | 22.7–25.2 | 0 | 0 |
| egress-proxy dial-time IP check (`Dialer.control`) | 52.1–53.7 | 0 | 0 |
| egress-proxy `DomainOf` (eTLD+1) | 84.5–88.6 | 32 | 0 |

The SSRF checks cost well under a microsecond per URL or connection; they are not a
factor in end-to-end time.

## Reproduce

```bash
make bench-extraction
make test-extraction-perf   # writes docs/benchmarks/phase-7-extraction.json
```
