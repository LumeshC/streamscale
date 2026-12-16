"""Phase 11: worker metrics (registration, increments, label policy), /metrics, log fields."""

from __future__ import annotations

import json
import re
import urllib.error
import urllib.request

import pytest
from prometheus_client import CollectorRegistry

from streamscale_extraction import contract, metrics
from streamscale_extraction.health import serve
from streamscale_extraction.loop import ConsumerLoop
from streamscale_extraction.metrics import Metrics
from tests.conftest import Harness, Site, fixture_bytes, job_message
from tests.unit.test_worker import incoming, setup_source

URL = "https://site.example/article?token=SECRET123"
UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
ALLOWED_LABELS = {
    "topic",
    "outcome",
    "error_class",
    "error_code",
    "connector",
    "stage",
    "source_type",
    "status",
    "reason",
    "operation",
    "command",
    "le",
}


def value(m: Metrics, name: str, **labels: str) -> float:
    v = m.registry.get_sample_value(name, labels)
    return 0.0 if v is None else v


def assert_label_policy(m: Metrics) -> None:
    text = m.text().decode()
    for line in text.splitlines():
        if line.startswith("#") or not line.startswith("streamscale_"):
            continue
        for k, v in re.findall(r'(\w+)="([^"]*)"', line):
            assert k in ALLOWED_LABELS, f"label {k} not allowed: {line}"
            assert not UUID.search(v) and "://" not in v and "?" not in v and len(v) <= 64, line


def test_metrics_are_registered() -> None:
    m = Metrics(CollectorRegistry())
    m.attempts.labels("succeeded", "none", "none").inc()
    text = m.text().decode()
    for name in (
        "streamscale_worker_messages_total",
        "streamscale_extraction_attempts_total",
        "streamscale_extraction_retries_total",
        "streamscale_extraction_duration_seconds",
        "streamscale_extraction_jobs_completed_total",
        "streamscale_extraction_dlq_total",
        "streamscale_browser_failures_total",
        "streamscale_parse_failures_total",
        "streamscale_crawl_delay_waits_total",
        "streamscale_kafka_produced_total",
        "streamscale_db_query_seconds",
        "streamscale_redis_command_seconds",
    ):
        assert f"# TYPE {name.removesuffix('_total')}" in text, name


def test_success_counts_attempt_stages_and_job(site: Site, harness: Harness, mx: Metrics) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert (
        value(mx, "streamscale_extraction_attempts_total", outcome="succeeded", error_class="none", error_code="none")
        == 1
    )
    for stage in ("fetch", "parse", "persist"):
        assert value(mx, "streamscale_extraction_duration_seconds_count", connector="json", stage=stage) == 1, stage
    assert value(mx, "streamscale_extraction_bytes_fetched_count", source_type="json") == 1
    assert value(mx, "streamscale_extraction_jobs_completed_total", status="succeeded") == 1
    assert_label_policy(mx)


def test_failures_retries_and_dlq(site: Site, harness: Harness, mx: Metrics) -> None:
    site.add(URL, status=502)
    first = job_message(URL)
    setup_source(harness, first)
    harness.worker.handle(incoming(first))
    assert value(mx, "streamscale_extraction_retries_total", error_code="http_502") == 1
    last = job_message(URL, attempt=3, max_attempts=3)
    setup_source(harness, last, status="retry_scheduled", attempts=2)
    harness.worker.handle(incoming(last, topic="extraction.retry"))
    assert (
        value(
            mx,
            "streamscale_extraction_attempts_total",
            outcome="failed",
            error_class="transient",
            error_code="http_502",
        )
        == 2
    )
    assert value(mx, "streamscale_extraction_dlq_total", reason="retries_exhausted") == 1
    assert value(mx, "streamscale_extraction_jobs_completed_total", status="failed") == 1
    assert_label_policy(mx)


def test_site_report_pages_are_counted_apart(site: Site, harness: Harness, mx: Metrics) -> None:
    site.add(URL, status=404)
    doc = job_message(URL, api_key_id=contract.SITE_REPORT_CREDENTIAL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert value(mx, "streamscale_site_report_page_attempts_total", outcome="failed", error_code="not_found") == 1
    text = mx.text().decode()
    assert 'streamscale_extraction_attempts_total{error_class="permanent"' not in text
    assert value(mx, "streamscale_extraction_jobs_completed_total", status="failed") == 0
    assert_label_policy(mx)


def test_parse_failures_are_counted_by_connector(site: Site, harness: Harness, mx: Metrics) -> None:
    site.add(URL, b"{not json", headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert value(mx, "streamscale_parse_failures_total", connector="json", error_code="parse_error") == 1


def test_loop_outcomes_and_crawl_delay(site: Site, harness: Harness, mx: Metrics) -> None:
    site.add("https://polite.example/robots.txt", "User-agent: *\nCrawl-delay: 30\n")
    for p in ("a", "b"):
        site.add(
            f"https://polite.example/{p}", fixture_bytes("data.json"), headers={"content-type": "application/json"}
        )
    a, b = job_message("https://polite.example/a"), job_message("https://polite.example/b")
    setup_source(harness, a)
    setup_source(harness, b)

    class Msg:
        def __init__(self, doc: dict, off: int) -> None:
            self.doc, self.off = doc, off

        def topic(self) -> str:
            return "extraction.jobs"

        def partition(self) -> int:
            return 0

        def offset(self) -> int:
            return self.off

        def key(self) -> bytes:
            return self.doc["source_id"].encode()

        def value(self) -> bytes:
            return json.dumps(self.doc).encode()

    class Consumer:
        def pause(self, *_: object) -> None: ...
        def seek(self, *_: object) -> None: ...
        def commit(self, **_: object) -> None: ...

    loop = ConsumerLoop(Consumer(), harness.worker, sleep=lambda _s: None)
    loop.process(Msg(a, 1))
    loop.process(Msg(b, 2))
    assert value(mx, "streamscale_worker_messages_total", topic="extraction.jobs", outcome="processed") == 1
    assert value(mx, "streamscale_worker_messages_total", topic="extraction.jobs", outcome="delayed") == 1
    assert value(mx, "streamscale_crawl_delay_waits_total") == 1
    assert value(mx, "streamscale_worker_busy") == 0


def test_health_server_serves_metrics(mx: Metrics) -> None:
    mx.crawl_waits.inc()
    srv = serve("127.0.0.1:0", lambda: (True, {}))
    try:
        port = srv.server_address[1]
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/metrics", timeout=5) as r:
            body = r.read().decode()
            assert r.headers["Content-Type"].startswith("text/plain")
        assert "streamscale_crawl_delay_waits_total 1.0" in body
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/readyz", timeout=5) as r:
            assert json.loads(r.read())["status"] == "ready"
    finally:
        srv.shutdown()


def test_healthz_fails_when_the_work_loop_stalls() -> None:
    state = {"alive": True}
    srv = serve("127.0.0.1:0", lambda: (True, {}), lambda: (state["alive"], "work loop silent for 700 s"))
    try:
        url = f"http://127.0.0.1:{srv.server_address[1]}/healthz"
        with urllib.request.urlopen(url, timeout=5) as r:
            assert json.loads(r.read())["status"] == "ok"
        state["alive"] = False
        with pytest.raises(urllib.error.HTTPError) as exc:
            urllib.request.urlopen(url, timeout=5)
        assert exc.value.code == 503
        assert json.loads(exc.value.read())["status"] == "stalled"
    finally:
        srv.shutdown()


def test_failure_log_carries_ids_and_error_fields(
    site: Site, harness: Harness, caplog: pytest.LogCaptureFixture
) -> None:
    site.add(URL, status=404)
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    rec = next(r for r in caplog.records if r.getMessage() == "extraction attempt failed")
    assert rec.job_id == doc["job_id"] and rec.source_id == doc["source_id"]  # type: ignore[attr-defined]
    assert rec.error_code == "not_found" and rec.error_class == "permanent"  # type: ignore[attr-defined]
    assert "SECRET123" not in caplog.text


def test_error_code_label_is_bounded() -> None:
    assert metrics.error_code("http_503") == "http_503"
    assert metrics.error_code("parse_error") == "parse_error"
    assert metrics.error_code("made-up: https://x") == "other"
    assert metrics.error_code(None) == "none"
