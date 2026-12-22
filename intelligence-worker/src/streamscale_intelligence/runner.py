"""Executes claimed AI runs: load the text, enforce the usage limit and rate limit, run the
feature, then record the outcome (success, retry with backoff, failure, or skip)."""

from __future__ import annotations

import logging
import random
import threading
import time
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from typing import Protocol

from opentelemetry import trace

from . import metrics, tracing
from .db import ClaimedRun, GuideRun, SourceText, Terminal
from .errors import AIError, InfraError, LeaseLost, Usage
from .features import guide as guide_feature
from .providers.base import Chunk, Document, FeatureResult, Toolkit

log = logging.getLogger("intelligence-worker")

INACTIVE_JOB = {"deleting"}
INACTIVE_SOURCE = {"cancelled"}


class RunStore(Protocol):
    def claim(self, worker_id: str, lease_s: int) -> ClaimedRun | None: ...
    def source_text(self, source_id: str) -> SourceText | None: ...
    def tokens_today(self) -> int: ...
    def succeed(
        self, run: ClaimedRun, worker_id: str, output: dict[str, object], usage: Usage, duration_ms: int
    ) -> Terminal | None: ...
    def fail(
        self, run: ClaimedRun, worker_id: str, err: AIError, retry_at: datetime | None, duration_ms: int
    ) -> Terminal | None: ...
    def skip(self, run: ClaimedRun, worker_id: str, reason: str) -> None: ...
    def save_chunks(self, run: ClaimedRun, worker_id: str, chunks: list[Chunk]) -> None: ...
    def claim_guide(self, worker_id: str, lease_s: int, provider: str, model: str, version: str) -> GuideRun | None: ...
    def succeed_guide(
        self, run: GuideRun, worker_id: str, output: dict[str, object], usage: Usage, duration_ms: int
    ) -> None: ...
    def fail_guide(
        self, run: GuideRun, worker_id: str, err: AIError, retry_at: datetime | None, duration_ms: int
    ) -> None: ...


class RateLimiter:
    """Token bucket shared by the executor threads: at most `rps` model requests per second
    on average (bursts up to `burst`)."""

    def __init__(
        self,
        rps: float,
        burst: int = 2,
        clock: Callable[[], float] = time.monotonic,
        sleep: Callable[[float], None] = time.sleep,
    ) -> None:
        self.rps, self.burst = rps, float(burst)
        self.tokens, self.clock, self.sleep = float(burst), clock, sleep
        self.last = clock()
        self.lock = threading.Lock()

    def acquire(self) -> float:
        """Blocks until a request may start; returns the time waited."""
        if self.rps <= 0:
            return 0.0
        waited = 0.0
        while True:
            with self.lock:
                now = self.clock()
                self.tokens = min(self.burst, self.tokens + (now - self.last) * self.rps)
                self.last = now
                if self.tokens >= 1:
                    self.tokens -= 1
                    return waited
                wait = (1 - self.tokens) / self.rps
            self.sleep(wait)
            waited += wait


def backoff(attempt: int, base_s: float, rnd: Callable[[], float] = random.random) -> timedelta:
    """base * 2^(attempt-1), with ±20% jitter, capped at one hour."""
    delay = min(3600.0, base_s * (2 ** (attempt - 1)))
    return timedelta(seconds=delay * (0.8 + 0.4 * rnd()))


Publish = Callable[[Terminal], None]


class Runner:
    def __init__(
        self,
        store: RunStore,
        toolkit: Toolkit,
        *,
        worker_id: str,
        lease_s: int,
        retry_base_s: float,
        daily_token_limit: int,
        limiter: RateLimiter,
        publish: Publish,
        now: Callable[[], datetime] = lambda: datetime.now(UTC),
    ) -> None:
        self.store, self.kit, self.worker_id = store, toolkit, worker_id
        self.lease_s, self.retry_base_s, self.limit = lease_s, retry_base_s, daily_token_limit
        self.limiter, self.publish, self.now = limiter, publish, now

    def run_once(self) -> bool:
        """Claim and execute one due run. Returns False when nothing was due."""
        run = self.store.claim(self.worker_id, self.lease_s)
        if run is None:
            return False
        started = time.monotonic()
        # Phase 11.3: the run continues the trace that queued it (it executes later, from the DB queue).
        parent = tracing.extract_headers({"traceparent": run.trace_parent} if run.trace_parent else None)
        try:
            with tracing.tracer().start_as_current_span(
                f"ai run {metrics.bounded(run.feature, metrics.FEATURES)}",
                context=parent,
                attributes={
                    "job_id": run.job_id,
                    "source_id": run.source_id,
                    "ai.feature": run.feature,
                    "ai.model": metrics.model_label(run.model),
                    "ai.attempt": run.attempts,
                },
            ):
                self._execute(run, started)
        except LeaseLost:
            log.warning("run lease lost; outcome dropped", extra={"run_id": run.run_id, "feature": run.feature})
        return True

    def run_guide_once(self) -> bool:
        """Claim and make one piece of guidance on a website report (Phase 15.3). False when none was due."""
        if self.kit.guide is None:
            return False
        run = self.store.claim_guide(
            self.worker_id, self.lease_s, self.kit.provider, self.kit.text_model, guide_feature.VERSION
        )
        if run is None:
            return False
        started = time.monotonic()
        feature = f"guide_{run.kind}"
        parent = tracing.extract_headers({"traceparent": run.trace_parent} if run.trace_parent else None)
        mx = metrics.active()
        try:
            with tracing.tracer().start_as_current_span(
                f"ai {feature}", context=parent, attributes={"report_id": run.report_id, "ai.attempt": run.attempts}
            ):
                try:
                    if self.limit > 0 and self.store.tokens_today() >= self.limit:
                        raise AIError(
                            "usage_limit", f"the daily AI token limit ({self.limit}) is reached; ask again tomorrow"
                        )
                    self.limiter.acquire()
                    result = self.kit.guide.run(run.kind, run.input, run.question)
                except AIError as err:
                    tracing.error(trace.get_current_span(), err.code)
                    retry_at = None
                    if err.retryable and run.attempts < run.max_attempts:
                        retry_at = self.now() + backoff(run.attempts, self.retry_base_s)
                    self.store.fail_guide(run, self.worker_id, err, retry_at, self._ms(started))
                    if mx is not None:
                        mx.failed(feature, err.code, retry_at is not None, time.monotonic() - started)
                        if retry_at is None:
                            mx.guide_ended(feature, "failed", run.waited_s + time.monotonic() - started)
                    log.warning(
                        "guide run failed" if retry_at is None else "guide run will retry",
                        extra={
                            "run_id": run.run_id,
                            "report_id": run.report_id,
                            "kind": run.kind,
                            "code": err.code,
                            "attempt": run.attempts,
                            "duration_ms": self._ms(started),
                        },
                    )
                    return True
                except InfraError:
                    raise
                except Exception as exc:  # a bug must fail the run, not the worker
                    log.exception("guide crashed", extra={"run_id": run.run_id, "kind": run.kind})
                    self.store.fail_guide(
                        run,
                        self.worker_id,
                        AIError("internal", f"internal error ({type(exc).__name__})"),
                        None,
                        self._ms(started),
                    )
                    if mx is not None:
                        mx.guide_ended(feature, "failed", run.waited_s + time.monotonic() - started)
                    return True
                self.store.succeed_guide(run, self.worker_id, result.output, result.usage, self._ms(started))
                if mx is not None:
                    mx.guide_ended(feature, "succeeded", run.waited_s + time.monotonic() - started)
                    mx.succeeded(
                        feature,
                        run.model,
                        time.monotonic() - started,
                        result.usage.input_tokens,
                        result.usage.output_tokens,
                    )
                log.info(
                    "guide run succeeded",
                    extra={
                        "run_id": run.run_id,
                        "report_id": run.report_id,
                        "kind": run.kind,
                        "model": run.model,
                        "calls": result.usage.calls,
                        "input_tokens": result.usage.input_tokens,
                        "output_tokens": result.usage.output_tokens,
                        "duration_ms": self._ms(started),
                    },
                )
        except LeaseLost:
            log.warning("guide lease lost; outcome dropped", extra={"run_id": run.run_id, "kind": run.kind})
        return True

    def _ms(self, started: float) -> int:
        return int((time.monotonic() - started) * 1000)

    def _execute(self, run: ClaimedRun, started: float) -> None:
        src = self.store.source_text(run.source_id)
        mx = metrics.active()
        reason = None
        if src is None or src.job_status in INACTIVE_JOB or src.source_status in INACTIVE_SOURCE:
            reason = "the job or source was deleted or cancelled"
        elif src.content_hash != run.content_hash:
            # The source was extracted again; the new result gets its own runs.
            reason = "the source content changed since this run was queued"
        elif not src.document.text.strip():
            reason = "no text was extracted from this source"
        if reason is not None or src is None:
            self.store.skip(run, self.worker_id, reason or "no source")
            if mx is not None:
                mx.skipped(run.feature)
            return
        try:
            if run.feature != "keywords":
                if self.limit > 0 and self.store.tokens_today() >= self.limit:
                    raise AIError(
                        "usage_limit", f"the daily AI token limit ({self.limit}) is reached; request again tomorrow"
                    )
                self.limiter.acquire()
            result = self._dispatch(run, src.document)
            if run.feature == "embeddings":
                self.store.save_chunks(run, self.worker_id, result.chunks)
        except AIError as err:
            tracing.error(trace.get_current_span(), err.code)
            self._failed(run, err, started)
            return
        except InfraError:
            raise
        except Exception as exc:  # a feature bug must fail the run, not the worker
            log.exception("feature crashed", extra={"run_id": run.run_id, "feature": run.feature})
            self._failed(run, AIError("internal", f"internal error ({type(exc).__name__})"), started)
            return
        term = self.store.succeed(run, self.worker_id, result.output, result.usage, self._ms(started))
        if mx is not None:
            mx.succeeded(
                run.feature,
                run.model,
                time.monotonic() - started,
                result.usage.input_tokens,
                result.usage.output_tokens,
            )
        log.info(
            "ai run succeeded",
            extra={
                "run_id": run.run_id,
                "job_id": run.job_id,
                "source_id": run.source_id,
                "feature": run.feature,
                "model": run.model,
                "attempt": run.attempts,
                "calls": result.usage.calls,
                "input_tokens": result.usage.input_tokens,
                "output_tokens": result.usage.output_tokens,
                "duration_ms": self._ms(started),
            },
        )
        if term is not None:
            self.publish(term)

    def _dispatch(self, run: ClaimedRun, doc: Document) -> FeatureResult:
        k = self.kit
        match run.feature:
            case "summary":
                return k.summarizer.summarize(doc)
            case "entities":
                return k.entities.extract_entities(doc)
            case "classification":
                return k.classifier.classify(doc)
            case "topics":
                return k.classifier.topics(doc)
            case "keywords":
                return k.keywords.keywords(doc)
            case "structured":
                return k.structured.extract_structured(doc, run.options.get("schema") or {})
            case "embeddings":
                return k.embeddings.embed_document(doc)
        raise AIError("internal", f"feature {run.feature!r} is not supported by this worker version")

    def _failed(self, run: ClaimedRun, err: AIError, started: float) -> None:
        retry_at = None
        if err.retryable and run.attempts < run.max_attempts:
            retry_at = self.now() + backoff(run.attempts, self.retry_base_s)
        term = self.store.fail(run, self.worker_id, err, retry_at, self._ms(started))
        if (mx := metrics.active()) is not None:
            mx.failed(run.feature, err.code, retry_at is not None, time.monotonic() - started)
        log.warning(
            "ai run failed" if retry_at is None else "ai run will retry",
            extra={
                "run_id": run.run_id,
                "feature": run.feature,
                "model": run.model,
                "attempt": run.attempts,
                "code": err.code,
                "class": err.error_class,
                "error_code": err.code,
                "error_class": err.error_class,
                "job_id": run.job_id,
                "source_id": run.source_id,
                "retry_at": retry_at.isoformat() if retry_at else None,
                "duration_ms": self._ms(started),
            },
        )
        if term is not None:
            self.publish(term)
