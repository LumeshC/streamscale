"""OpenTelemetry tracing (Phase 11.3). W3C trace context travels in Kafka message headers and
HTTP headers; spans are exported over OTLP/HTTP only with OTEL_ENABLED=true. Span attributes
never carry URLs with query strings, owners, page text or prompts."""

from __future__ import annotations

import os
from collections.abc import Iterable, Mapping
from typing import Any

from opentelemetry import context as otel_context
from opentelemetry import propagate, trace
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.sdk.trace.sampling import ALWAYS_OFF, ParentBased, TraceIdRatioBased

_SCOPE = "streamscale"


def passthrough_provider() -> TracerProvider:
    """A provider that exports nothing and starts no traces of its own, but continues sampled
    parents, so trace context still flows through this service to the next one. (The API's
    no-op tracer would drop the incoming context.)"""
    return TracerProvider(sampler=ParentBased(ALWAYS_OFF))


def setup(service: str) -> None:
    """Install the tracer provider: exporting with OTEL_ENABLED=true, pass-through otherwise."""
    if os.environ.get("OTEL_ENABLED", "false").lower() != "true":
        trace.set_tracer_provider(passthrough_provider())
        return
    from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter

    endpoint = os.environ.get("OTEL_EXPORTER_OTLP_ENDPOINT", "http://otel-collector:4318").rstrip("/")
    try:
        ratio = min(max(float(os.environ.get("OTEL_SAMPLE_RATIO", "1")), 0.0), 1.0)
    except ValueError:
        ratio = 1.0
    provider = TracerProvider(
        resource=Resource.create({"service.name": service}), sampler=ParentBased(TraceIdRatioBased(ratio))
    )
    provider.add_span_processor(BatchSpanProcessor(OTLPSpanExporter(endpoint=f"{endpoint}/v1/traces")))
    trace.set_tracer_provider(provider)


def tracer() -> trace.Tracer:
    return trace.get_tracer(_SCOPE)


def extract_headers(headers: Mapping[str, str] | None) -> otel_context.Context:
    """Context of the remote span in message or HTTP headers (empty context if none)."""
    return propagate.extract(dict(headers or {}))


def kafka_headers(raw: Iterable[tuple[str, bytes | None]] | None) -> dict[str, str]:
    """confluent-kafka headers as a str dict (trace headers only)."""
    out: dict[str, str] = {}
    for k, v in raw or []:
        if k in ("traceparent", "tracestate") and v is not None:
            out[k] = v.decode(errors="replace")
    return out


def inject(headers: dict[str, str]) -> dict[str, str]:
    """Adds the current trace context to headers (in place) and returns them."""
    propagate.inject(headers)
    return headers


def current_traceparent() -> str | None:
    carrier: dict[str, str] = {}
    propagate.inject(carrier)
    return carrier.get("traceparent")


def ids() -> dict[str, Any]:
    """trace_id/span_id of the current span, for log records."""
    sc = trace.get_current_span().get_span_context()
    if not sc.is_valid:
        return {}
    return {"trace_id": format(sc.trace_id, "032x"), "span_id": format(sc.span_id, "016x")}


def error(span: trace.Span, code: str) -> None:
    """Marks a span failed with a bounded code (never a raw message)."""
    span.set_status(trace.Status(trace.StatusCode.ERROR, code))
    span.set_attribute("error.type", code)
