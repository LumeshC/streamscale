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

    def render(self, url: str, timeout_ms: int | None = None) -> Rendered:
        t = min(timeout_ms or self.timeout_ms, self.timeout_ms)
        try:
            with httpx.Client(timeout=t / 1000 + 15, trust_env=False, transport=self._transport) as c:
                resp = c.post(
                    self.base_url + "/render",
                    json={"url": url, "timeout_ms": t, "max_html_bytes": self.max_html_bytes},
                    headers=tracing.inject({}),  # Phase 11.3: the render joins the attempt's trace
                )
        except httpx.TimeoutException as exc:
            raise ExtractionError("render_timeout", "renderer did not answer in time") from exc
        except httpx.TransportError as exc:
            raise ExtractionError("render_failed", f"renderer unreachable ({type(exc).__name__})") from exc
        try:
            body = resp.json()
        except ValueError as exc:
            raise ExtractionError("render_failed", f"renderer returned invalid JSON (HTTP {resp.status_code})") from exc
        if resp.status_code != 200:
            code = str(body.get("error", "render_failed"))
            if not (code in _PASS_THROUGH or (code.startswith("http_") and code[5:].isdigit())):
                code = "render_failed"
            status = int(code[5:]) if code.startswith("http_") else None
            raise ExtractionError(code, f"render failed: {str(body.get('message', ''))[:200]}", http_status=status)
        return Rendered(
            final_url=str(body["final_url"]),
            status=int(body["status"]),
            title=body.get("title"),
            html=str(body["html"]),
            redirect_chain=list(body.get("redirect_chain") or []),
            render_ms=int(body.get("render_ms") or 0),
            blocked_requests=int(body.get("blocked_requests") or 0),
        )
