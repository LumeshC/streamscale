# Phase 11 — Observability and Monitoring

Phase 11 makes both pipelines observable: Prometheus metrics in every service (11.1), an
optional monitoring stack with dashboards and alerts (11.2) and distributed tracing (11.3).
Specification and decisions: [specs/phase-11-spec.md](specs/phase-11-spec.md).

## Metrics (11.1)

Every service exposes Prometheus metrics at **`GET /metrics` on its internal health/ops
listener**. Nothing is published on the host beyond the ports that already were.

| Service | Listener | Notes |
|---|---|---|
| stream-processor | `:8081` (health) | |
| event-generator | `:8080` (health) | |
| analytics-api | **`:8092` (`API_OPS_ADDR`)**, also `/healthz`, `/readyz` | never on the public `:8082`, whose `/metrics/*` routes are business data |
| egress-proxy | `:8083` (health) | |
| extraction-worker | `:8084` (`WORKER_HEALTH_ADDR`) | |
| extraction-renderer | `:8085` (its internal API) | |
| intelligence-worker | `:8086` (`AI_HEALTH_ADDR`) | also serves the internal embed endpoint |

All StreamScale metrics start with `streamscale_`. Go services also export the Go runtime
(`go_*`) and process (`process_cpu_seconds_total`, `process_resident_memory_bytes`,
`process_start_time_seconds`, …) collectors; Python services export `process_*` and
`python_gc_*`. These give worker CPU and memory.

### Label policy

Labels are small closed sets only: `topic`, `partition`, `event_type`, `outcome`, `status`,
`error_code`, `error_class`, `connector`, `source_type`, `stage`, `reason`, `route` (the route
**template**), `method`, `code`, `decision`, `kind`, `state`, `operation`, `command`, `pool`,
`feature`, `model`, `change_kind`, `action`. Values outside the known set become `other`.
**Never labels**: URLs, hosts, users, owners, job/source/document IDs, request IDs, raw error
messages. `obs.LabelViolations` (Go) and the Python tests check every metric: no other label
names, no values that look like IDs, URLs, emails or text, at most 64 characters.

### Event pipeline

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `streamscale_events_generated_total` | counter | `event_type` | events produced by the generator |
| `streamscale_events_received_total` | counter | `topic`, `partition` | messages read by the processor |
| `streamscale_events_processed_total` | counter | `event_type`, `outcome` (`inserted`, `duplicate`) | events stored |
| `streamscale_events_failed_total` | counter | `error_class` | events sent to the DLQ |
| `streamscale_events_dlq_total` | counter | `reason` | DLQ reason (`invalid_json`, `retries_exhausted`, …) |
| `streamscale_event_processing_seconds` | histogram | `outcome` | per-event processing time (incl. store retries) |
| `streamscale_event_end_to_end_seconds` | histogram | — | event timestamp → stored (shows backlogs) |
| `streamscale_kafka_consumer_lag` | gauge | `topic`, `partition` | high-water mark − offset − 1 at the last read |
| `streamscale_kafka_consumer_offset` | gauge | `topic`, `partition` | last offset read |
| `streamscale_kafka_produce_seconds`, `streamscale_kafka_produce_errors_total` | | `topic` | generator produce calls |

Events per second: `rate(streamscale_events_processed_total[1m])`.

### Extraction pipeline

| Metric | Service | Labels |
|---|---|---|
| `streamscale_extraction_jobs_submitted_total` | API | `outcome` (`accepted`, `replayed`, `conflict`, `rejected`, `refresh`) |
| `streamscale_extraction_sources_submitted_total` | API | `change_kind` (`fetch`, `reused`, `joined`) |
| `streamscale_extraction_manual_retries_total` | API | — (retry endpoint and DLQ replays) |
| `streamscale_extraction_sweeper_actions_total` | API | `action` (`dispatched`, `lease_expired`, `stale_recovered`, `stale_jobs`, `followers_completed`, `followers_released`, `purged`) |
| `streamscale_extraction_sweep_seconds` | API | `outcome` |
| `streamscale_cleanup_runs_total`, `_objects_deleted_total`, `_bytes_freed_total` | API | `outcome` |
| `streamscale_dead_letters` (gauge, read at scrape time) | API | `topic`, `status` |
| `streamscale_dead_letters_recorded_total`, `_resolved_total` | API | `topic`, `reason` / `action` |
| `streamscale_kafka_produced_total`, `_produce_errors_total`, `_produce_seconds` | API, worker | `topic` |
| `streamscale_worker_messages_total` | worker | `topic`, `outcome` (`processed`, `delayed`, `infra_error`) |
| `streamscale_worker_busy` | worker | — |
| `streamscale_extraction_attempts_total` | worker | `outcome`, `error_class`, `error_code` |
| `streamscale_extraction_retries_total` | worker | `error_code` |
| `streamscale_extraction_duration_seconds` | worker | `connector`, `stage` (`fetch`, `parse`, `render`, `persist`) |
| `streamscale_extraction_bytes_fetched` | worker | `source_type` |
| `streamscale_extraction_jobs_completed_total` | worker | `status` (`succeeded`, `partially_succeeded`, `failed`) |
| `streamscale_extraction_dlq_total` | worker | `reason` |
| `streamscale_parse_failures_total` | worker | `connector`, `error_code` |
| `streamscale_browser_failures_total` | worker | `error_code` (`render_timeout`, `render_failed`) |
| `streamscale_crawl_delay_waits_total` | worker | — |
| `streamscale_render_total`, `_render_seconds` | renderer | `outcome` |
| `streamscale_browser_restarts_total` | renderer | `reason` (`crash`, `recycle`) |
| `streamscale_render_queue_depth` | renderer | — |
| `streamscale_egress_requests_total` | proxy | `decision`, `kind` (`forward`, `connect`) |
| `streamscale_egress_request_seconds`, `_bytes_total`, `_inflight` | proxy | `decision` / `kind` / — |
| `streamscale_ai_runs_total`, `_ai_run_seconds`, `_ai_errors_total`, `_ai_tokens_total` | AI worker | `feature`, `status` / `error_code` / `model`, `kind` |
| `streamscale_ai_query_embeddings_total`, `_ai_dlq_total` | AI worker | `outcome` / `reason` |

Throughput: `rate(streamscale_extraction_attempts_total{outcome="succeeded"}[5m])`.

### API, database, Redis

| Metric | Labels |
|---|---|
| `streamscale_http_requests_total`, `_http_request_seconds`, `_http_inflight_requests` | `route` (template, e.g. `/v1/extractions/{job_id}`; unmatched paths are `/` or `/v1/`), `method`, `code` |
| `streamscale_db_pool_connections` | `pool` (`main`, `read`, `extraction`), `state` (`acquired`, `idle`, `max`) |
| `streamscale_db_pool_acquires_total`, `_acquire_wait_seconds_total`, `_empty_acquires_total` | `pool` |
| `streamscale_db_query_seconds` | `operation`, `outcome`. Go: the statement's first keyword (`select`, `insert`, …). Python: the store method (`claim`, `persist_success`, …) |
| `streamscale_redis_command_seconds`, `_redis_errors_total` | `command` (`get`, `evalsha`, `pipeline`, `dial`, …) |

Server-side PostgreSQL, Redis and Kafka broker metrics come from exporters in 11.2.

## Logging (11.1)

- Same JSON shape everywhere: `time`, `level`, `service`, `msg`, plus `request_id`
  (correlation ID), `job_id`, `source_id`, `error_code`, `error_class` where they apply;
  `trace_id`/`span_id` follow in 11.3. Redaction is unchanged (no query strings, secrets, page
  text or prompts).
- The stream processor no longer logs every event at INFO (about 1 GB a week): per-event lines
  are DEBUG (`LOG_LEVEL=debug`), and every 30 s it logs **`events summary`** with counts by
  outcome and the lag per partition. User IDs are no longer logged.

## Operations hygiene (11.1, decision D4)

- `restart: unless-stopped` on the 12 long-running services (after a Kafka connection error
  the stream processor had stayed down for five days).
- Container logs rotate at 10 MB × 3 files per container (`x-logging` in Compose).
- **Kafka's log is on a named volume** (`streamscale_kafka` at `/var/lib/kafka/data`,
  `KAFKA_LOG_DIRS` set explicitly), so recreating the Kafka container keeps topics, messages and
  consumer offsets. `CLUSTER_ID` must not change while the volume exists. The volume uses disk
  like the container layer did (about 3.6 GB for a week of generated events at the default
  retention); `docker volume rm docker_streamscale_kafka` (with the stack down) starts empty.

## Tests (11.1)

| Suite | Covers |
|---|---|
| Go `pkg/obs` | registry (build info, Go and process collectors), `/metrics` handler, HTTP metrics by route **template** (IDs never in labels), SQL operation names, Redis hook (errors by command, dial errors), label-policy checker |
| stream processor | received / processed (inserted, duplicate) / DLQ counters, lag from the high-water mark, histograms, label policy, no per-event INFO lines or user IDs, the 30 s summary line (fields, reset), `error_class`/`error_code` on DLQ logs |
| analytics API | submissions by outcome and change kind, produce counters per topic, sweeper/cleanup/dead-letter counters, nil-safe metrics, route templates through the real router (`/metrics/overview`, `/v1/things/{id}`, unmatched paths), label policy |
| egress proxy | requests by decision and kind (allowed, `dns_not_found`, blocked host), bytes, decision folding |
| extraction worker | registration; success (attempt, stages fetch/parse/persist, bytes, job completed); retries, DLQ and failed job; parse failures by connector; loop outcomes, busy gauge and Crawl-delay waits; `/metrics` on the health server; failure logs carry `job_id`, `source_id`, `error_code`, `error_class` and no query strings |
| renderer | render outcomes (incl. bad requests), queue depth, no hosts or URLs in metrics |
| intelligence worker | runs by status (succeeded, retry, skipped), errors by code, tokens, DLQ, query embeddings, `/metrics` |
| regression | Go unit (28 packages), extraction e2e 18/18, stream-processor and analytics e2e, worker unit 183 + integration 11, intelligence unit 69 + integration 6, renderer 16 |

## Live check (11.1, 2026-12-09)

`make up` recreated the services with the new Compose settings. All seven services serve
`/metrics` with process CPU and memory (`streamscale_*` series appear as work happens: 154 on
the stream processor, 217 on the API after start-up); the public API port still answers 404 for
`/metrics`. The stream processor is running again and logs one `events summary` line every
30 s (about 2 200 events per interval, lag 0) and no per-event lines.

**Data loss during the restart.** Kafka stores its log inside the container (the Compose file
gives it no volume), so recreating the Kafka container for the new logging and restart
settings discarded every topic's contents. Lost: the ~3.2 million generated events that had
queued while the stream processor was down, and consumer offsets. Not affected: the 11.4
million events already in PostgreSQL, all extraction data (no extraction or AI work was in
flight) and the dead-letter table (both DLQ topics were already empty). Afterwards Kafka got a named volume
(see Operations hygiene); checked by force-recreating the Kafka container: the topic kept its
messages (about 1 000 per partition written before the recreate) and all four consumer groups
kept their offsets.
