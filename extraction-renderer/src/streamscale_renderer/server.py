"""Internal HTTP API: POST /render, GET /healthz, GET /readyz. Reachable only on the
ss-egress network (by the worker); never published on the host."""

from __future__ import annotations

import json
import logging
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import urlsplit

from .browser import Job, Pool, RenderError
from .config import Config

log = logging.getLogger("extraction-renderer")
MAX_BODY = 16 * 1024


def validate(body: Any, cfg: Config) -> Job:
    if not isinstance(body, dict):
        raise RenderError("bad_request", "body must be a JSON object", 400)
    unknown = set(body) - {"url", "timeout_ms", "max_html_bytes"}
    if unknown:
        raise RenderError("bad_request", f"unknown fields: {sorted(unknown)}", 400)
    url = body.get("url")
    if not isinstance(url, str) or len(url) > 2048:
        raise RenderError("bad_request", "url must be a string of at most 2048 characters", 400)
    p = urlsplit(url)
    if p.scheme not in ("http", "https") or not p.hostname or p.username or p.password:
        raise RenderError("bad_request", "url must be http(s) without credentials", 400)
    # Callers may ask for more than this renderer allows; the renderer's own limits win.
    timeout = body.get("timeout_ms", cfg.timeout_ms)
    if not isinstance(timeout, int) or timeout < 1000:
        raise RenderError("bad_request", "timeout_ms must be an integer >= 1000", 400)
    max_html = body.get("max_html_bytes", cfg.max_html_bytes)
    if not isinstance(max_html, int) or max_html < 1:
        raise RenderError("bad_request", "max_html_bytes must be a positive integer", 400)
    return Job(url=url, timeout_ms=min(timeout, cfg.timeout_ms), max_html_bytes=min(max_html, cfg.max_html_bytes))


def make_handler(pool: Pool, cfg: Config) -> type[BaseHTTPRequestHandler]:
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
                ok = pool.alive()
                self._send(200 if ok else 503, {"status": "ready" if ok else "not_ready"})
            else:
                self._send(404, {"error": "not_found"})

        def do_POST(self) -> None:
            if self.path != "/render":
                self._send(404, {"error": "not_found"})
                return
            start = time.monotonic()
            host = ""
            try:
                length = int(self.headers.get("Content-Length") or 0)
                if length <= 0 or length > MAX_BODY:
                    raise RenderError("bad_request", "body required (max 16 KiB)", 400)
                try:
                    body = json.loads(self.rfile.read(length))
                except ValueError as exc:
                    raise RenderError("bad_request", "invalid JSON", 400) from exc
                job = validate(body, cfg)
                host = urlsplit(job.url).hostname or ""  # host only: never paths or queries
                pool.submit(job)
                if not job.done.wait(job.timeout_ms / 1000 + 10):
                    raise RenderError("render_timeout", "render did not finish in time", 504)
                if job.error is not None:
                    raise job.error
                assert job.result is not None
                self._send(200, job.result)
                outcome = "ok"
            except RenderError as exc:
                self._send(exc.status, {"error": exc.code, "message": exc.message})
                outcome = exc.code
            log.info(
                "render",
                extra={"outcome": outcome, "duration_ms": int((time.monotonic() - start) * 1000), "host": host},
            )

        def log_message(self, *args: object) -> None:
            return

    return H


def serve(pool: Pool, cfg: Config) -> ThreadingHTTPServer:
    host, _, port = cfg.listen_addr.rpartition(":")
    return ThreadingHTTPServer((host or "0.0.0.0", int(port)), make_handler(pool, cfg))  # noqa: S104 - container port
