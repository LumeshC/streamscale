"""Phase 11.3: trace propagation through the worker (Kafka headers in, spans, headers out)."""

from __future__ import annotations

import json
import logging

import httpx
import pytest
from opentelemetry import trace
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from streamscale_extraction import tracing
from streamscale_extraction.kafka_io import OutboundProducer
from streamscale_extraction.log import JSONFormatter
from streamscale_extraction.render import RendererClient
from tests.conftest import Harness, Site, fixture_bytes, job_message
from tests.unit.test_worker import incoming, setup_source

TRACE = "4bf92f3577b34da6a3ce929d0e0e4736"
PARENT = f"00-{TRACE}-00f067aa0ba902b7-01"
URL = "https://site.example/article?token=SECRET123"

_EXPORTER = InMemorySpanExporter()
_provider = TracerProvider()
_provider.add_span_processor(SimpleSpanProcessor(_EXPORTER))
trace.set_tracer_provider(_provider)


@pytest.fixture(autouse=True)
def spans() -> InMemorySpanExporter:
    _EXPORTER.clear()
    return _EXPORTER


def test_attempt_continues_the_request_trace(site: Site, harness: Harness, spans: InMemorySpanExporter) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    msg = incoming(doc)
    msg.headers = {"traceparent": PARENT}
    harness.worker.handle(msg)

    by_name = {s.name: s for s in spans.get_finished_spans()}
    attempt = by_name["extraction attempt"]
    assert format(attempt.context.trace_id, "032x") == TRACE
    assert attempt.parent is not None and format(attempt.parent.span_id, "016x") == "00f067aa0ba902b7"
    assert attempt.kind == trace.SpanKind.CONSUMER
    assert attempt.attributes["job_id"] == doc["job_id"] and attempt.attributes["extraction.outcome"] == "succeeded"
    for child in ("extraction fetch", "extraction parse", "extraction persist"):
        assert by_name[child].parent.span_id == attempt.context.span_id, child  # type: ignore[union-attr]
    # Every span is in the same trace; no URL, query string or token in any attribute.
    for s in spans.get_finished_spans():
        assert format(s.context.trace_id, "032x") == TRACE
        for v in (s.attributes or {}).values():
            assert "SECRET123" not in str(v) and "://" not in str(v)


def test_failed_attempt_marks_the_span(site: Site, harness: Harness, spans: InMemorySpanExporter) -> None:
    site.add(URL, status=404)
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    attempt = next(s for s in spans.get_finished_spans() if s.name == "extraction attempt")
    assert attempt.status.status_code == trace.StatusCode.ERROR and attempt.attributes["error.type"] == "not_found"


def test_db_calls_are_child_spans(site: Site, harness: Harness, spans: InMemorySpanExporter) -> None:
    from streamscale_extraction.db import DB

    class Conn:
        closed = False
        broken = False

        def transaction(self) -> object:
            raise RuntimeError("stop")  # the span is what we look at

    db = DB.__new__(DB)
    db._conn = Conn()  # type: ignore[attr-defined]
    with tracing.tracer().start_as_current_span("parent"):
        with pytest.raises(RuntimeError):
            db.job_owner("j")
    names = [s.name for s in spans.get_finished_spans()]
    assert "db job_owner" in names


def test_produced_messages_and_renderer_calls_carry_the_trace(spans: InMemorySpanExporter) -> None:
    class FakeKafka:
        def __init__(self) -> None:
            self.headers: list[list[tuple[str, bytes]]] = []

        def produce(
            self, topic: str, key: bytes, value: bytes, headers: list[tuple[str, bytes]], on_delivery: object
        ) -> None:
            self.headers.append(headers)

        def flush(self, _t: float) -> int:
            return 0

    p = OutboundProducer.__new__(OutboundProducer)
    fk = FakeKafka()
    p._p = fk  # type: ignore[attr-defined]
    seen: dict[str, str] = {}

    def handler(req: httpx.Request) -> httpx.Response:
        seen.update(req.headers)
        return httpx.Response(200, json={"final_url": "https://a.example/", "status": 200, "html": "<p>x</p>"})

    with tracing.tracer().start_as_current_span("attempt", context=tracing.extract_headers({"traceparent": PARENT})):
        p.send([("extraction.completed", "k", b"{}", {"request_id": "r1"})])
        RendererClient("http://renderer.invalid:8085", 30_000, 1000, transport=httpx.MockTransport(handler)).render(
            "https://a.example/"
        )
    hdrs = {k: v.decode() for k, v in fk.headers[0]}
    assert hdrs["request_id"] == "r1" and hdrs["traceparent"].split("-")[1] == TRACE
    assert seen["traceparent"].split("-")[1] == TRACE


def test_logs_carry_trace_ids(spans: InMemorySpanExporter) -> None:
    fmt = JSONFormatter("extraction-worker")
    rec = logging.LogRecord("x", logging.INFO, "", 0, "hello", (), None)
    assert "trace_id" not in json.loads(fmt.format(rec))
    with tracing.tracer().start_as_current_span("s", context=tracing.extract_headers({"traceparent": PARENT})):
        out = json.loads(fmt.format(rec))
    assert out["trace_id"] == TRACE and len(out["span_id"]) == 16 and out["service"] == "extraction-worker"


def test_kafka_header_helper_keeps_trace_headers_only() -> None:
    assert tracing.kafka_headers([("traceparent", PARENT.encode()), ("request_id", b"r"), ("tracestate", None)]) == {
        "traceparent": PARENT
    }
    assert tracing.kafka_headers(None) == {}


def test_passthrough_provider_keeps_the_trace_without_exporting() -> None:
    """Export off: context must still flow (the e2e worker runs this way)."""
    from opentelemetry import propagate

    tp = tracing.passthrough_provider()
    tracer = tp.get_tracer("t")
    parent = tracing.extract_headers({"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"})
    with tracer.start_as_current_span("attempt", context=parent):
        carrier: dict[str, str] = {}
        propagate.inject(carrier)
    assert carrier["traceparent"].split("-")[1] == "4bf92f3577b34da6a3ce929d0e0e4736"
    # It starts no trace of its own.
    with tracer.start_as_current_span("root") as span:
        assert not span.is_recording()
