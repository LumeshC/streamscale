"""Internal HTTP API: POST /render, POST /measure (Phase 15.1), GET /healthz, GET /readyz, GET /metrics
(Phase 11). Reachable only on the ss-egress network (by the worker); never published on the host."""

from __future__ import annotations

import json
import logging
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import urlsplit

from opentelemetry.trace import SpanKind
from prometheus_client import CONTENT_TYPE_LATEST

from . import tracing
from .browser import Job, Pool, RenderError
from .config import Config
from .measure import MeasureJob, Measurer
from .metrics import Metrics

log = logging.getLogger("extraction-renderer")
MAX_BODY = 16 * 1024


def _address(body: Any, known: set[str]) -> str:
    if not isinstance(body, dict):
        raise RenderError("bad_request", "body must be a JSON object", 400)
    unknown = set(body) - known
    if unknown:
        raise RenderError("bad_request", f"unknown fields: {sorted(unknown)}", 400)
    url = body.get("url")
    if not isinstance(url, str) or len(url) > 2048:
        raise RenderError("bad_request", "url must be a string of at most 2048 characters", 400)
    p = urlsplit(url)
    if p.scheme not in ("http", "https") or not p.hostname or p.username or p.password:
        raise RenderError("bad_request", "url must be http(s) without credentials", 400)
    return url


def validate(body: Any, cfg: Config) -> Job:
    url = _address(body, {"url", "timeout_ms", "max_html_bytes"})
    # Callers may ask for more than this renderer allows; the renderer's own limits win.
    timeout = body.get("timeout_ms", cfg.timeout_ms)
    if not isinstance(timeout, int) or timeout < 1000:
        raise RenderError("bad_request", "timeout_ms must be an integer >= 1000", 400)
    max_html = body.get("max_html_bytes", cfg.max_html_bytes)
    if not isinstance(max_html, int) or max_html < 1:
        raise RenderError("bad_request", "max_html_bytes must be a positive integer", 400)
    return Job(url=url, timeout_ms=min(timeout, cfg.timeout_ms), max_html_bytes=min(max_html, cfg.max_html_bytes))


def _finish(job: Job | MeasureJob, seconds: float) -> dict[str, Any]:
    if not job.done.wait(seconds):
        if isinstance(job, MeasureJob):
            job.abandoned = True
        raise RenderError("render_timeout", "render did not finish in time", 504)
    if job.error is not None:
        raise job.error
    assert job.result is not None
    return job.result


def make_handler(
    pool: Pool, cfg: Config, metrics: Metrics | None = None, measurer: Measurer | None = None
) -> type[BaseHTTPRequestHandler]:
    class H(BaseHTTPRequestHandler):
        def _send(self, code: int, body: dict[str, Any]) -> None:
            data = json.dumps(body).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self) -> None:
            if self.path == "/healthz":
                self._send(200, {"status": "ok"})
            elif self.path == "/readyz":
                ok = pool.alive() and (measurer is None or measurer.alive())
                self._send(200 if ok else 503, {"status": "ready" if ok else "not_ready"})
            elif self.path == "/metrics" and metrics is not None:
                metrics.queue.set(pool.jobs.qsize())
                data = metrics.text()
                self.send_response(200)
                self.send_header("Content-Type", CONTENT_TYPE_LATEST)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            else:
                self._send(404, {"error": "not_found"})

        def do_POST(self) -> None:
            measure = self.path == "/measure" and measurer is not None
            if self.path != "/render" and not measure:
                self._send(404, {"error": "not_found"})
                return
            start = time.monotonic()
            host = ""
            # Phase 11.3: the render joins the worker's attempt trace.
            span_cm = tracing.tracer().start_as_current_span(
                "measure" if measure else "render",
                context=tracing.extract_headers({k.lower(): v for k, v in self.headers.items()}),
                kind=SpanKind.SERVER,
                record_exception=False,
            )
            span = span_cm.__enter__()
            try:
                length = int(self.headers.get("Content-Length") or 0)
                if length <= 0 or length > MAX_BODY:
                    raise RenderError("bad_request", "body required (max 16 KiB)", 400)
                try:
                    body = json.loads(self.rfile.read(length))
                except ValueError as exc:
                    raise RenderError("bad_request", "invalid JSON", 400) from exc
                if measure:
                    assert measurer is not None
                    visit = MeasureJob(url=_address(body, {"url"}), timeout_ms=cfg.measure_timeout_ms)
                    host = urlsplit(visit.url).hostname or ""
                    measurer.submit(visit)
                    # Two devices, and a minute for the measurement before this one.
                    result = _finish(visit, 2 * (visit.timeout_ms / 1000 + 10) + 60)
                else:
                    job = validate(body, cfg)
                    host = urlsplit(job.url).hostname or ""  # host only: never paths or queries
                    pool.submit(job)
                    result = _finish(job, job.timeout_ms / 1000 + 10)
                self._send(200, result)
                outcome = "ok"
            except RenderError as exc:
                self._send(exc.status, {"error": exc.code, "message": exc.message})
                outcome = exc.code
            took = time.monotonic() - start
            if metrics is not None:
                metrics.rendered(outcome, took, measure)
            span.set_attribute("render.outcome", outcome)
            if outcome != "ok":
                tracing.error(span, outcome)
            log.info(
                "measure" if measure else "render",
                extra={"outcome": outcome, "duration_ms": int(took * 1000), "host": host},
            )
            span_cm.__exit__(None, None, None)

        def log_message(self, *args: object) -> None:
            return

    return H


def serve(
    pool: Pool, cfg: Config, metrics: Metrics | None = None, measurer: Measurer | None = None
) -> ThreadingHTTPServer:
    host, _, port = cfg.listen_addr.rpartition(":")
    handler = make_handler(pool, cfg, metrics, measurer)
    return ThreadingHTTPServer((host or "0.0.0.0", int(port)), handler)  # noqa: S104 - container port
