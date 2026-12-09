"""/healthz and /readyz (same contract as pkg/health) and POST /internal/embed, which
analytics-api calls to embed a search query with the configured embedding model. The port
is not published; only containers on the stack's networks reach it."""

from __future__ import annotations

import json
import logging
import threading
from collections.abc import Callable
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from opentelemetry.trace import SpanKind
from prometheus_client import CONTENT_TYPE_LATEST

from . import metrics, tracing
from .errors import AIError

log = logging.getLogger("intelligence-worker")

MAX_QUERY_CHARS = 1000
MAX_BODY_BYTES = 8192

Embed = Callable[[str], dict[str, Any]]


def serve(
    addr: str, ready: Callable[[], tuple[bool, dict[str, str]]], embed: Embed | None = None
) -> ThreadingHTTPServer:
    host, _, port = addr.rpartition(":")

    class H(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            if self.path == "/healthz":
                self._send(200, {"status": "ok"})
            elif self.path == "/readyz":
                ok, checks = ready()
                self._send(200 if ok else 503, {"status": "ready" if ok else "not_ready", "checks": checks})
            elif self.path == "/metrics":
                m = metrics.active()
                data = m.text() if m is not None else b""
                self.send_response(200)
                self.send_header("Content-Type", CONTENT_TYPE_LATEST)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            else:
                self._send(404, {"error": "not_found"})

        def do_POST(self) -> None:
            if self.path != "/internal/embed" or embed is None:
                self._send(404, {"error": "not_found"})
                return
            try:
                length = int(self.headers.get("Content-Length") or 0)
            except ValueError:
                length = -1
            if not 0 < length <= MAX_BODY_BYTES:
                self._send(400, {"error": "bad_request", "message": "body must be 1-8192 bytes of JSON"})
                return
            try:
                body = json.loads(self.rfile.read(length))
                text = body["text"] if isinstance(body, dict) else None
            except (ValueError, KeyError):
                text = None
            if not isinstance(text, str) or not text.strip() or len(text) > MAX_QUERY_CHARS:
                self._send(400, {"error": "bad_request", "message": "text must be 1-1000 characters"})
                return
            mx = metrics.active()
            ctx = tracing.extract_headers({k.lower(): v for k, v in self.headers.items()})
            try:
                with tracing.tracer().start_as_current_span("ai embed query", context=ctx, kind=SpanKind.SERVER):
                    result = embed(text)
                self._send(200, result)
                if mx is not None:
                    mx.embed.labels("ok").inc()
            except AIError as exc:
                status = 503 if exc.retryable else 502
                self._send(status, {"error": exc.code, "message": exc.message[:300]})
                if mx is not None:
                    mx.embed.labels(metrics.bounded(exc.code, metrics.CODES)).inc()

        def _send(self, code: int, body: dict[str, Any]) -> None:
            data = json.dumps(body).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *args: object) -> None:
            return

    srv = ThreadingHTTPServer((host or "0.0.0.0", int(port)), H)  # noqa: S104 - container port
    threading.Thread(target=srv.serve_forever, daemon=True, name="health").start()
    return srv
