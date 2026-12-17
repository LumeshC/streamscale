"""Renderer settings (environment variables)."""

from __future__ import annotations

import os
from dataclasses import dataclass


def _int(name: str, default: int) -> int:
    raw = os.environ.get(name, "").strip()
    return int(raw) if raw else default


@dataclass(frozen=True)
class Config:
    listen_addr: str = ":8085"
    proxy_url: str = "http://egress-proxy:3128"
    visit_proxy_url: str = "http://egress-proxy:3129"  # entrance for measurements
    timeout_ms: int = 30_000
    measure_timeout_ms: int = 45_000  # per device
    max_html_bytes: int = 10_485_760
    concurrency: int = 2
    recycle_after: int = 100
    network_idle_ms: int = 2_000
    user_agent: str = "StreamScaleBot/1.0 (+https://github.com/LumeshC/streamscale)"

    @staticmethod
    def from_env() -> Config:
        c = Config(
            listen_addr=os.environ.get("RENDER_LISTEN_ADDR", ":8085"),
            proxy_url=os.environ.get("EGRESS_PROXY_URL", "http://egress-proxy:3128"),
            visit_proxy_url=os.environ.get("EGRESS_VISIT_PROXY_URL", "http://egress-proxy:3129"),
            timeout_ms=_int("RENDER_TIMEOUT_MS", 30_000),
            measure_timeout_ms=_int("RENDER_MEASURE_TIMEOUT_MS", 45_000),
            max_html_bytes=_int("RENDER_MAX_HTML_BYTES", 10_485_760),
            concurrency=_int("RENDER_MAX_CONCURRENCY", 2),
            recycle_after=_int("RENDER_RECYCLE_AFTER", 100),
            user_agent=os.environ.get("RENDER_USER_AGENT", Config.user_agent),
        )
        if not (
            1000 <= c.timeout_ms <= 120_000
            and 1000 <= c.measure_timeout_ms <= 60_000
            and 1 <= c.concurrency <= 8
            and c.max_html_bytes > 0
        ):
            raise ValueError("invalid RENDER_* settings")
        return c
