"""Prometheus metrics (Phase 11). Labels are closed sets: never prompts, text, owners or IDs."""

from __future__ import annotations

from prometheus_client import REGISTRY, CollectorRegistry, Counter, Histogram, generate_latest

NS = "streamscale"
FEATURES = {
    "summary",
    "entities",
    "classification",
    "topics",
    "keywords",
    "structured",
    "embeddings",
    "guide_plan",
    "guide_suggestions",
    "guide_answer",
}
CODES = {
    "embedding_dimension",
    "invalid_model_output",
    "invalid_schema",
    "model_not_found",
    "output_truncated",
    "provider_error",
    "provider_rate_limited",
    "provider_rejected",
    "provider_timeout",
    "provider_unavailable",
    "usage_limit",
    "worker_lost",
    "internal",
}
SLOW = (0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600)
# P1-2: how long people wait for guidance, from asking to the answer (60 s is the answer objective).
WAIT = (5, 10, 20, 30, 45, 60, 90, 120, 300, 600, 1800, 3600)
GUIDE_FEATURES = ("guide_plan", "guide_suggestions", "guide_answer")


def bounded(v: str | None, allowed: set[str]) -> str:
    return v if v is not None and v in allowed else "other"


def model_label(m: str | None) -> str:
    """Model names come from configuration (a handful); cut anything odd."""
    if not m or len(m) > 64 or any(c in m for c in "/?@ "):
        return "other"
    return m


class Metrics:
    def __init__(self, registry: CollectorRegistry | None = None) -> None:
        r = registry if registry is not None else REGISTRY
        self.registry = r
        self.runs = Counter(
            f"{NS}_ai_runs_total",
            "AI runs by feature and outcome (succeeded, failed, retry, skipped).",
            ["feature", "status"],
            registry=r,
        )
        self.errors = Counter(
            f"{NS}_ai_errors_total", "AI run failures by code.", ["feature", "error_code"], registry=r
        )
        self.seconds = Histogram(
            f"{NS}_ai_run_seconds", "AI run duration by feature.", ["feature"], buckets=SLOW, registry=r
        )
        self.tokens = Counter(
            f"{NS}_ai_tokens_total",
            "Model tokens by feature, model and kind.",
            ["feature", "model", "kind"],
            registry=r,
        )
        self.embed = Counter(
            f"{NS}_ai_query_embeddings_total", "Search query embeddings by outcome.", ["outcome"], registry=r
        )
        self.dlq = Counter(f"{NS}_ai_dlq_total", "Messages sent to intelligence.dlq.", ["reason"], registry=r)
        self.guide_wait = Histogram(
            f"{NS}_ai_guide_wait_seconds",
            "Time from asking for guidance to its final outcome (succeeded, failed), by feature; retries included.",
            ["feature", "outcome"],
            buckets=WAIT,
            registry=r,
        )
        # Known series start at 0 (a counter first seen at N shows no increase in Prometheus).
        for f in FEATURES:
            for st in ("succeeded", "failed", "retry", "skipped"):
                self.runs.labels(f, st)
        self.dlq.labels("malformed_message")
        for f in GUIDE_FEATURES:
            for o in ("succeeded", "failed"):
                self.guide_wait.labels(f, o)

    def succeeded(self, feature: str, model: str | None, seconds: float, input_tokens: int, output_tokens: int) -> None:
        f = bounded(feature, FEATURES)
        self.runs.labels(f, "succeeded").inc()
        self.seconds.labels(f).observe(seconds)
        if input_tokens:
            self.tokens.labels(f, model_label(model), "input").inc(input_tokens)
        if output_tokens:
            self.tokens.labels(f, model_label(model), "output").inc(output_tokens)

    def failed(self, feature: str, code: str, will_retry: bool, seconds: float) -> None:
        f = bounded(feature, FEATURES)
        self.runs.labels(f, "retry" if will_retry else "failed").inc()
        self.errors.labels(f, bounded(code, CODES)).inc()
        self.seconds.labels(f).observe(seconds)

    def guide_ended(self, feature: str, outcome: str, waited_s: float) -> None:
        """A guide run's final outcome, with the time since it was asked for (P1-2)."""
        f = feature if feature in GUIDE_FEATURES else "guide_other"
        self.guide_wait.labels(f, "succeeded" if outcome == "succeeded" else "failed").observe(max(waited_s, 0.0))

    def skipped(self, feature: str) -> None:
        self.runs.labels(bounded(feature, FEATURES), "skipped").inc()

    def text(self) -> bytes:
        return generate_latest(self.registry)


_active: list[Metrics] = []


def install(m: Metrics) -> Metrics:
    _active[:] = [m]
    return m


def active() -> Metrics | None:
    return _active[0] if _active else None
