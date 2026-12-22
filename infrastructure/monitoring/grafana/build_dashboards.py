"""Generates the provisioned Grafana dashboards (Phase 11.2).

    python3 infrastructure/monitoring/grafana/build_dashboards.py   (or: make monitoring-dashboards)

Edit this file, not the JSON: the dashboards are regenerated from it and a test checks that
every query uses metrics that exist (infrastructure/monitoring/monitoring_test.go).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path
from typing import Any

OUT = Path(__file__).parent / "dashboards"
DS = {"type": "prometheus", "uid": "prometheus"}


class Board:
    def __init__(self, uid: str, title: str, description: str) -> None:
        self.uid, self.title, self.description = uid, title, description
        self.panels: list[dict[str, Any]] = []
        self.y = 0
        self.x = 0
        self.row_h = 0
        self.next_id = 1

    def _place(self, w: int, h: int) -> dict[str, int]:
        if self.x + w > 24:
            self.x, self.y = 0, self.y + self.row_h
            self.row_h = 0
        pos = {"x": self.x, "y": self.y, "w": w, "h": h}
        self.x += w
        self.row_h = max(self.row_h, h)
        return pos

    def row(self, title: str) -> None:
        if self.x:
            self.x, self.y, self.row_h = 0, self.y + self.row_h, 0
        self.panels.append({"type": "row", "title": title, "id": self._id(), "collapsed": False,
                            "gridPos": {"x": 0, "y": self.y, "w": 24, "h": 1}, "panels": []})
        self.y += 1

    def _id(self) -> int:
        self.next_id += 1
        return self.next_id - 1

    def _targets(self, queries: list[tuple[str, str]]) -> list[dict[str, Any]]:
        return [{"datasource": DS, "expr": q, "legendFormat": legend, "refId": chr(65 + i)}
                for i, (q, legend) in enumerate(queries)]

    def ts(self, title: str, queries: list[tuple[str, str]], unit: str = "short", w: int = 12, h: int = 8,
           description: str = "", stack: bool = False) -> None:
        self.panels.append({
            "type": "timeseries", "id": self._id(), "title": title, "description": description,
            "datasource": DS, "gridPos": self._place(w, h), "targets": self._targets(queries),
            "fieldConfig": {"defaults": {"unit": unit, "custom": {
                "lineWidth": 1, "fillOpacity": 10 if stack else 0, "showPoints": "never",
                "stacking": {"mode": "normal" if stack else "none"}}}, "overrides": []},
            "options": {"legend": {"displayMode": "list", "placement": "bottom"},
                        "tooltip": {"mode": "multi", "sort": "desc"}},
        })

    def stat(self, title: str, query: str, unit: str = "short", w: int = 4, h: int = 4,
             thresholds: list[tuple[float | None, str]] | None = None, description: str = "",
             mappings: list[dict[str, Any]] | None = None) -> None:
        steps = [{"value": v, "color": c} for v, c in (thresholds or [(None, "green")])]
        self.panels.append({
            "type": "stat", "id": self._id(), "title": title, "description": description, "datasource": DS,
            "gridPos": self._place(w, h), "targets": self._targets([(query, "")]),
            "fieldConfig": {"defaults": {"unit": unit, "thresholds": {"mode": "absolute", "steps": steps},
                                         "mappings": mappings or []}, "overrides": []},
            "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                        "colorMode": "value", "graphMode": "area", "textMode": "auto"},
        })

    def table(self, title: str, query: str, w: int = 12, h: int = 8, description: str = "") -> None:
        self.panels.append({
            "type": "table", "id": self._id(), "title": title, "description": description, "datasource": DS,
            "gridPos": self._place(w, h),
            "targets": [{"datasource": DS, "expr": query, "format": "table", "instant": True, "refId": "A"}],
            "options": {"showHeader": True},
            "transformations": [{"id": "organize", "options": {"excludeByName": {"Time": True}}}],
        })

    def alerts(self, w: int = 24, h: int = 8) -> None:
        # Firing and pending alerts from Prometheus (ALERTS series); Alertmanager has the same list.
        self.table("Firing and pending alerts", 'ALERTS{alertstate=~"firing|pending"}', w=w, h=h,
                   description="Rules: infrastructure/monitoring/prometheus/alerts.yml; runbooks in docs/phase-11.md.")

    def json(self) -> dict[str, Any]:
        return {
            "uid": self.uid, "title": self.title, "description": self.description,
            "tags": ["streamscale", "phase-11"], "timezone": "browser", "schemaVersion": 39, "version": 1,
            "editable": False, "graphTooltip": 1, "refresh": "30s",
            "time": {"from": "now-1h", "to": "now"}, "panels": self.panels, "templating": {"list": []},
            "annotations": {"list": []},
            "links": [{"title": "StreamScale", "type": "dashboards", "tags": ["streamscale"], "asDropdown": True}],
        }


RED = [(None, "green"), (1, "red")]
UPDOWN = [{"type": "value", "options": {"0": {"text": "down", "color": "red"}, "1": {"text": "up", "color": "green"}}}]


def p(q: float, metric: str, by: str = "") -> str:
    grp = f"le, {by}" if by else "le"
    return f"histogram_quantile({q}, sum by ({grp}) (rate({metric}_bucket[5m])))"


def overview() -> Board:
    b = Board("streamscale-overview", "1. System overview",
              "Health, throughput, errors and backlogs of both pipelines at a glance.")
    b.stat("Services up", 'sum(up{job!~"prometheus|alertmanager|grafana"})', thresholds=[(None, "red"), (11, "green")],
           description="Scrape targets answering (11 = every StreamScale service and exporter).")
    b.stat("Events / s", "sum(rate(streamscale_events_processed_total[1m]))", "ops")
    b.stat("Event lag", 'sum(clamp_min(kafka_consumergroup_lag{consumergroup="streamscale-processor"}, 0))',
           thresholds=[(None, "green"), (10000, "orange"), (100000, "red")])
    b.stat("Extractions / min", 'sum(rate(streamscale_extraction_attempts_total{outcome="succeeded"}[5m])) * 60')
    b.stat("Extraction failure %", 'sum(rate(streamscale_extraction_attempts_total{outcome="failed"}[15m])) '
           "/ sum(rate(streamscale_extraction_attempts_total[15m]))", "percentunit",
           thresholds=[(None, "green"), (0.1, "orange"), (0.25, "red")])
    b.stat("Open dead letters", 'sum(streamscale_dead_letters{status="open"})', thresholds=RED)
    b.table("Targets", 'up{job!~"prometheus|alertmanager|grafana"}', w=8, h=9,
            description="1 = up, 0 = down.")
    b.ts("Throughput", [("sum(rate(streamscale_events_processed_total[1m]))", "events/s"),
                        ('sum(rate(streamscale_extraction_attempts_total[5m])) * 60', "extraction attempts/min"),
                        ("sum(rate(streamscale_http_requests_total[5m]))", "API requests/s")], w=16, h=9)
    b.ts("Errors", [("sum(rate(streamscale_events_failed_total[5m]))", "events to DLQ/s"),
                    ('sum(rate(streamscale_extraction_attempts_total{outcome="failed"}[5m]))', "extraction failures/s"),
                    ('sum(rate(streamscale_http_requests_total{code=~"5.."}[5m]))', "API 5xx/s")], w=12)
    b.ts("Consumer lag by group", [("sum by (consumergroup) (clamp_min(kafka_consumergroup_lag, 0))", "{{consumergroup}}")], w=12)
    b.alerts()
    return b


def events() -> Board:
    b = Board("streamscale-events", "2. Event pipeline",
              "Generator → Kafka topic events → stream processor → PostgreSQL / Redis / analytics.")
    b.stat("Generated / s", "sum(rate(streamscale_events_generated_total[1m]))", "ops")
    b.stat("Processed / s", "sum(rate(streamscale_events_processed_total[1m]))", "ops")
    b.stat("Duplicates / s", 'sum(rate(streamscale_events_processed_total{outcome="duplicate"}[5m]))', "ops")
    b.stat("To DLQ (1 h)", "sum(increase(streamscale_events_dlq_total[1h]))", thresholds=RED)
    b.stat("Lag", 'sum(clamp_min(kafka_consumergroup_lag{consumergroup="streamscale-processor"}, 0))',
           thresholds=[(None, "green"), (10000, "orange"), (100000, "red")])
    b.stat("p95 end-to-end", p(0.95, "streamscale_event_end_to_end_seconds"), "s",
           description="Event timestamp to stored, including time spent queued in Kafka.")
    b.ts("Received vs processed", [
        ("sum(rate(streamscale_events_generated_total[1m]))", "generated"),
        ("sum(rate(streamscale_events_received_total[1m]))", "received"),
        ("sum by (outcome) (rate(streamscale_events_processed_total[1m]))", "processed {{outcome}}")], "ops")
    b.ts("Processed by type", [("sum by (event_type) (rate(streamscale_events_processed_total[1m]))",
                                "{{event_type}}")], "ops", stack=True)
    b.ts("Processing time", [(p(0.5, "streamscale_event_processing_seconds"), "p50"),
                             (p(0.95, "streamscale_event_processing_seconds"), "p95"),
                             (p(0.99, "streamscale_event_processing_seconds"), "p99")], "s",
         description="Decode, store with retries, real-time and analytics updates for one event.")
    b.ts("End-to-end latency", [(p(0.5, "streamscale_event_end_to_end_seconds"), "p50"),
                                (p(0.95, "streamscale_event_end_to_end_seconds"), "p95")], "s")
    b.ts("Lag by partition", [('clamp_min(kafka_consumergroup_lag{consumergroup="streamscale-processor"}, 0)', "partition {{partition}}"),
                              ("streamscale_kafka_consumer_lag", "processor view {{partition}}")])
    b.ts("Failures", [("sum by (error_class) (rate(streamscale_events_failed_total[5m]))", "{{error_class}}"),
                      ("sum by (reason) (rate(streamscale_events_dlq_total[5m]))", "dlq {{reason}}")], "ops")
    b.ts("Event retention", [("sum by (kind) (increase(streamscale_event_retention_deleted_total[1h]))", "deleted/h {{kind}}"),
                             ("sum by (outcome) (increase(streamscale_event_retention_runs_total[1h]))", "runs/h {{outcome}}")],
         description="Expired rows deleted (EVENTS_RETENTION_DAYS; 0 = off).")
    return b


def extraction() -> Board:
    b = Board("streamscale-extraction", "3. Extraction pipeline",
              "API → Kafka → worker (fetch via egress proxy, parse, render) → PostgreSQL + objects; AI runs.")
    b.stat("Jobs submitted (1 h)", 'sum(increase(streamscale_extraction_jobs_submitted_total{outcome=~"accepted|refresh"}[1h]))')
    b.stat("Jobs completed (1 h)", "sum(increase(streamscale_extraction_jobs_completed_total[1h]))")
    b.stat("Succeeded / min", 'sum(rate(streamscale_extraction_attempts_total{outcome="succeeded"}[5m])) * 60')
    b.stat("Retries (1 h)", "sum(increase(streamscale_extraction_retries_total[1h]))",
           thresholds=[(None, "green"), (20, "orange")])
    b.stat("Open dead letters", 'sum(streamscale_dead_letters{status="open"})', thresholds=RED)
    b.stat("Worker busy", "max(streamscale_worker_busy)", thresholds=[(None, "green"), (1, "blue")],
           description="1 while the worker handles a message.")
    b.ts("Submissions", [("sum by (outcome) (rate(streamscale_extraction_jobs_submitted_total[5m])) * 60", "{{outcome}}"),
                         ("sum by (change_kind) (rate(streamscale_extraction_sources_submitted_total[5m])) * 60",
                          "URLs {{change_kind}}")], "short",
         description="Per minute. URLs reused or joined need no fetch (Phase 10).")
    b.ts("Attempts by outcome", [("sum by (outcome, error_class) (rate(streamscale_extraction_attempts_total[5m])) * 60",
                                  "{{outcome}} {{error_class}}")], stack=True, description="Per minute.")
    b.ts("Duration by stage (p95)", [(p(0.95, "streamscale_extraction_duration_seconds", "stage"), "{{stage}}")], "s")
    b.ts("Duration by connector (p95, parse)",
         [('histogram_quantile(0.95, sum by (le, connector) (rate(streamscale_extraction_duration_seconds_bucket{stage="parse"}[5m])))',
           "{{connector}}")], "s")
    b.ts("Jobs completed", [("sum by (status) (rate(streamscale_extraction_jobs_completed_total[15m])) * 60", "{{status}}")],
         description="Per minute.")
    b.ts("Worker messages", [("sum by (outcome) (rate(streamscale_worker_messages_total[5m]))", "{{outcome}}"),
                             ("sum(rate(streamscale_crawl_delay_waits_total[5m]))", "crawl-delay waits")], "ops")
    b.ts("Egress decisions", [("sum by (decision) (rate(streamscale_egress_requests_total[5m]))", "{{decision}}")],
         "ops", stack=True)
    b.ts("Rendering", [("sum by (outcome) (rate(streamscale_render_total[5m]))", "{{outcome}}"),
                       (p(0.95, "streamscale_render_seconds"), "p95 seconds")])
    b.ts("Sweeper and cleanup", [("sum by (action) (rate(streamscale_extraction_sweeper_actions_total[15m]))", "{{action}}"),
                                 ("sum(rate(streamscale_cleanup_objects_deleted_total[1h]))", "objects cleaned")])
    b.ts("AI runs", [("sum by (feature, status) (rate(streamscale_ai_runs_total[15m])) * 60", "{{feature}} {{status}}")],
         description="Per minute.")
    b.row("Website reports")
    b.ts("Reports started and ended (1 h)", [("sum(increase(streamscale_site_reports_started_total[1h]))", "started"),
                                            ("sum by (reason) (increase(streamscale_site_reports_ended_total[1h]))", "{{reason}}")])
    b.ts("Report duration (6 h)", [(p(q, "streamscale_site_report_duration_seconds").replace("[5m]", "[6h]"), name)
                                   for q, name in ((0.5, "median"), (0.95, "p95"))], "s")
    b.ts("Report pages read", [("sum by (outcome) (rate(streamscale_site_report_page_attempts_total[5m])) * 60", "{{outcome}}")],
         description="Per minute. Failures are mostly broken links of the websites themselves.")
    b.ts("Report steps", [("sum by (outcome) (rate(streamscale_site_report_steps_total[5m]))", "{{outcome}}")], "ops")
    b.ts("Website checks", [("sum by (result) (rate(streamscale_site_checks_total[15m])) * 60", "{{result}}"),
                            ("max(streamscale_site_checks_overdue)", "overdue"),
                            ("sum(rate(streamscale_site_check_errors_total[15m])) * 60", "errors")],
         description="Per minute; overdue: watched websites whose check is late. Down means the websites, not StreamScale.")
    return b


def kafka() -> Board:
    b = Board("streamscale-kafka", "4. Kafka", "Brokers, topic throughput and consumer-group lag (kafka-exporter).")
    b.stat("Brokers", "kafka_brokers", thresholds=[(None, "red"), (1, "green")])
    b.stat("Topics", "count(count by (topic) (kafka_topic_partition_current_offset))")
    b.stat("Total lag", "sum(clamp_min(kafka_consumergroup_lag, 0))", thresholds=[(None, "green"), (10000, "orange"), (100000, "red")])
    b.stat("Messages / s in", "sum(rate(kafka_topic_partition_current_offset[1m]))", "ops")
    b.stat("Produce errors (1 h)", "sum(increase(streamscale_kafka_produce_errors_total[1h]))", thresholds=RED)
    b.stat("Exporter up", 'up{job="kafka"}', mappings=UPDOWN, thresholds=[(None, "red"), (1, "green")])
    b.ts("Produced per topic", [("sum by (topic) (rate(kafka_topic_partition_current_offset[5m]))", "{{topic}}")], "ops")
    b.ts("Consumed per group", [("sum by (consumergroup, topic) (rate(kafka_consumergroup_current_offset[5m]))",
                                 "{{consumergroup}} / {{topic}}")], "ops")
    b.ts("Lag per group", [("sum by (consumergroup) (clamp_min(kafka_consumergroup_lag, 0))", "{{consumergroup}}")])
    b.ts("Lag per partition", [("clamp_min(kafka_consumergroup_lag, 0)", "{{consumergroup}} {{topic}}/{{partition}}")])
    b.table("Retained messages per topic",
            "sum by (topic) (kafka_topic_partition_current_offset - kafka_topic_partition_oldest_offset)", w=12)
    b.ts("Service produce latency (p95)", [(p(0.95, "streamscale_kafka_produce_seconds", "job"), "{{job}}")], "s")
    return b


def workers() -> Board:
    b = Board("streamscale-workers", "5. Worker performance", "CPU, memory, restarts and in-flight work per service.")
    b.ts("CPU (cores)", [("sum by (job) (rate(process_cpu_seconds_total[2m]))", "{{job}}")], "short")
    b.ts("Resident memory", [("sum by (job) (process_resident_memory_bytes)", "{{job}}")], "bytes")
    b.table("Uptime", "time() - process_start_time_seconds", w=8)
    b.ts("Restarts (30 min)", [("changes(process_start_time_seconds[30m])", "{{job}}")], w=8)
    b.ts("Open file descriptors", [("process_open_fds", "{{job}}")], w=8)
    b.ts("In-flight work", [("sum(streamscale_http_inflight_requests)", "API requests"),
                            ("sum(streamscale_egress_inflight)", "egress connections"),
                            ("max(streamscale_worker_busy)", "worker busy"),
                            ("max(streamscale_render_queue_depth)", "render queue")])
    b.ts("Extraction stage time (avg)",
         [("sum by (stage) (rate(streamscale_extraction_duration_seconds_sum[5m])) "
           "/ sum by (stage) (rate(streamscale_extraction_duration_seconds_count[5m]))", "{{stage}}")], "s")
    b.ts("Go goroutines", [("go_goroutines", "{{job}}")], w=12)
    b.ts("Browser restarts", [("sum by (reason) (increase(streamscale_browser_restarts_total[30m]))", "{{reason}}")], w=12)
    return b


def database() -> Board:
    b = Board("streamscale-database", "6. Database", "PostgreSQL server (postgres-exporter) and the services' pools.")
    b.stat("PostgreSQL", "pg_up", mappings=UPDOWN, thresholds=[(None, "red"), (1, "green")])
    b.stat("Connections used", "sum(pg_stat_activity_count) / max(pg_settings_max_connections)", "percentunit",
           thresholds=[(None, "green"), (0.7, "orange"), (0.85, "red")])
    b.stat("Database size", 'pg_database_size_bytes{datname="streamscale"}', "bytes")
    b.stat("Commits / s", 'sum(rate(pg_stat_database_xact_commit{datname="streamscale"}[5m]))', "ops")
    b.stat("Rollbacks / s", 'sum(rate(pg_stat_database_xact_rollback{datname="streamscale"}[5m]))', "ops")
    b.stat("Deadlocks (1 h)", 'sum(increase(pg_stat_database_deadlocks{datname="streamscale"}[1h]))', thresholds=RED)
    b.ts("Server connections by state", [("sum by (state) (pg_stat_activity_count)", "{{state}}"),
                                         ("max(pg_settings_max_connections)", "max")])
    b.ts("Pool connections", [('streamscale_db_pool_connections{state="acquired"}', "{{job}}/{{pool}} acquired"),
                              ('streamscale_db_pool_connections{state="max"}', "{{job}}/{{pool}} max")])
    b.ts("Pool waits", [("sum by (job, pool) (rate(streamscale_db_pool_empty_acquires_total[5m]))", "{{job}}/{{pool}} waits/s"),
                        ("sum by (job, pool) (rate(streamscale_db_pool_acquire_wait_seconds_total[5m]))",
                         "{{job}}/{{pool}} wait s/s")])
    b.ts("Query latency p95 by operation", [(p(0.95, "streamscale_db_query_seconds", "job, operation"),
                                              "{{job}} {{operation}}")], "s")
    b.ts("Queries / s", [("sum by (job) (rate(streamscale_db_query_seconds_count[5m]))", "{{job}}")], "ops")
    b.ts("Query errors / s", [('sum by (job, operation) (rate(streamscale_db_query_seconds_count{outcome="error"}[5m]))',
                               "{{job}} {{operation}}")], "ops")
    return b


def redis() -> Board:
    b = Board("streamscale-redis", "7. Redis", "Redis server (redis-exporter) and command latency seen by services.")
    b.stat("Redis", "redis_up", mappings=UPDOWN, thresholds=[(None, "red"), (1, "green")])
    b.stat("Memory", "redis_memory_used_bytes", "bytes")
    b.stat("Clients", "redis_connected_clients")
    b.stat("Commands / s", "rate(redis_commands_processed_total[1m])", "ops")
    b.stat("Hit ratio", "rate(redis_keyspace_hits_total[5m]) / (rate(redis_keyspace_hits_total[5m]) + "
           "rate(redis_keyspace_misses_total[5m]))", "percentunit")
    b.stat("Client errors (1 h)", "sum(increase(streamscale_redis_errors_total[1h]))", thresholds=RED)
    b.ts("Client latency p99 by command", [(p(0.99, "streamscale_redis_command_seconds", "command"), "{{command}}")], "s")
    b.ts("Client latency p99 by service", [(p(0.99, "streamscale_redis_command_seconds", "job"), "{{job}}")], "s")
    b.ts("Server time per command", [("rate(redis_commands_duration_seconds_total[5m]) / rate(redis_commands_total[5m])",
                                      "{{cmd}}")], "s")
    b.ts("Client errors", [("sum by (job, command) (rate(streamscale_redis_errors_total[5m]))", "{{job}} {{command}}")],
         "ops")
    return b


def errors() -> Board:
    b = Board("streamscale-errors", "8. Errors and retries", "Failures by class and code, retries, DLQ growth.")
    b.stat("Extraction failure %", 'sum(rate(streamscale_extraction_attempts_total{outcome="failed"}[15m])) '
           "/ sum(rate(streamscale_extraction_attempts_total[15m]))", "percentunit",
           thresholds=[(None, "green"), (0.1, "orange"), (0.25, "red")])
    b.stat("Retry %", "sum(rate(streamscale_extraction_retries_total[15m])) "
           "/ sum(rate(streamscale_extraction_attempts_total[15m]))", "percentunit",
           thresholds=[(None, "green"), (0.15, "orange"), (0.3, "red")])
    b.stat("API 5xx %", 'sum(rate(streamscale_http_requests_total{code=~"5.."}[10m])) '
           "/ sum(rate(streamscale_http_requests_total[10m]))", "percentunit",
           thresholds=[(None, "green"), (0.01, "orange"), (0.05, "red")])
    b.stat("Open dead letters", 'sum(streamscale_dead_letters{status="open"})', thresholds=RED)
    b.stat("Events to DLQ (1 h)", "sum(increase(streamscale_events_dlq_total[1h]))", thresholds=RED)
    b.stat("AI failures (1 h)", "sum(increase(streamscale_ai_errors_total[1h]))", thresholds=RED)
    b.ts("Extraction failures by code", [('sum by (error_code) (rate(streamscale_extraction_attempts_total{outcome="failed"}[15m])) * 60',
                                          "{{error_code}}")], stack=True, description="Per minute.")
    b.ts("Retries by code", [("sum by (error_code) (rate(streamscale_extraction_retries_total[15m])) * 60", "{{error_code}}")],
         stack=True, description="Per minute.")
    b.ts("Parse failures by connector", [("sum by (connector, error_code) (rate(streamscale_parse_failures_total[15m])) * 60",
                                          "{{connector}} {{error_code}}")])
    b.ts("Browser failures", [("sum by (error_code) (rate(streamscale_browser_failures_total[15m])) * 60", "worker {{error_code}}"),
                              ('sum by (outcome) (rate(streamscale_render_total{outcome!="ok"}[15m])) * 60', "renderer {{outcome}}")])
    b.ts("Dead letters", [("sum by (topic, status) (streamscale_dead_letters)", "{{topic}} {{status}}"),
                          ("sum by (reason) (increase(streamscale_dead_letters_recorded_total[1h]))", "recorded/h {{reason}}")])
    b.ts("HTTP errors by route", [('sum by (route, code) (rate(streamscale_http_requests_total{code=~"[45].."}[5m]))',
                                   "{{code}} {{route}}")], "ops")
    b.ts("Event pipeline failures", [("sum by (reason) (rate(streamscale_events_dlq_total[5m]))", "{{reason}}")], "ops")
    b.ts("AI errors by code", [("sum by (feature, error_code) (rate(streamscale_ai_errors_total[15m])) * 60",
                                "{{feature}} {{error_code}}")])
    b.alerts()
    return b


def visits() -> Board:
    b = Board("streamscale-visits", "9. Website visits",
              "Website → collector → Kafka site.events → stream processor → PostgreSQL. Never shows a website or visitor.")
    b.stat("Accepted / s", 'sum(rate(streamscale_collector_requests_total{outcome="accepted"}[5m]))', "ops")
    b.stat("Stored / s", 'sum(rate(streamscale_site_visits_total{outcome="stored"}[5m]))', "ops")
    b.stat("Lost (24 h)", "sum(increase(streamscale_collector_visits_lost_total[24h]))"
           ' + sum(increase(streamscale_collector_requests_total{outcome="queue_full"}[24h]))', thresholds=RED)
    b.stat("Waiting for PostgreSQL", "max(streamscale_site_visits_waiting)", thresholds=RED,
           description="1 while visits wait in Kafka because they cannot be stored.")
    b.stat("Lag", 'sum(clamp_min(kafka_consumergroup_lag{consumergroup="streamscale-visits"}, 0))',
           thresholds=[(None, "green"), (10000, "orange"), (100000, "red")])
    b.stat("Country database age", "max(time() - (streamscale_collector_country_db_built_seconds > 0))", "s",
           thresholds=[(None, "green"), (45 * 86400, "orange")], description="Empty: none, countries are unknown.")
    b.ts("What became of requests", [("sum by (outcome) (rate(streamscale_collector_requests_total[5m]))", "{{outcome}}")],
         "ops", stack=True, description="address_limited and site_limited rise in a flood.")
    b.ts("What became of visits from Kafka", [("sum by (outcome) (rate(streamscale_site_visits_total[5m]))", "{{outcome}}")],
         "ops", stack=True)
    b.ts("Collector queue", [("sum(streamscale_collector_queue_visits)", "visits waiting for Kafka")],
         description="At most 20,000 per copy, for at most a minute.")
    b.ts("Collector memory and CPU", [('sum(process_resident_memory_bytes{job="collector"}) / 1048576', "MiB"),
                                      ('100 * sum(rate(process_cpu_seconds_total{job="collector"}[5m]))', "% of one CPU")])
    b.ts("Computing a day", [(p(0.5, "streamscale_site_day_compute_seconds"), "p50"),
                             (p(0.95, "streamscale_site_day_compute_seconds"), "p95")], "s")
    b.ts("Totals and deletion", [("sum by (outcome) (increase(streamscale_site_totals_runs_total[1h]))", "runs/h {{outcome}}"),
                                 ("sum by (kind) (increase(streamscale_site_retention_deleted_total[1h]))", "deleted/h {{kind}}")])
    return b


# P1-2: the service level objectives of slo.yml (docs/guides/operations.md#service-level-objectives).
SLOS = [("api-availability", "API availability", 0.995), ("api-latency", "API under 300 ms", 0.95),
        ("report-completion", "Reports in 30 min", 0.95), ("check-freshness", "Checks on time", 0.99),
        ("guide-answer", "Answers in 60 s", 0.90)]


def service_levels() -> Board:
    b = Board("streamscale-slo", "10. Service levels",
              "Objectives over 30 days and how fast their error budget burns (1 = spent in exactly 30 days). "
              "Prometheus keeps 7 days here, so the figures cover at most the last 7.")
    for slo, title, target in SLOS:
        b.stat(f"{title} (7 d)", f'1 - avg_over_time(slo:error_ratio:rate1h{{slo="{slo}"}}[7d])', "percentunit",
               w=24 // len(SLOS) if slo != "guide-answer" else 24 - 4 * (24 // len(SLOS)),
               thresholds=[(None, "red"), (target, "green")],
               description=f"Good share over the last 7 days, hour by hour; the objective is {target * 100:g} %.")
    b.ts("Burn rate, 1 h", [(f'slo:error_ratio:rate1h / on (slo) group_left (1 - slo:objective:ratio)', "{{slo}}")], w=12,
         description="14.4 for an hour pages (with the last 5 minutes); 6 for 6 hours warns.")
    b.ts("Burn rate, 6 h", [(f'slo:error_ratio:rate6h / on (slo) group_left (1 - slo:objective:ratio)', "{{slo}}")], w=12)
    b.ts("API latency", [(p(0.95, "streamscale_http_request_seconds", "route"), "p95 {{route}}")], "s", w=12,
         description="Slowest routes first in the tooltip. The objective counts requests under 300 ms.")
    b.ts("Report and answer waits", [(p(0.95, "streamscale_site_report_duration_seconds").replace("[5m]", "[6h]"), "report p95"),
                                     (p(0.9, "streamscale_ai_guide_wait_seconds", "feature").replace("[5m]", "[1h]"),
                                      "p90 {{feature}}")], "s", w=12)
    b.ts("Events counted", [("slo:events:rate1h * 3600", "per hour {{slo}}")], w=24,
         description="Too few events in a window keep its alerts quiet (see the operations guide).")
    b.alerts()
    return b


BOARDS = [("01-system-overview", overview), ("02-event-pipeline", events), ("03-extraction-pipeline", extraction),
          ("04-kafka", kafka), ("05-worker-performance", workers), ("06-database", database), ("07-redis", redis),
          ("08-errors-and-retries", errors), ("09-website-visits", visits), ("10-service-levels", service_levels)]


def main() -> None:
    boards = {f"{name}.json": json.dumps(build().json(), indent=2, sort_keys=True) + "\n" for name, build in BOARDS}
    if sys.argv[1:] == ["--check"]:
        there = {p.name: p.read_text() for p in OUT.glob("*.json")}
        stale = sorted(n for n in boards.keys() | there.keys() if boards.get(n) != there.get(n))
        if stale:
            sys.exit(f"dashboards differ from this script: {', '.join(stale)} (run make monitoring-dashboards)")
        return
    OUT.mkdir(exist_ok=True)
    for name, text in boards.items():
        (OUT / name).write_text(text)
    print(f"wrote {len(boards)} dashboards to {OUT}")


if __name__ == "__main__":
    main()
