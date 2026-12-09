"""Phase 11.3: AI worker trace propagation (trigger, queued run, query embedding, logs)."""

from __future__ import annotations

import dataclasses
import json
import logging
import urllib.request

import pytest
from opentelemetry import trace
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from streamscale_intelligence import tracing
from streamscale_intelligence.health import serve
from streamscale_intelligence.log import JSONFormatter

from .helpers import ScriptedModel
from .test_runner import Store, run, runner
from .test_triggers import Store as TriggerStore
from .test_triggers import handler, msg, processed

TRACE = "4bf92f3577b34da6a3ce929d0e0e4736"
PARENT = f"00-{TRACE}-00f067aa0ba902b7-01"

_EXPORTER = InMemorySpanExporter()
_provider = TracerProvider()
_provider.add_span_processor(SimpleSpanProcessor(_EXPORTER))
trace.set_tracer_provider(_provider)


@pytest.fixture(autouse=True)
def spans() -> InMemorySpanExporter:
    _EXPORTER.clear()
    return _EXPORTER


def test_trigger_continues_the_extraction_trace(spans: InMemorySpanExporter) -> None:
    h, _ = handler(TriggerStore({"version": 1, "features": ["summary"]}))
    h.handle(dataclasses.replace(msg(processed()), headers={"traceparent": PARENT}))
    (span,) = [s for s in spans.get_finished_spans() if s.name == "ai trigger"]
    assert format(span.context.trace_id, "032x") == TRACE and span.kind == trace.SpanKind.CONSUMER


def test_queued_run_continues_the_trace_that_queued_it(spans: InMemorySpanExporter) -> None:
    r, _, _ = runner(
        Store(dataclasses.replace(run(), trace_parent=PARENT)),
        ScriptedModel({"summary": "StreamScale processes events and stores results."}),
    )
    r.run_once()
    (span,) = [s for s in spans.get_finished_spans() if s.name == "ai run summary"]
    assert format(span.context.trace_id, "032x") == TRACE
    assert span.attributes["job_id"] == "j1" and span.attributes["ai.feature"] == "summary"
    # Without a stored trace the run starts its own trace.
    spans.clear()
    r, _, _ = runner(Store(run()), ScriptedModel({"summary": "StreamScale processes events and stores results."}))
    r.run_once()
    (span,) = [s for s in spans.get_finished_spans() if s.name == "ai run summary"]
    assert span.parent is None


def test_embed_endpoint_joins_the_search_trace(spans: InMemorySpanExporter) -> None:
    srv = serve("127.0.0.1:0", lambda: (True, {}), lambda _t: {"vector": [0.1]})
    try:
        req = urllib.request.Request(
            f"http://127.0.0.1:{srv.server_address[1]}/internal/embed",
            data=json.dumps({"text": "birds"}).encode(),
            method="POST",
            headers={"traceparent": PARENT},
        )
        urllib.request.urlopen(req, timeout=5).read()
    finally:
        srv.shutdown()
    (span,) = [s for s in spans.get_finished_spans() if s.name == "ai embed query"]
    assert format(span.context.trace_id, "032x") == TRACE
    assert all("birds" not in str(v) for v in (span.attributes or {}).values())  # never the query text


def test_logs_carry_trace_ids() -> None:
    fmt = JSONFormatter("intelligence-worker")
    rec = logging.LogRecord("x", logging.INFO, "", 0, "hello", (), None)
    with tracing.tracer().start_as_current_span("s", context=tracing.extract_headers({"traceparent": PARENT})):
        out = json.loads(fmt.format(rec))
    assert out["trace_id"] == TRACE and "span_id" in out
    assert tracing.current_traceparent() is None  # outside a span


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
