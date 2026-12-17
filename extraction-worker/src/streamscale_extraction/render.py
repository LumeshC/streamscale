"""Client for the isolated renderer (extraction-renderer) and the `render=auto`
heuristic. The renderer itself fetches through egress-proxy; the worker talks to it
directly on the internal ss-egress network (a fixed, configured URL, never user input)."""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from typing import Any

import httpx

from . import tracing
from .errors import ExtractionError

MIN_STATIC_TEXT = 200
# The renderer answers within 170 s at its default of 45 s per device (and 200 s at its maximum), queueing included.
MEASURE_TIMEOUT_S = 210
_SCRIPT_SRC = re.compile(rb"<script\b[^>]*\bsrc\s*=", re.I)
_EMPTY_MOUNT = re.compile(rb'<div\b[^>]*\bid\s*=\s*["\']?(root|app|__next|__nuxt)["\']?[^>]*>\s*</div>', re.I)
_NOSCRIPT_JS = re.compile(rb"<noscript\b[^>]*>[^<]{0,300}javascript", re.I)

# Renderer error codes the worker passes through; anything else is render_failed.
_PASS_THROUGH = {
    "render_timeout",
    "render_failed",
    "blocked_destination",
    "dns_not_found",
    "egress_rate_limited",
    "upstream_connect_failed",
    "upstream_timeout",
    "response_too_large",
    "unsupported_content_type",
}


def needs_render(raw_html: bytes, static_text: str | None) -> bool:
    """Spec: render when static extraction yields < 200 chars of visible text AND the page has
    an external script AND a client-side mount point (empty root div or a JS-required noscript)."""
    if len((static_text or "").strip()) >= MIN_STATIC_TEXT:
        return False
    if not _SCRIPT_SRC.search(raw_html):
        return False
    return bool(_EMPTY_MOUNT.search(raw_html) or _NOSCRIPT_JS.search(raw_html))


_MEASURED = {
    **dict.fromkeys(
        (
            *("ttfb_ms", "fcp_ms", "lcp_ms", "load_ms", "bytes", "requests", "missing_files", "script_errors"),
            *("content_width", "screen_width"),
        ),
        int,
    ),
    **dict.fromkeys(("error_code", "lcp_image"), str),
    **dict.fromkeys(("largest_files", "missing_examples", "script_error_examples"), list),
    "cls": float,
    "bytes_by_type": dict,
    "incomplete": bool,
}


def _measurement(m: Any) -> dict[str, Any]:
    """Only known values of the expected kind: the report stores them."""
    if not isinstance(m, dict):
        raise ExtractionError("render_failed", "renderer returned an unexpected answer")
    out = {}
    for k, kind in _MEASURED.items():
        v = m.get(k)
        if kind is float and isinstance(v, int):
            v = float(v)
        if type(v) is kind:
            out[k] = v
    return out


@dataclass
class Rendered:
    final_url: str
    status: int
    title: str | None
    html: str
    redirect_chain: list[dict[str, Any]] = field(default_factory=list)
    render_ms: int = 0
    blocked_requests: int = 0


class RendererClient:
    def __init__(
        self, base_url: str, timeout_ms: int, max_html_bytes: int, transport: httpx.BaseTransport | None = None
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.timeout_ms = timeout_ms
        self.max_html_bytes = max_html_bytes
        self._transport = transport

    def _post(self, path: str, body: dict[str, Any], timeout_s: float) -> dict[str, Any]:
        try:
            with httpx.Client(timeout=timeout_s, trust_env=False, transport=self._transport) as c:
                resp = c.post(
                    self.base_url + path,
                    json=body,
                    headers=tracing.inject({}),  # Phase 11.3: the render joins the attempt's trace
                )
        except httpx.TimeoutException as exc:
            raise ExtractionError("render_timeout", "renderer did not answer in time") from exc
        except httpx.TransportError as exc:
            raise ExtractionError("render_failed", f"renderer unreachable ({type(exc).__name__})") from exc
        try:
            answer = resp.json()
        except ValueError as exc:
            raise ExtractionError("render_failed", f"renderer returned invalid JSON (HTTP {resp.status_code})") from exc
        if resp.status_code != 200:
            code = str(answer.get("error", "render_failed"))
            if not (code in _PASS_THROUGH or (code.startswith("http_") and code[5:].isdigit())):
                code = "render_failed"
            status = int(code[5:]) if code.startswith("http_") else None
            raise ExtractionError(code, f"render failed: {str(answer.get('message', ''))[:200]}", http_status=status)
        if not isinstance(answer, dict):
            raise ExtractionError("render_failed", "renderer returned an unexpected answer")
        return answer

    def measure(self, url: str) -> dict[str, Any]:
        """Load times of a page on a phone and on a desktop computer (Phase 15.1)."""
        return {d: _measurement(m) for d, m in self._post("/measure", {"url": url}, MEASURE_TIMEOUT_S).items()}

    def render(self, url: str, timeout_ms: int | None = None) -> Rendered:
        t = min(timeout_ms or self.timeout_ms, self.timeout_ms)
        body = self._post(
            "/render", {"url": url, "timeout_ms": t, "max_html_bytes": self.max_html_bytes}, t / 1000 + 15
        )
        return Rendered(
            final_url=str(body["final_url"]),
            status=int(body["status"]),
            title=body.get("title"),
            html=str(body["html"]),
            redirect_chain=list(body.get("redirect_chain") or []),
            render_ms=int(body.get("render_ms") or 0),
            blocked_requests=int(body.get("blocked_requests") or 0),
        )
