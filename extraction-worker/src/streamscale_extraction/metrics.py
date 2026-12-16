"""Prometheus metrics (Phase 11). Labels are closed sets only: never URLs, hosts, owners or
job/source IDs (spec §2). Served at /metrics on the health listener."""

from __future__ import annotations

import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from functools import wraps
from typing import Any, TypeVar

from opentelemetry.trace import SpanKind
from prometheus_client import REGISTRY as DEFAULT_REGISTRY
from prometheus_client import CollectorRegistry, Counter, Gauge, Histogram, generate_latest

from . import tracing
from .errors import known_codes

NS = "streamscale"
FAST = (0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120)
SLOW = (0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600)
SIZE = (1e3, 1e4, 5e4, 1e5, 5e5, 1e6, 5e6, 1e7, 5e7)

CONNECTORS = {"html", "json", "rest_api", "xml", "csv", "pdf", "zip", "docx", "xlsx", "image", "rss", "atom", "text"}
SOURCE_TYPES = CONNECTORS
TOPICS = {
    "extraction.jobs",
    "extraction.retry",
    "extraction.documents",
    "extraction.documents.retry",
    "extraction.completed",
    "extraction.failed",
    "extraction.processed",
    "extraction.dlq",
}
JOB_TERMINAL = {"succeeded", "partially_succeeded", "failed"}
PARSE_CODES = {
    "parse_error",
    "parse_timeout",
    "parse_resource_limit",
    "archive_unsafe",
    "encrypted_document",
    "connector_crash",
    "unsupported_content_type",
    "unstorable_content",
}
BROWSER_CODES = {"render_timeout", "render_failed"}


def bounded(v: str | None, allowed: set[str]) -> str:
    return v if v is not None and v in allowed else "other"


def error_code(code: str | None) -> str:
    """Catalog codes and http_NNN pass; anything else is "other"."""
    if code is None:
        return "none"
    if code in known_codes() or (len(code) == 8 and code.startswith("http_") and code[5:].isdigit()):
        return code
    return "other"


class Metrics:
    def __init__(self, registry: CollectorRegistry = DEFAULT_REGISTRY) -> None:
        r = registry
        self.registry = r
        self.messages = Counter(
            f"{NS}_worker_messages_total",
            "Kafka messages handled, by topic and outcome (processed, delayed, skipped, infra_error).",
            ["topic", "outcome"],
            registry=r,
        )
        self.busy = Gauge(f"{NS}_worker_busy", "1 while a message is being handled.", registry=r)
        self.attempts = Counter(
            f"{NS}_extraction_attempts_total",
            "Extraction attempts by outcome, error class and error code.",
            ["outcome", "error_class", "error_code"],
            registry=r,
        )
        # Pages of a website report (Phase 13). Finding broken pages is its purpose, so they are not
        # extraction failures: the failure and retry alerts must not see them.
        self.report_pages = Counter(
            f"{NS}_site_report_page_attempts_total",
            "Attempts to read a page for a website report, by outcome and error code.",
            ["outcome", "error_code"],
            registry=r,
        )
        self.retries = Counter(
            f"{NS}_extraction_retries_total", "Retries scheduled, by error code.", ["error_code"], registry=r
        )
        self.duration = Histogram(
            f"{NS}_extraction_duration_seconds",
            "Time per stage (fetch includes robots.txt; persist includes stored objects).",
            ["connector", "stage"],
            buckets=SLOW,
            registry=r,
        )
        self.bytes = Histogram(
            f"{NS}_extraction_bytes_fetched", "Bytes fetched per attempt.", ["source_type"], buckets=SIZE, registry=r
        )
        self.jobs_completed = Counter(
            f"{NS}_extraction_jobs_completed_total",
            "Jobs that reached a terminal status, by status.",
            ["status"],
            registry=r,
        )
        self.dlq = Counter(f"{NS}_extraction_dlq_total", "Messages sent to extraction.dlq.", ["reason"], registry=r)
        self.browser_failures = Counter(
            f"{NS}_browser_failures_total", "Rendering failures seen by the worker.", ["error_code"], registry=r
        )
        self.parse_failures = Counter(
            f"{NS}_parse_failures_total", "Document parsing failures.", ["connector", "error_code"], registry=r
        )
        self.crawl_waits = Counter(
            f"{NS}_crawl_delay_waits_total", "Messages delayed by robots.txt Crawl-delay.", registry=r
        )
        self.produced = Counter(f"{NS}_kafka_produced_total", "Kafka messages produced.", ["topic"], registry=r)
        self.produce_errors = Counter(
            f"{NS}_kafka_produce_errors_total", "Failed Kafka produce batches.", ["topic"], registry=r
        )
        self.db = Histogram(
            f"{NS}_db_query_seconds",
            "Database calls by operation (the store method) and outcome.",
            ["operation", "outcome"],
            buckets=FAST,
            registry=r,
        )
        self.redis = Histogram(
            f"{NS}_redis_command_seconds", "Redis command duration.", ["command"], buckets=FAST, registry=r
        )
        self.redis_errors = Counter(f"{NS}_redis_errors_total", "Failed Redis commands.", ["command"], registry=r)
        # Known series start at 0 (a counter first seen at N shows no increase in Prometheus).
        for status in JOB_TERMINAL:
            self.jobs_completed.labels(status)
        for topic in ("extraction.jobs", "extraction.retry", "extraction.documents", "extraction.documents.retry"):
            for outcome in ("processed", "delayed", "infra_error"):
                self.messages.labels(topic, outcome)
        for reason in ("retries_exhausted", "malformed_message", "unsupported_schema_version"):
            self.dlq.labels(reason)
        self.attempts.labels("succeeded", "none", "none")

    # ---- helpers ----

    @contextmanager
    def stage(self, connector: str | None, stage: str) -> Iterator[None]:
        t0 = time.monotonic()
        try:
            with tracing.tracer().start_as_current_span(f"extraction {stage}") as span:
                if connector:
                    span.set_attribute("extraction.connector", bounded(connector, CONNECTORS))
                yield
        finally:
            self.duration.labels(bounded(connector, CONNECTORS) if connector else "none", stage).observe(
                time.monotonic() - t0
            )

    def attempt(self, outcome: str, error_class: str | None, code: str | None, connector: str | None) -> None:
        self.attempts.labels(outcome, error_class or "none", error_code(code)).inc()
        if code in PARSE_CODES:
            self.parse_failures.labels(bounded(connector, CONNECTORS), code).inc()
        if code in BROWSER_CODES:
            self.browser_failures.labels(code).inc()

    def report_page(self, outcome: str, code: str | None) -> None:
        self.report_pages.labels(outcome, error_code(code)).inc()

    def job_status(self, status: str | None) -> None:
        if status in JOB_TERMINAL:
            self.jobs_completed.labels(status).inc()

    def text(self) -> bytes:
        return generate_latest(self.registry)


F = TypeVar("F", bound=Callable[..., Any])


def timed_db(metrics: Callable[[], Metrics | None], name: str) -> Callable[[F], F]:
    """Times a store method as operation=name (a fixed set: the method names)."""

    def deco(fn: F) -> F:
        @wraps(fn)
        def wrapper(*args: Any, **kwargs: Any) -> Any:
            m = metrics()
            if m is None:
                return fn(*args, **kwargs)
            t0 = time.monotonic()
            outcome = "error"
            # A child span inside a sampled trace (operation name only, never SQL or values).
            with tracing.tracer().start_as_current_span(
                f"db {name}", kind=SpanKind.CLIENT, attributes={"db.system": "postgresql", "db.operation.name": name}
            ):
                try:
                    out = fn(*args, **kwargs)
                    outcome = "ok"
                    return out
                finally:
                    m.db.labels(name, outcome).observe(time.monotonic() - t0)

        return wrapper  # type: ignore[return-value]

    return deco


_active: list[Metrics] = []


def install(m: Metrics) -> Metrics:
    _active[:] = [m]
    return m


def active() -> Metrics | None:
    return _active[0] if _active else None
