"""/healthz and /readyz, same contract as pkg/health; /metrics for Prometheus (Phase 11)."""

from __future__ import annotations

import json
import threading
from collections.abc import Callable
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from prometheus_client import CONTENT_TYPE_LATEST

from . import metrics


def serve(
    addr: str,
    ready: Callable[[], tuple[bool, dict[str, str]]],
    alive: Callable[[], tuple[bool, str]] | None = None,
) -> ThreadingHTTPServer:
    """alive (optional) lets /healthz fail when the work loop stops, so the pod is restarted."""
    host, _, port = addr.rpartition(":")

    class H(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            if self.path == "/healthz":
                ok, detail = alive() if alive is not None else (True, "")
                self._send(200 if ok else 503, {"status": "ok"} if ok else {"status": "stalled", "detail": detail})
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

        def _send(self, code: int, body: dict[str, object]) -> None:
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
