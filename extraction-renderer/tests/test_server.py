from __future__ import annotations

import json
import threading
import urllib.error
import urllib.request
from collections.abc import Iterator
from typing import Any

import pytest

from streamscale_renderer.browser import Job, Pool, RenderError
from streamscale_renderer.config import Config
from streamscale_renderer.server import serve, validate

CFG = Config(timeout_ms=30_000, max_html_bytes=1000)


@pytest.mark.parametrize(
    "body,fragment",
    [
        ([], "JSON object"),
        ({"url": "https://a.example/", "extra": 1}, "unknown fields"),
        ({"url": "ftp://a.example/"}, "http(s)"),
        ({"url": "https://user:pw@a.example/"}, "credentials"),
        ({"url": "https://a.example/" + "a" * 2100}, "2048"),
        ({"url": "https://a.example/", "timeout_ms": 10}, "timeout_ms"),
        ({"url": "https://a.example/", "max_html_bytes": 0}, "max_html_bytes"),
    ],
)
def test_validation(body: Any, fragment: str) -> None:
    with pytest.raises(RenderError) as ei:
        validate(body, CFG)
    assert ei.value.status == 400 and fragment in ei.value.message


def test_validation_defaults_and_clamping() -> None:
    job = validate({"url": "https://a.example/x"}, CFG)
    assert (job.timeout_ms, job.max_html_bytes) == (30_000, 1000)
    job = validate({"url": "https://a.example/x", "timeout_ms": 999_999, "max_html_bytes": 10**9}, CFG)
    assert (job.timeout_ms, job.max_html_bytes) == (30_000, 1000)  # the renderer's limits win


class FakePool(Pool):
    """Answers jobs without a browser."""

    def __init__(self, outcome: dict[str, Any] | RenderError) -> None:
        super().__init__(CFG)
        self.outcome = outcome
        self.ready.set()

    def alive(self) -> bool:
        return True

    def submit(self, job: Job) -> None:
        if isinstance(self.outcome, RenderError):
            job.error = self.outcome
        else:
            job.result = self.outcome
        job.done.set()


@pytest.fixture
def server() -> Iterator[Any]:
    servers = []

    def start(pool: Pool) -> str:
        srv = serve(pool, Config(listen_addr="127.0.0.1:0"))
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        servers.append(srv)
        return f"http://127.0.0.1:{srv.server_address[1]}"

    yield start
    for s in servers:
        s.shutdown()


def post(base: str, body: Any) -> tuple[int, dict[str, Any]]:
    req = urllib.request.Request(
        base + "/render", data=json.dumps(body).encode(), method="POST", headers={"Content-Type": "application/json"}
    )
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


def test_render_ok_and_health(server: Any) -> None:
    base = server(FakePool({"final_url": "https://a.example/", "status": 200, "html": "<p>x</p>"}))
    code, body = post(base, {"url": "https://a.example/"})
    assert code == 200 and body["html"] == "<p>x</p>"
    assert urllib.request.urlopen(base + "/readyz", timeout=5).status == 200


@pytest.mark.parametrize(
    "err,status",
    [
        (RenderError("render_timeout", "t", 504), 504),
        (RenderError("blocked_destination", "b", 403), 403),
        (RenderError("response_too_large", "big", 413), 413),
        (RenderError("render_busy", "busy", 503), 503),
    ],
)
def test_render_errors_mapped(server: Any, err: RenderError, status: int) -> None:
    code, body = post(server(FakePool(err)), {"url": "https://a.example/"})
    assert code == status and body["error"] == err.code


def test_bad_requests(server: Any) -> None:
    base = server(FakePool({}))
    code, body = post(base, {"url": "file:///etc/passwd"})
    assert code == 400 and body["error"] == "bad_request"
    req = urllib.request.Request(base + "/nope", data=b"{}", method="POST")
    with pytest.raises(urllib.error.HTTPError) as ei:
        urllib.request.urlopen(req, timeout=5)
    assert ei.value.code == 404


def test_pool_capacity() -> None:
    pool = Pool(Config(concurrency=1))
    for _ in range(4):
        pool.submit(Job("https://a.example/", 1000, 10))
    with pytest.raises(RenderError) as ei:
        pool.submit(Job("https://a.example/", 1000, 10))
    assert ei.value.code == "render_busy" and ei.value.status == 503


def test_metrics(server: Any) -> None:
    from prometheus_client import CollectorRegistry

    from streamscale_renderer.metrics import Metrics

    m = Metrics(CollectorRegistry())
    pool = FakePool(RenderError("render_timeout", "t", 504))
    srv = serve(pool, Config(listen_addr="127.0.0.1:0"), m)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_address[1]}"
    try:
        post(base, {"url": "https://secret.example/path?token=abc"})
        post(base, {"url": "file:///etc/passwd"})
        body = urllib.request.urlopen(base + "/metrics", timeout=5).read().decode()
    finally:
        srv.shutdown()
    assert 'streamscale_render_total{outcome="render_timeout"} 1.0' in body
    assert 'streamscale_render_total{outcome="bad_request"} 1.0' in body
    assert "streamscale_render_queue_depth" in body
    assert "secret.example" not in body and "token" not in body
    m.rendered("something_new", 0.1)
    assert m.registry.get_sample_value("streamscale_render_total", {"outcome": "other"}) == 1


def test_render_joins_the_callers_trace() -> None:
    from opentelemetry import trace
    from opentelemetry.sdk.trace import TracerProvider
    from opentelemetry.sdk.trace.export import SimpleSpanProcessor
    from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

    exp = InMemorySpanExporter()
    tp = TracerProvider()
    tp.add_span_processor(SimpleSpanProcessor(exp))
    trace.set_tracer_provider(tp)
    srv = serve(FakePool(RenderError("render_timeout", "t", 504)), Config(listen_addr="127.0.0.1:0"))
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_address[1]}"
    req = urllib.request.Request(
        base + "/render",
        data=json.dumps({"url": "https://a.example/x?token=s"}).encode(),
        method="POST",
        headers={
            "Content-Type": "application/json",
            "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
        },
    )
    try:
        with pytest.raises(urllib.error.HTTPError):
            urllib.request.urlopen(req, timeout=5)
    finally:
        srv.shutdown()
    (span,) = [s for s in exp.get_finished_spans() if s.name == "render"]
    assert format(span.context.trace_id, "032x") == "4bf92f3577b34da6a3ce929d0e0e4736"
    assert span.attributes["render.outcome"] == "render_timeout"
    assert span.status.status_code == trace.StatusCode.ERROR
    assert all("token" not in str(v) for v in span.attributes.values())
