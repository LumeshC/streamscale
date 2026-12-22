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
| `streamscale_event_retention_runs_total` | counter | `outcome` (`ok`, `error`, `skipped`) | event retention runs ([event-retention.md](event-retention.md)) |
| `streamscale_event_retention_deleted_total` | counter | `kind` (`event`, `processing_status`) | expired rows deleted |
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
| `streamscale_site_reports_started_total`, `_site_reports_ended_total` | API | `reason` (`all_pages_read`, `page_limit`, `time_limit`, `cancelled`, `start_page_failed`); reports deleted with their website or account are not counted as ended |
| `streamscale_site_report_steps_total` | API | `outcome` (`ok`, `error`) |
| `streamscale_site_report_duration_seconds` | API | none; from the start to the end of a report, without cancelled ones |
| `streamscale_site_checks_total` | API | `result` (`up`, `down`, `unknown`) |
| `streamscale_site_check_errors_total`, `streamscale_site_checks_overdue` (gauge) | API | — |
| `streamscale_site_report_page_attempts_total` | worker | `outcome`, `error_code` (pages of website reports; not part of the extraction metrics, so a customer's broken links raise no alert) |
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
  (correlation ID), `job_id`, `source_id`, `error_code`, `error_class` where they apply, and
  `trace_id`/`span_id` on every line logged inside a span (11.3; Go: lines logged with a
  context, e.g. the API access log; Python: automatically). Redaction is unchanged (no query strings, secrets, page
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

## Monitoring stack (11.2, decision D1)

Optional: `make up` is unchanged. **`make up-monitoring`** starts the stack plus the
`monitoring` Compose profile:

| Service | Image | Where | Notes |
|---|---|---|---|
| Prometheus | `prom/prometheus:v3.16.0` | http://127.0.0.1:9090 | scrapes every 15 s; keeps **7 days or 2 GB**, whichever is smaller (volume `streamscale_prometheus`); rules in `infrastructure/monitoring/prometheus/alerts.yml` |
| Alertmanager | `prom/alertmanager:v0.35.1` | http://127.0.0.1:9093 | one receiver without integrations (decision D3): alerts are only shown |
| Grafana | `grafana/grafana-oss:13.0.2` (+ Alpine updates) | http://127.0.0.1:3001 | dashboards provisioned read-only; anonymous **Viewer**; admin password from `.env` |
| postgres-exporter | `prometheuscommunity/postgres-exporter:v0.16.0` | internal | dev credentials of the stack |
| redis-exporter | `oliver006/redis_exporter:v1.66.0` | internal | |
| kafka-exporter | `danielqsj/kafka-exporter:v1.8.0` | internal | consumer-group lag per topic and partition, topic offsets, brokers |
| OpenTelemetry Collector | `otel/opentelemetry-collector:0.167.0` | internal (OTLP :4318/:4317) | batches spans to Tempo; drops `url.full`/`url.query` attributes as a safeguard (11.3) |
| Tempo | `grafana/tempo:2.10.11` | http://127.0.0.1:3200 | traces kept **48 h** (volume `streamscale_tempo`); Grafana data source `Tempo` (11.3) |

All UIs listen on 127.0.0.1 only. Prometheus joins the three Compose networks so it can reach
the renderer and worker on the internal ones; it has no write or admin API enabled. Memory: about
0.5 GB in total for the six containers; disk: up to 2 GB for Prometheus plus the images
(about 1 GB).

```bash
make grafana-password      # once: writes a random GRAFANA_ADMIN_PASSWORD to .env (not printed)
make up-monitoring         # stack + monitoring
make monitoring-check      # promtool config/rules/tests, amtool, dashboard tests, dashboards up to date
make down-monitoring       # stops the monitoring containers only
```

Not covered: host disk and CPU (no node exporter: it would need host mounts that Colima does
not map cleanly), Kafka broker JVM internals (JMX), and Docker container metrics (cAdvisor);
service CPU and memory come from each process's own collectors.

## Dashboards (11.2)

Generated by `infrastructure/monitoring/grafana/build_dashboards.py` (edit it, then `make
monitoring-dashboards`); provisioned into the **StreamScale** folder, read-only.

| Dashboard | Answers |
|---|---|
| 1. System overview (home) | Is everything up? Events/s, extractions/min, failure %, lag, open dead letters, firing alerts |
| 2. Event pipeline | Generated vs received vs processed, by type, processing and end-to-end latency, lag per partition, DLQ |
| 3. Extraction pipeline | Submissions (fetch/reused/joined), attempts by outcome, stage and connector latency, jobs completed, worker messages and Crawl-delay waits, egress decisions, rendering, sweeper and cleanup, AI runs |
| 4. Kafka | Brokers, produced per topic, consumed per group, lag per group and partition, retained messages, produce latency |
| 5. Worker performance | CPU, memory, uptime, restarts, file descriptors, in-flight work, stage times, goroutines, browser restarts |
| 6. Database | Server connections vs max, pool use and waits per service, query latency and errors by operation, commits, rollbacks, deadlocks, size |
| 7. Redis | Up, memory, clients, commands, hit ratio, client latency by command and service, server time per command, errors |
| 8. Errors and retries | Failure, retry and 5xx ratios, failures and retries by code, parse and browser failures, dead letters, HTTP errors by route, AI errors, firing alerts |
| 9. Website visits (Phase 14) | Requests to the collector by outcome, stored and lost visits, queue, lag, age of the country database, computing daily totals, deletion |

**Finding a bottleneck**: overview → which pipeline; Kafka lag per partition (consumer too
slow?) → stage latency (fetch, parse, render, persist) and egress decisions (rate- or
concurrency-limited?) → database pool waits and query latency → worker CPU/memory.

## Alerts (11.2)

Rules: `infrastructure/monitoring/prometheus/alerts.yml`; unit tests (firing and not firing):
`alerts_test.yml`. Thresholds are defaults; change them in the rules file.

| Alert | Fires when | For | Severity |
|---|---|---|---|
| ServiceDown | a scrape target does not answer | 2 m | critical |
| ServiceRestarting | a process started more than twice in 30 min | — | warning |
| KafkaConsumerLagHigh | a consumer group lags > 10 000 messages and the lag grows | 10 m | warning |
| KafkaConsumerLagCritical | a consumer group lags > 100 000 messages | 10 m | critical |
| EventProcessorStalled | messages arrive on `events` but the processor reads none | 5 m | critical |
| EventsDeadLettered | more than 10 events went to `events.dlq` in 15 min | — | warning |
| EventRetentionFailing | at least 2 event retention runs failed in 3 h | — | warning |
| EventsWaitingForDatabase | event processing is paused because PostgreSQL is unavailable | 2 m | critical |
| AnalyticsWindowsFailing | computing finished windows failed more than 3 times in 10 min | 5 m | warning |
| ExtractionWorkerStalled | messages arrive on the extraction job topics but the worker handled none in 15 min (tries that only failed do not count) | 10 m | critical |
| ExtractionWorkerRetrying | more than 10 failed tries in 15 min because of a dependency or one message | 5 m | warning |
| ExtractionFailureRateHigh | > 25 % of attempts fail (at least 20 attempts in 15 min) | 15 m | warning |
| ExtractionRetryRateHigh | retries > 30 % of attempts (at least 20 attempts) | 15 m | warning |
| DeadLettersGrowing | new dead letters in the last hour and some are open | — | warning |
| BrowserFailuresHigh | > 20 % of renders fail (at least 10) | 15 m | warning |
| ApiErrorRateHigh | > 5 % of API requests are 5xx (at least 50) | 10 m | warning |
| SiteReportsFailing | steps of website reports keep failing (more than 0.05 per second) | 10 m | warning |
| VisitsLost | the collector lost a visit, or refused one because its queue was full | — | critical |
| VisitsWaiting | visits wait in Kafka because PostgreSQL does not take them | 5 m | critical |
| VisitsFlood | the collector refuses more than 20 visits a second because of its limits | 10 m | warning |
| VisitsRefused | a visit went to `site.events.dlq` | — | warning |
| VisitTotalsFailing | computing daily totals failed more than 10 times in 15 min | 5 m | warning |
| CountryDatabaseOld | the country database is older than 45 days | 1 h | warning |
| DatabaseConnectionsExhausted | server connections > 85 % of `max_connections` | 5 m | critical |
| DatabasePoolSaturated | a service pool is full and requests wait for a connection | 5 m | warning |
| RedisDown | Redis does not answer the exporter | 2 m | warning |
| RedisSlow | p99 client command latency > 50 ms | 10 m | warning |
| MonitoringStorageNearLimit | Prometheus storage > 1.8 GB (limit 2 GB) | 30 m | warning |

A `ServiceDown` alert inhibits the warnings of the same job (the root cause is shown first).

### Runbooks

### servicedown
`docker compose ps` / `make status`; `docker logs docker-<service>-1 --tail 50`. Services restart
on their own (`restart: unless-stopped`); if it keeps failing, see ServiceRestarting.

### servicerestarting
The logs before each restart show the cause (`docker logs --since 30m`). Typical: a dependency
unreachable at start (PostgreSQL, Kafka), out of memory (worker or renderer: check dashboard 5).

### kafkaconsumerlaghigh
Dashboard 4 → which group and partitions. Is the consumer up and busy (dashboard 5)? Is a stage
slow (dashboard 3: fetch → egress rate or concurrency limits; persist → database)? For the
event pipeline, compare generated vs processed (dashboard 2).

### eventprocessorstalled
The stream processor is down or stuck: check ServiceDown, its logs (`events summary` lines stop)
and Kafka connectivity. It resumes from its committed offsets after a restart.

### eventsdeadlettered
`events.dlq` reasons on dashboard 2/8. `invalid_json`/`validation_failed` = bad producer input;
other reasons = the event failed with a working database (an outage pauses processing instead).

### eventretentionfailing
The processor's log line `event retention failed` has the cause (usually the database or a lock).
Each run retries; until one succeeds the event tables grow. See [event-retention.md](event-retention.md).

### eventswaitingfordatabase
Bring PostgreSQL back (`docker logs docker-postgres-1 --tail 50`; a full disk also counts as unavailable).
If it is up, read the processor's log line "database unavailable": a refused login (`28P01`, after a password
change) or a missing database, table or permission also pauses processing. Fix `DATABASE_URL` or the role.
Processing resumes on its own within 10 seconds and no event is lost, as long as the outage is shorter
than Kafka keeps events.

### analyticswindowsfailing
The processor's log line `computing analytics windows failed` has the cause. Nothing is lost: the
next successful run continues where the last one stopped.

### extractionworkerstalled
Is the worker up (ServiceDown)? If it is, check its partitions:
`docker exec docker-kafka-1 /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server
localhost:9092 --describe --group streamscale-extraction-worker --members`. A member with 0
partitions (seen after Kafka was recreated empty and the topics re-created later) needs a
restart: `docker restart docker-extraction-worker-1`. Its health check does not notice this.

### extractionworkerretrying
`docker logs docker-extraction-worker-1 | grep "worker dependency failed"` names the dependency.
If PostgreSQL, the object store and Kafka are healthy, one message is stuck: find its source in
the last "extraction attempt started" line and delete that job; the jobs behind it then continue.
Content PostgreSQL refuses no longer causes this (it fails as `unstorable_content`).

### extractionfailureratehigh
Dashboard 8 → failures by code. `http_*`/`not_found` = the sites; `upstream_*`, `egress_*` =
egress proxy or network; `parse_*` = a connector (by connector); `render_*` = renderer.

### extractionretryratehigh
Retries by code (dashboard 8). Rate-limited retries (`egress_rate_limited`) mean too much load
per domain: lower submissions or raise `EGRESS_DOMAIN_LIMITS` for that domain.

### deadlettersgrowing
Open dead letters on the dashboard's Operations page (`/operations`) or `make dead-letters`; fix
the cause, then replay or discard.

### browserfailureshigh
Renderer outcomes and browser restarts (dashboards 3 and 5); renderer logs. Many
`render_timeout` = slow sites or the 1 GB memory limit.

### sitereportsfailing
The API moves running website reports on every 2 s and has failed to for 10 minutes.
`docker logs docker-analytics-api-1 2>&1 | grep 'site report'` names the report and the cause; usually
PostgreSQL is unavailable or a migration is missing (`relation "site_reports" does not exist`). Nothing
is lost: a step is one transaction and is repeated. A stuck report ends at its time limit (1 h).

### sitechecksstopped
The API looks for due website checks every 5 seconds and has not started some for 15 minutes.
`docker logs docker-analytics-api-1 2>&1 | grep 'website checks'` names the step that fails; usually PostgreSQL is unavailable.
Without an error, all 16 places may be taken by websites that do not answer; the check interval (`SITE_CHECK_INTERVAL_S`) is then
too short for their number.

### visitslost
Kafka did not take visits for a minute, or more than 20,000 were waiting in one collector. Check Kafka first
(dashboards 4 and 9). These visits are gone; the websites themselves notice nothing. If Kafka was well, there were too many
visits for the copies: raise `workloads.collector.autoscaling.maxReplicas`.

### visitswaiting
Nothing is lost for 3 days: visits wait in Kafka. Restore PostgreSQL (dashboard 6); the processor then catches up by itself.
Days that get late visits are computed again.

### visitsflood
Dashboard 9 shows which limit: `site_limited` is one website (its owner can make a new key in *Settings*), `address_limited` few addresses.
Find the addresses in the log of your ingress controller and block them there. Up to its limit of 200 visits a second per copy a flooded
website still stores visits, about 4 GB a day: watch the database's disk, and lower `siteRps` if it lasts. The owner can delete
the statistics.

### visitsrefused
A message was unreadable or a working database refused it. The processor's log says why
(`docker logs docker-stream-processor-1 2>&1 | grep visit`); the message itself is in `site.events.dlq` for 6 days. After an
upgrade: do collector and processor have the same version?

### visittotalsfailing
The processor's log names the cause, usually PostgreSQL. Nothing is lost: single visits are only
deleted once their day is computed. So they also stay longer than the 7 days that were promised to website owners; fix it soon.

### countrydatabaseold
In Kubernetes every collector downloads it monthly through the egress proxy: its log says why that failed. In Compose run
`make country-db`.

### apierrorratehigh
HTTP errors by route (dashboard 8); API logs by `request_id`. Usually the database
(dashboard 6) or Kafka for submissions.

### databaseconnectionsexhausted
Dashboard 6: which service holds connections, pool waits, slow queries. Long transactions or a
pool larger than `max_connections` allows.

### postgreswalarchivefailing

PostgreSQL's `archive_command` (`wal-g wal-push`) has failed for 15 minutes with nothing archived. Look at the
reason in `docker compose logs postgres | grep -i archive`; usually the object store is down or the
`streamscale-wal` bucket is missing (`docker compose up -d objectstore objectstore-init`). PostgreSQL keeps every
unarchived segment in `pg_wal`, so watch its disk. Once archiving works again, the backlog goes out by itself;
check with `infrastructure/docker/pitr.sh status`. See [backup.md](guides/backup.md#point-in-time-recovery).

### redisdown
Redis is optional: real-time state, rate limits and the robots cache fall back to local state.
Restart Redis; check memory (dashboard 7).

### monitoringstoragenearlimit
Prometheus deletes the oldest data at 2 GB. Check the Docker disk (`colima ssh -- df -h
/var/lib/docker`); lower `--storage.tsdb.retention.size` if the disk is tight.

## Tracing (11.3)

OpenTelemetry SDKs (Go `go.opentelemetry.io/otel` 1.32, Python `opentelemetry-sdk` 1.28) export
over **OTLP/HTTP** to the collector, which forwards to Tempo (decision D2).

| Variable | Default | |
|---|---|---|
| `OTEL_ENABLED` | `false` | `make up-monitoring` sets `true`; `make up` turns it off again |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://otel-collector:4318` | |
| `OTEL_SAMPLE_RATIO` | `1` | traces **started** by a service; children follow their parent (parent-based). The event generator and stream processor use `OTEL_EVENTS_SAMPLE_RATIO` (default **0.01**) because of their rate |

**Propagation** (W3C `traceparent`/`tracestate`), always on, also when export is off, so a
trace passes through untraced services unchanged:

| Boundary | Carrier |
|---|---|
| client → API | HTTP headers (a `traceparent` sent by a client is continued) |
| API → worker, worker → outcome events, sweeper/DLQ messages | Kafka message headers |
| event generator → stream processor → `events.dlq` | Kafka message headers |
| worker → renderer, API → intelligence worker (query embedding) | HTTP headers |
| AI trigger → AI run (executed later from the `ai_runs` queue) | `ai_runs.trace_parent` (migration `0011_tracing.sql`) |

Not propagated on purpose: the worker's fetches through the egress proxy (a `traceparent`
would reach third-party websites).

**Spans**

| Service | Spans |
|---|---|
| analytics-api | `METHOD /route/{template}` (server, with `http.route`, status), `kafka publish` (producer), `db <statement kind>` |
| event-generator, stream-processor | `events produce` → `events process` (consumer, event type and outcome) → `db begin/insert/commit` |
| extraction-worker | `extraction attempt` (consumer: job, source, attempt, outcome, error type) → `extraction fetch`, `parse`, `render`, `persist`, `db <store method>` |
| extraction-renderer | `render` (server, outcome) |
| intelligence-worker | `ai trigger`, `ai run <feature>` (job, source, model, attempt), `ai embed query` |

Span attributes never contain URLs with query strings, SQL text, owners, emails, page text,
prompts or query text; job and source IDs are allowed (spec §4). Failed spans carry a bounded
`error.type` (the error code).

**Finding a request**: take `trace_id` from any log line (or send your own `traceparent`) and
open it in Grafana → Explore → Tempo, or search by attribute, e.g.
`{ span.job_id = "<job id>" }` or `{ resource.service.name = "extraction-worker" && status = error }`.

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

## Tests (11.2)

| Check (`make monitoring-check`) | Covers |
|---|---|
| `promtool check config` | scrape configuration and rule file syntax (17 rules) |
| `promtool test rules alerts_test.yml` | every alert fires on a simulated failure and stays quiet in the healthy or low-volume case: service down after 2 min (not before), crash loop, growing vs shrinking lag, critical lag, processor stalled while events arrive (and not while keeping up), worker consuming nothing, failure and retry ratios with a minimum volume, dead letters growing and cleared, database server and pool saturation, Redis down |
| `amtool check-config` | Alertmanager routing and inhibition |
| `go test ./infrastructure/monitoring` | 8 dashboards with unique UIDs and panel IDs, valid grid positions, the provisioned datasource; **every metric in every dashboard query and alert rule is defined by a service or is a verified exporter metric**; dashboards cover both pipelines and every dependency; every alert has a severity, summary and a runbook section in this document |
| dashboards up to date | the committed JSON equals the generator's output |

Plus unit tests for metric initialisation in the services (counters start at 0 so the first
increment shows in `increase()`).

## Live check (11.2, 2026-12-09)

- `make grafana-password` then `make up-monitoring`: all 13 scrape targets up; memory of the six
  monitoring containers about 320 MB (Grafana 180 MB, Prometheus 100 MB).
- Grafana: the 8 dashboards provisioned in the StreamScale folder; anonymous viewers can read
  but not change them (403); all 118 panel queries evaluate without errors.
- **Simulated failure**: the stream processor was stopped at 21:43:32. `ServiceDown` fired
  after 2 min 17 s; `EventProcessorStalled` after about 10 min (it waits for the processor's
  last series to go stale, then for its own 5 min), and `KafkaConsumerLagHigh` went pending as
  the lag reached 53 498. After restarting the processor the backlog drained in about 70 s and
  all three alerts resolved.
- **Found and fixed during the check**: after Kafka had been recreated empty (attaching its
  volume), the extraction and intelligence workers stayed in their consumer groups with **0
  partitions** while reporting healthy, so three submitted jobs stayed queued. Restarting the
  workers fixed it; the new `ExtractionWorkerStalled` alert now detects this. Also fixed:
  kafka-exporter reports −1 lag for partitions it cannot compute (now clamped at 0), Grafana's
  alert-list panel could not read the Alertmanager datasource (replaced by a table of
  Prometheus `ALERTS`), and low-volume counters first appearing at a non-zero value showed no
  increase (known label combinations now start at 0).
- With a temporary account: two pages extracted, an unknown host failed as `dns_not_found`, a
  503 endpoint retried; the extraction, error and Kafka panels showed them. The account was
  deleted afterwards.

### Limitations

- `EventProcessorStalled` takes about 10 min when the processor is gone entirely; `ServiceDown`
  reports that case after 2 min.
- A consumer holding no partitions is not visible in its health check; for the extraction
  worker `ExtractionWorkerStalled` catches it, for the intelligence worker only growing lag does.
- No host disk, host CPU, container or Kafka JVM metrics (see Monitoring stack).

## Tests (11.3)

| Suite | Covers |
|---|---|
| Go `pkg/obs`, `pkg/logging` (`-race`) | Kafka-header and header-map propagation; server span named `GET /v1/jobs/{id}` continuing an incoming `traceparent`, status code, no raw path or query; DB child spans only inside traces and without SQL text; context passed on unchanged with export off; defaults; `trace_id`/`span_id` added to log lines logged inside a span only |
| stream processor, API | the processor's `events process` span continues the producer's trace; every published message gets a `traceparent` from the request (existing headers kept) and a `kafka publish` span |
| extraction worker | the attempt continues the `traceparent` from Kafka headers (consumer span, job/source/outcome attributes), fetch/parse/persist children, failure marks the span with the error code; DB child spans; produced messages and renderer calls carry the trace; logs carry `trace_id`; no URL, query or token in any span attribute; pass-through provider keeps the trace with export off |
| renderer | the render request joins the caller's trace; outcome and error status; no URL in attributes |
| intelligence worker | trigger and queued-run spans continue the trace (the run via `ai_runs.trace_parent`), the embed endpoint joins the search request's trace without the query text; integration test: `trace_parent` stored on enqueue and returned on claim in PostgreSQL |
| e2e | a request with a `traceparent` produces `extraction.completed` and `extraction.processed` messages that carry the same trace ID (API → Kafka → worker → Kafka), with export off |
| configuration | `otelcol validate` added to `make monitoring-check` |

Regression at the end of 11.3: Go unit (30 packages), extraction e2e 19/19, stream-processor
and analytics e2e (migration up/down with 0011), extraction worker unit 190 + integration 11,
intelligence worker unit 74 + integration 7, renderer 17, `make monitoring-check`.

## Live check (11.3, 2026-12-09)

- `make up-monitoring` with tracing: collector 22 MB, Tempo 40 MB; 15 of 15 scrape targets up.
- Event pipeline: sampled traces `events produce` (generator) → `events process` (processor) →
  `db begin/insert/commit`; about 20 event traces in 2 minutes at 1 % sampling.
- One extraction request (`render: always`, AI keywords) sent with a known `traceparent`:
  **one trace, 27 spans, 4 services** — `POST /v1/extractions` and its DB statements and
  `kafka publish` (API) → `extraction attempt`, fetch, render, persist and store calls (worker)
  → `render` (renderer) → `ai trigger` and the later `ai run keywords` (AI worker). Every
  service's log lines for it carry the same `trace_id`. Grafana shows the trace through the
  Tempo data source (after a restart of Grafana, which reads data sources at start).
- Found by the e2e test: with export off, the Python services used the API's no-op tracer,
  which drops incoming context. They now install a pass-through provider (no export, no own
  traces, follows sampled parents).

## Acceptance review (spec §9)

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1 | Both pipelines expose the metrics of §2; dashboards 1–8 show them live | Met | metric catalogue above; every service scraped (15/15 targets); 118 dashboard queries evaluated without errors, the remaining empty ones only for events that had not happened (no 5xx, no renders) |
| 2 | Operators can find bottlenecks and failures from dashboards | Met | per-stage, per-connector, per-partition and per-dependency panels; errors by class and code, retries, dead letters; the live checks found a stopped processor (lag, alerts), a worker holding no partitions (queued jobs, flat worker messages) and kafka-exporter's −1 lag from the dashboards |
| 3 | A request is followed API → Kafka → worker in one trace; log line → trace | Met | live trace of 27 spans across 4 services incl. the asynchronous AI run; `trace_id` in all four services' logs; e2e propagation test |
| 4 | Alerts exist, are unit-tested and fire on a simulated failure | Met | 17 rules, promtool tests for firing and quiet cases; live: `ServiceDown` (2 min 17 s), `EventProcessorStalled`, `KafkaConsumerLagHigh` fired for a stopped processor and resolved after recovery |
| 5 | No high-cardinality labels; no secrets or content in metrics, logs, spans | Met | label allow-list enforced in Go and Python tests; route templates only; span attributes tested for URLs, queries, tokens, SQL, query text; collector drops `url.full`/`url.query` |
| 6 | `make up` behaves as before (plus D4); Phase 7–10 suites pass | Met | monitoring is a profile; tracing off by default; full regression above |
| 7 | Docs cover metrics, dashboards, thresholds and runbooks, tracing, setup, limitations | Met | this document; README; `.env.example` |
| 8 | No Kubernetes | Met | Compose only |

### Changed behaviour

- The stream processor logs an `events summary` every 30 s instead of one line per event (and no
  user IDs); Compose restarts crashed services and rotates logs; Kafka keeps its data on a
  volume.
- The analytics API listens on an internal ops port `:8092` for metrics and health.
- Messages and internal HTTP calls carry `traceparent`/`tracestate` headers; `ai_runs` has a
  `trace_parent` column (migration 0011).

### Carried forward

- Host disk/CPU, container and Kafka JVM metrics are not collected (no node exporter, cAdvisor
  or JMX); the Docker disk filled up twice in this phase — watch it.
- After Kafka is recreated empty, librdkafka consumers may hold no partitions until restarted;
  `ExtractionWorkerStalled` covers the extraction worker, the intelligence worker only shows as
  lag.
- No log aggregation (logs stay in `docker logs`); trace IDs make a log line findable, but there
  is no log search UI.
- `EventProcessorStalled` needs about 10 min when the processor is gone (`ServiceDown` covers it
  after 2 min).
- After `make down-monitoring` the services keep trying to export traces until `make up` turns
  tracing off.
