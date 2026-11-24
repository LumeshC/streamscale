"""Runner: success, bounded retries with backoff, permanent failures, the daily usage
limit, rate limiting, skips, lease loss and unexpected feature errors."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta
from typing import Any

from streamscale_intelligence.db import ClaimedRun, SourceText, Terminal
from streamscale_intelligence.errors import AIError, LeaseLost, Usage
from streamscale_intelligence.features.embeddings import EmbeddingFeature, HashingEmbeddingModel
from streamscale_intelligence.features.keywords import StatisticalKeywords
from streamscale_intelligence.features.model_features import ModelFeatures
from streamscale_intelligence.features.structured import ModelStructured
from streamscale_intelligence.providers.base import Chunk, Toolkit
from streamscale_intelligence.runner import RateLimiter, Runner, backoff

from .helpers import ScriptedModel, doc

NOW = datetime(2026, 11, 23, 12, 0, tzinfo=UTC)
TEXT = "StreamScale processes events. It stores results in PostgreSQL and serves a dashboard."


def run(
    feature: str = "summary", attempts: int = 1, max_attempts: int = 3, content_hash: str = "sha256:a"
) -> ClaimedRun:
    return ClaimedRun(
        "r1",
        "j1",
        "s1",
        "user:u",
        feature,
        "sha256:c",
        content_hash,
        attempts,
        max_attempts,
        "scripted",
        "scripted-1",
        "summary/v1",
        {},
    )


class Store:
    def __init__(
        self,
        claimed: ClaimedRun | None,
        text: str = TEXT,
        *,
        job_status: str = "succeeded",
        source_status: str = "succeeded",
        content_hash: str = "sha256:a",
        tokens_today: int = 0,
        lease_lost: bool = False,
    ) -> None:
        self.claimed = claimed
        self.text = text
        self.job_status, self.source_status, self.content_hash = job_status, source_status, content_hash
        self.tokens = tokens_today
        self.lease_lost = lease_lost
        self.outcome: tuple[str, Any] | None = None

    def claim(self, worker_id: str, lease_s: int) -> ClaimedRun | None:
        c, self.claimed = self.claimed, None
        return c

    def source_text(self, source_id: str) -> SourceText | None:
        return SourceText(doc(self.text), self.content_hash, self.job_status, self.source_status)

    def tokens_today(self) -> int:
        return self.tokens

    def _term(self, r: ClaimedRun, status: str, usage: Usage, err: AIError | None = None) -> Terminal:
        return Terminal(
            r.run_id,
            r.job_id,
            r.source_id,
            r.feature,
            status,
            r.attempts,
            r.provider,
            r.model,
            usage.input_tokens,
            usage.output_tokens,
            err.code if err else None,
            err.error_class if err else None,
            err.message if err else None,
        )

    def succeed(self, r: ClaimedRun, w: str, output: dict[str, Any], usage: Usage, ms: int) -> Terminal | None:
        if self.lease_lost:
            raise LeaseLost(r.run_id)
        self.outcome = ("succeeded", (output, usage))
        return self._term(r, "succeeded", usage)

    def fail(self, r: ClaimedRun, w: str, err: AIError, retry_at: datetime | None, ms: int) -> Terminal | None:
        self.outcome = ("retry" if retry_at else "failed", (err, retry_at))
        return None if retry_at else self._term(r, "failed", err.usage, err)

    def skip(self, r: ClaimedRun, w: str, reason: str) -> None:
        self.outcome = ("skipped", reason)

    def save_chunks(self, r: ClaimedRun, w: str, chunks: list[Chunk]) -> None:
        self.chunks = chunks


class CountingLimiter(RateLimiter):
    def __init__(self) -> None:
        super().__init__(0)
        self.calls = 0

    def acquire(self) -> float:
        self.calls += 1
        return 0.0


def runner(store: Store, model: ScriptedModel, limit: int = 0) -> tuple[Runner, list[Terminal], CountingLimiter]:
    events: list[Terminal] = []
    f = ModelFeatures(model, 6000, 512)
    emb = EmbeddingFeature(HashingEmbeddingModel(), 768)
    kit = Toolkit(
        "scripted",
        "scripted-1",
        f,
        f,
        f,
        StatisticalKeywords(),
        ModelStructured(model, 6000, 512),
        emb,
        "hash-embed-v1",
    )
    lim = CountingLimiter()
    r = Runner(
        store,
        kit,
        worker_id="w",
        lease_s=600,
        retry_base_s=10,
        daily_token_limit=limit,
        limiter=lim,
        publish=events.append,
        now=lambda: NOW,
    )
    return r, events, lim


def test_nothing_due() -> None:
    r, _, _ = runner(Store(None), ScriptedModel())
    assert r.run_once() is False


def test_success_records_output_usage_and_event() -> None:
    s = Store(run())
    r, events, lim = runner(s, ScriptedModel({"summary": "StreamScale processes events and stores results."}))
    assert r.run_once() is True
    assert s.outcome is not None and s.outcome[0] == "succeeded"
    output, usage = s.outcome[1]
    assert output["summary"].startswith("StreamScale") and usage.calls == 1
    assert [e.status for e in events] == ["succeeded"] and lim.calls == 1


def test_transient_error_retries_with_backoff_until_max_attempts() -> None:
    s = Store(run(attempts=1))
    r, events, _ = runner(s, ScriptedModel(AIError("provider_unavailable", "down")))
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "retry"
    err, retry_at = s.outcome[1]
    assert err.code == "provider_unavailable"
    assert NOW + timedelta(seconds=8) <= retry_at <= NOW + timedelta(seconds=12)
    assert events == []  # not terminal yet

    s = Store(run(attempts=3, max_attempts=3))
    r, events, _ = runner(s, ScriptedModel(AIError("provider_timeout", "slow")))
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "failed"
    assert [e.error_code for e in events] == ["provider_timeout"]


def test_permanent_error_is_not_retried() -> None:
    s = Store(run(attempts=1))
    r, events, _ = runner(s, ScriptedModel("garbage", "still garbage"))
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "failed"
    assert s.outcome[1][0].code == "invalid_model_output"
    assert events[0].error_code == "invalid_model_output" and events[0].input_tokens == 200


def test_daily_usage_limit_blocks_model_calls_but_not_keywords() -> None:
    model = ScriptedModel()  # any call would fail the test
    s = Store(run(), tokens_today=5000)
    r, _, lim = runner(s, model, limit=5000)
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "failed" and s.outcome[1][0].code == "usage_limit"
    assert lim.calls == 0

    s = Store(run(feature="keywords"), tokens_today=5000)
    r, _, lim = runner(s, model, limit=5000)
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "succeeded" and lim.calls == 0


def test_skips_deleted_changed_or_empty_sources() -> None:
    for kwargs, reason in (
        ({"job_status": "deleting"}, "deleted or cancelled"),
        ({"source_status": "cancelled"}, "deleted or cancelled"),
        ({"content_hash": "sha256:other"}, "content changed"),
        ({"text": "   "}, "no text"),
    ):
        s = Store(run(), **kwargs)  # type: ignore[arg-type]
        r, events, _ = runner(s, ScriptedModel())
        r.run_once()
        assert s.outcome is not None and s.outcome[0] == "skipped" and reason in s.outcome[1]
        assert events == []


def test_lease_lost_drops_outcome_without_crashing() -> None:
    s = Store(run(), lease_lost=True)
    r, events, _ = runner(s, ScriptedModel({"summary": "StreamScale processes events and stores results."}))
    assert r.run_once() is True and events == []


def test_feature_crash_fails_run_not_worker() -> None:
    s = Store(run())
    r, events, _ = runner(s, ScriptedModel(lambda _p: 1 / 0))  # type: ignore[arg-type, return-value]
    r.run_once()
    assert s.outcome is not None and s.outcome[0] == "failed" and s.outcome[1][0].code == "internal"


def test_backoff_doubles_with_bounded_jitter() -> None:
    assert backoff(1, 10, rnd=lambda: 0.5) == timedelta(seconds=10)
    assert backoff(3, 10, rnd=lambda: 0.5) == timedelta(seconds=40)
    assert backoff(3, 10, rnd=lambda: 0.0) == timedelta(seconds=32)
    assert backoff(30, 10, rnd=lambda: 1.0) == timedelta(seconds=3600 * 1.2)


def test_rate_limiter_token_bucket() -> None:
    t = [0.0]
    slept: list[float] = []

    def sleep(d: float) -> None:
        slept.append(d)
        t[0] += d

    lim = RateLimiter(2.0, burst=2, clock=lambda: t[0], sleep=sleep)
    assert lim.acquire() == 0 and lim.acquire() == 0  # burst
    assert abs(lim.acquire() - 0.5) < 1e-9  # then 2 per second
    assert slept and abs(sum(slept) - 0.5) < 1e-9
