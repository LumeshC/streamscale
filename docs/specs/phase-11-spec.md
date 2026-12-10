# Phase 11 — Observability and Monitoring: specification

Status: **decisions approved; implementation milestone by milestone** · Base: branch
`phase-8-dashboard-integration` (`35eea20`)
Implementer: Claude Code, milestone by milestone (11.1 → 11.2 → 11.3), each reviewed before the next.
Existing APIs, health endpoints, log fields and Kafka contracts are extended, not replaced.

## 0. Decisions (user-approved 2026-12-09)

| # | Decision | Consequence |
|---|---|---|
| D1 | **Monitoring stack is an optional Compose profile.** | `make up` is unchanged; `make up-monitoring` adds Prometheus, Alertmanager, Grafana, the OpenTelemetry Collector, Tempo and exporters. Short retention protects the disk: Prometheus 7 days, traces 48 h. Services always expose `/metrics`; they send traces only when `OTEL_ENABLED=true` (set by the profile). |
| D2 | **Grafana Tempo for traces**, fed by an OpenTelemetry Collector. | One UI: dashboards, metrics → traces (exemplars where supported) and log trace IDs → traces. |
| D3 | **Alerts on dashboards only.** | Prometheus alert rules + Alertmanager; firing alerts visible in Grafana and the Alertmanager UI. No external receivers, no credentials. |
| D4 | **Operational hygiene in 11.1.** | `restart: unless-stopped` for long-running services, container log rotation (10 MB × 3), per-event log lines at DEBUG with a periodic INFO summary, and the stopped stream processor restarted so its backlog drains. |

## 1. Survey (2026-12-09)

- No Prometheus metrics or tracing anywhere. JSON logs everywhere (`pkg/logging` in Go,
  `log.py` in the Python services: `time`, `level`, `msg`, `service` + fields).
  `/healthz` and `/readyz` via `pkg/health` (Go) and each Python service's health server.
- `request_id` flows API → Kafka message body/headers → worker logs (the correlation ID).
- The analytics API's public `/metrics/*` routes are business data. **Prometheus endpoints are
  never served on a public API port**: each service exposes `/metrics` on its internal
  health/ops listener (a new internal listener for the analytics API, `API_OPS_ADDR`).
- Found live: the stream processor exited 5 days earlier on a Kafka connection error and stayed
  down (no restart policy) while the generator kept producing (~3.2 M events of lag); its log
  file was 1.3 GB (one INFO line per event); no log rotation; Docker disk at 86 %.

## 2. Metrics (Prometheus)

Conventions: prefix `streamscale_`; base units (`_seconds`, `_bytes`); counters end in
`_total`; histograms with fixed buckets. **Allowed labels** are small closed sets only:
`service`, `topic`, `partition` (≤ partitions), `event_type` (catalog), `outcome`, `status`,
`error_code` and `error_class` (from the error catalog; unknown codes become `other`),
`connector`, `source_type`, `profile`, `render`, `feature`, `provider`, `model`, `route`
(the route **template**, e.g. `/v1/extractions/{job_id}`), `method`, `code` (HTTP status class
or code), `decision` (proxy), `domain_class` is **not** a label. **Never labels**: URLs,
hosts, user IDs, owners, job/source/document IDs, request IDs, raw error messages, emails.
A test enforces the allow-list on every registered metric.

### Event pipeline (stream processor, event generator)

| Metric | Type | Labels |
|---|---|---|
| `streamscale_events_generated_total` | counter | `event_type` |
| `streamscale_events_received_total` | counter | `topic`, `partition` |
| `streamscale_events_processed_total` | counter | `event_type`, `outcome` (inserted, duplicate, invalid) |
| `streamscale_events_failed_total` | counter | `error_class` |
| `streamscale_event_processing_seconds` | histogram | `outcome` |
| `streamscale_event_end_to_end_seconds` | histogram | — (event time → stored) |
| `streamscale_events_dlq_total` | counter | `reason` |
| `streamscale_kafka_consumer_lag` | gauge | `topic`, `partition` (from the consumer's own fetch offsets) |
| events per second | derived: `rate(streamscale_events_processed_total[1m])` | |

### Extraction pipeline (analytics API, extraction worker, renderer, egress proxy)

| Metric | Type | Labels |
|---|---|---|
| `streamscale_extraction_jobs_submitted_total` | counter | `outcome` (accepted, replayed, rejected) |
| `streamscale_extraction_sources_submitted_total` | counter | `change_kind` (fetch, reused, joined) |
| `streamscale_extraction_jobs_completed_total` | counter | `status` (succeeded, partially_succeeded, failed) |
| `streamscale_extraction_attempts_total` | counter | `outcome`, `error_class`, `error_code` |
| `streamscale_extraction_retries_total` | counter | `error_code` |
| `streamscale_extraction_duration_seconds` | histogram | `connector`, `stage` (fetch, parse, render, persist) |
| `streamscale_extraction_bytes_fetched` | histogram | `source_type` |
| `streamscale_extraction_dlq_total` | counter | `reason` |
| `streamscale_render_total` / `streamscale_render_seconds` | counter / histogram | `outcome` / — |
| `streamscale_browser_failures_total` | counter | `error_code` (render_timeout, render_failed, crash) |
| `streamscale_parse_failures_total` | counter | `connector`, `error_code` |
| `streamscale_crawl_delay_waits_total` | counter | — |
| `streamscale_egress_requests_total` | counter | `decision` (allowed, blocked, rate_limited, concurrency_limited, dns_not_found, …) |
| `streamscale_egress_request_seconds` | histogram | `decision` |
| `streamscale_egress_inflight` | gauge | — |
| `streamscale_dead_letters` | gauge | `topic`, `status` (from `dead_letters`, sampled) |
| `streamscale_stale_recovered_total` | counter | — |
| `streamscale_ai_runs_total` / `streamscale_ai_run_seconds` | counter / histogram | `feature`, `status` / `feature` |
| throughput | derived: `rate(streamscale_extraction_attempts_total{outcome="succeeded"}[5m])` | |

### API and infrastructure

| Metric | Source |
|---|---|
| `streamscale_http_requests_total`, `streamscale_http_request_seconds` (`route`, `method`, `code`) | analytics API (all routes, incl. `/metrics/*` business routes) |
| `streamscale_db_pool_connections` (`state`: acquired, idle, max), `streamscale_db_pool_wait_seconds_total`, `streamscale_db_query_seconds` (`operation`: a fixed name per call site) | Go services (pgxpool stats + tracer hook), Python services (psycopg pool / wrapped calls) |
| `streamscale_redis_command_seconds`, `streamscale_redis_errors_total` | API, proxy, worker |
| `streamscale_kafka_produce_total` / `streamscale_kafka_produce_errors_total` (`topic`) | all producers |
| `process_cpu_seconds_total`, `process_resident_memory_bytes`, `go_*`, `python_gc_*` | client-library defaults (worker CPU and memory) |
| PostgreSQL server: connections by state, max connections, transactions, deadlocks, database size | `postgres_exporter` |
| Redis server: up, memory, clients, ops, latency | `redis_exporter` |
| Kafka: brokers, topic offsets, consumer-group lag per group/topic/partition | `kafka-exporter` (broker JMX internals are out of scope) |
| Queue processing rates | derived: `rate(kafka_topic_partition_current_offset[5m])` per topic and consumer-group offset rates |

## 3. Grafana dashboards (provisioned, version-controlled JSON)

1. **System overview** — health of every service (`up`), events/s, extraction throughput,
   error ratios, total lag, open dead letters, firing alerts.
2. **Event pipeline** — received/processed/failed per second, outcome mix, processing and
   end-to-end latency percentiles, lag per partition, DLQ.
3. **Extraction pipeline** — jobs submitted/completed, attempts by outcome, duration by
   connector and stage, retries by code, render outcomes, parse failures, egress decisions,
   dead letters, stale recoveries, AI runs.
4. **Kafka** — brokers, produce/consume rates per topic, lag per group and partition.
5. **Worker performance** — CPU, memory, in-flight work, per-stage latency, crawl-delay waits.
6. **Database** — connections by state vs max, pool waits, query latency per operation, size,
   transactions, deadlocks.
7. **Redis** — up, command latency, errors, memory, clients.
8. **Errors and retries** — failures by class and code, retry rate, DLQ growth, browser and
   parse failures, HTTP 5xx.

## 4. Tracing (OpenTelemetry)

- SDKs: Go `go.opentelemetry.io/otel`, Python `opentelemetry-sdk`; OTLP/gRPC to the Collector;
  `OTEL_ENABLED` (default false), `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SAMPLE_RATIO`.
- **Propagation**: W3C `traceparent`/`tracestate` in Kafka message headers (producers inject,
  consumers extract) and HTTP headers (API ↔ intelligence worker embed endpoint, worker ↔
  renderer). Message bodies are unchanged.
- Spans: API request (route template as name), submission and dispatch, Kafka produce/consume
  (messaging semantic conventions), worker attempt with child spans fetch / robots / parse /
  render / persist / store objects, renderer page load, AI run and model call, DB operations
  (pgx tracer; psycopg calls), sweeper and cleanup runs.
- Sampling: parent-based; 100 % for extraction and API; events pipeline at `OTEL_SAMPLE_RATIO`
  (default 0.01) because of its rate.
- Span attributes follow the same rules as metric labels **except** that job and source IDs
  are allowed as span attributes (they are not indexed as metrics); never URLs with query
  strings, owners, emails, page text or prompts.

## 5. Structured logging

Every service, same shape: `time` (RFC 3339 UTC), `level`, `service`, `msg`, plus where known
`trace_id`, `span_id`, `request_id` (correlation ID), `job_id`, `source_id`, `error_code`,
`error_class`. Existing redaction stays (URLs without query strings, no secrets, no page
content, no prompts). Per-event logs in the stream processor move to DEBUG with an INFO
summary every 30 s (counts by outcome, lag).

## 6. Alerts (Prometheus rules; thresholds are defaults, documented and tunable)

| Alert | Condition (sketch) | For | Severity |
|---|---|---|---|
| ServiceDown | `up == 0` | 2 m | critical |
| EventLagGrowing | consumer lag > 10 000 and `deriv` > 0 | 10 m | warning |
| EventLagCritical | lag > 100 000 | 10 m | critical |
| EventProcessorStalled | events produced but none processed | 5 m | critical |
| ExtractionFailureRateHigh | failed / all attempts > 25 % (min 20 attempts) | 15 m | warning |
| ExtractionRetryRateHigh | retries / attempts > 30 % | 15 m | warning |
| DeadLettersGrowing | open dead letters increased | 15 m | warning |
| WorkerRestarting | `changes(process_start_time_seconds[30m]) > 2` | — | warning |
| BrowserFailuresHigh | render failures > 20 % | 15 m | warning |
| DatabaseConnectionsExhausted | used / max > 85 % (server) or pool acquired = max with waits | 5 m | critical |
| RedisDown / RedisSlow | `redis_up == 0` / p99 command latency > 50 ms | 2 m / 10 m | warning |
| DiskSpaceLow (Prometheus storage) | free < 10 % where measurable | 10 m | warning |

Every alert has a summary, a description and a runbook line in the docs.

## 7. Tests

- Go and Python: metrics registered once; increments on the success, failure, retry and DLQ
  paths; histogram observations; label allow-list (no forbidden labels, bounded values).
- Logs: required fields present; `trace_id` matches the active span; no secrets / query strings.
- Tracing: `traceparent` injected into produced Kafka messages and extracted by consumers (same
  trace across API → worker); e2e: one trace spans API request → worker attempt.
- Health/readiness unchanged and covered; `/metrics` served on the ops listener only.
- Monitoring configuration: `promtool check config`, `promtool check rules`, `promtool test
  rules` (unit tests for alert expressions), Grafana dashboard JSON validated (datasource UIDs,
  every panel query references existing metrics), Compose profile config check.

## 8. Milestones

| Milestone | Scope |
|---|---|
| **11.1 Metrics, logs, hygiene** | Prometheus instrumentation in all services, ops listeners, label allow-list, log fields, DEBUG per-event logs + summary, restart policies, log rotation, processor restart and backlog drain; unit tests |
| **11.2 Monitoring stack, dashboards, alerts** | Compose profile `monitoring` (Prometheus, Alertmanager, Grafana, exporters), scrape config, 8 dashboards, alert rules with rule tests, `make up-monitoring` / `make monitoring-check`; live check |
| **11.3 Tracing, docs, acceptance** | OpenTelemetry SDKs, Kafka and HTTP propagation, spans incl. DB, Collector + Tempo, trace IDs in logs, Grafana links; e2e trace test; docs and acceptance review |

## 9. Acceptance criteria

1. Both pipelines expose the metrics of §2; dashboards 1–8 show them on the live stack.
2. An operator can find a bottleneck (which stage, partition or dependency) and a failure
   (which class/code, retries, DLQ) from the dashboards without reading logs.
3. A request can be followed from the API through Kafka to the worker in one trace, and from a
   log line to its trace.
4. Alerts of §6 exist, are unit-tested, and fire on the live stack for a simulated failure.
5. No high-cardinality labels (enforced by tests); no secrets or page content in metrics, logs
   or spans.
6. `make up` without the profile behaves as before (plus D4 hygiene); all Phase 7–10 suites pass.
7. Docs cover metric names, dashboards, alert thresholds and runbooks, tracing configuration,
   local monitoring setup and limitations.
8. No Kubernetes.
