"""Prometheus metrics (Phase 11). Labels are closed sets; never URLs or hosts."""

from __future__ import annotations

from prometheus_client import CollectorRegistry, Counter, Gauge, Histogram, generate_latest

NS = "streamscale"
OUTCOMES = {
    "ok",
    "bad_request",
    "render_busy",
    "render_failed",
    "render_timeout",
    "response_too_large",
    "unsupported_content_type",
}
SLOW = (0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120)


class Metrics:
    def __init__(self, registry: CollectorRegistry | None = None) -> None:
        from prometheus_client import REGISTRY

        r = registry if registry is not None else REGISTRY
        self.registry = r
        self.renders = Counter(f"{NS}_render_total", "Render requests by outcome.", ["outcome"], registry=r)
        self.seconds = Histogram(
            f"{NS}_render_seconds", "Render request duration by outcome.", ["outcome"], buckets=SLOW, registry=r
        )
        self.measures = Counter(f"{NS}_measure_total", "Load time measurements by outcome.", ["outcome"], registry=r)
        self.measure_seconds = Histogram(
            f"{NS}_measure_seconds", "Duration of measurements (two devices).", ["outcome"], buckets=SLOW, registry=r
        )
        self.restarts = Counter(
            f"{NS}_browser_restarts_total", "Chromium restarts by reason (crash, recycle).", ["reason"], registry=r
        )
        self.queue = Gauge(f"{NS}_render_queue_depth", "Render jobs waiting for a browser.", registry=r)
        for o in OUTCOMES:  # known series start at 0
            self.renders.labels(o)
            self.measures.labels(o)
        for reason in ("crash", "recycle"):
            self.restarts.labels(reason)

    def rendered(self, outcome: str, seconds: float, measure: bool = False) -> None:
        o = outcome if outcome in OUTCOMES else "other"
        (self.measures if measure else self.renders).labels(o).inc()
        (self.measure_seconds if measure else self.seconds).labels(o).observe(seconds)

    def text(self) -> bytes:
        return generate_latest(self.registry)
