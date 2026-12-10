"""Kafka triggers → queued AI runs. Handles extraction.processed (a source finished) and
intelligence.requests (POST …/ai on an existing job). Never calls a model, so it never
slows the extraction pipeline: it only inserts idempotent ai_runs rows and commits."""

from __future__ import annotations

import logging
from dataclasses import dataclass, field
from typing import Any, Protocol

from opentelemetry.trace import SpanKind

from . import contract, metrics, tracing
from .config import Config
from .db import EnqueueTarget, NewRun
from .features import SUPPORTED, identity

log = logging.getLogger("intelligence-worker")


class TargetStore(Protocol):
    def enqueue_target(self, job_id: str, source_id: str) -> EnqueueTarget | None: ...
    def enqueue(self, t: EnqueueTarget, runs: list[NewRun], max_attempts: int, *, reset_failed: bool) -> int: ...


class DLQ(Protocol):
    def send(self, messages: list[tuple[str, str, bytes, dict[str, str]]]) -> None: ...


@dataclass(frozen=True)
class Incoming:
    topic: str
    partition: int
    offset: int
    key: str | None
    value: bytes
    headers: dict[str, str] = field(default_factory=dict)  # trace headers (Phase 11.3)


def planned_runs(cfg: Config, provider: str, model: str, embed_model: str, options: dict[str, Any]) -> list[NewRun]:
    runs: list[NewRun] = []
    for feature in options.get("features", []):
        if feature not in SUPPORTED:
            continue  # requested features this worker version cannot run
        run_opts: dict[str, Any] = {}
        schema_hash = ""
        if feature == "structured":
            if not isinstance(options.get("schema"), dict) or not options.get("schema_hash"):
                continue  # the API never stores structured without a schema
            schema_hash = str(options["schema_hash"])
            run_opts = {"schema": options["schema"], "schema_hash": schema_hash}
        ident = identity(
            feature,
            provider,
            model,
            cfg.max_input_tokens,
            cfg.max_output_tokens,
            embed_model=embed_model,
            embed_dim=cfg.embed_dim,
            schema_hash=schema_hash,
        )
        runs.append(NewRun(feature, ident.config_hash, ident.provider, ident.model, ident.prompt_version, run_opts))
    return runs


class TriggerHandler:
    def __init__(self, cfg: Config, store: TargetStore, dlq: DLQ, provider: str, model: str, embed_model: str) -> None:
        self.cfg, self.store, self.dlq = cfg, store, dlq
        self.provider, self.model, self.embed_model = provider, model, embed_model

    def handle(self, msg: Incoming) -> int:
        """Returns the number of runs queued. Raises InfraError (do not commit) on DB/Kafka failure."""
        # Phase 11.3: continue the extraction's trace; queued runs store it (ai_runs.trace_parent).
        with tracing.tracer().start_as_current_span(
            "ai trigger",
            context=tracing.extract_headers(msg.headers),
            kind=SpanKind.CONSUMER,
            attributes={"messaging.system": "kafka", "messaging.destination.name": msg.topic},
        ) as span:
            queued = self._handle(msg)
            span.set_attribute("ai.runs_queued", queued)
            return queued

    def _handle(self, msg: Incoming) -> int:
        try:
            doc = contract.decode(self.cfg.contract_dir, msg.value)
        except contract.SchemaError as exc:
            self._dead_letter(msg, str(exc))
            return 0
        if doc["message_type"] == contract.TYPE_PROCESSED and doc["final_status"] != "succeeded":
            return 0
        explicit = doc["message_type"] == contract.TYPE_REQUEST
        target = self.store.enqueue_target(doc["job_id"], doc["source_id"])
        if target is None or not target.options or target.content_hash is None:
            return 0
        if target.job_status == "deleting" or target.source_status != "succeeded":
            return 0
        runs = planned_runs(self.cfg, self.provider, self.model, self.embed_model, target.options)
        n = self.store.enqueue(target, runs, self.cfg.max_attempts, reset_failed=explicit)
        if n:
            log.info(
                "ai runs queued",
                extra={
                    "job_id": target.job_id,
                    "source_id": target.source_id,
                    "runs": n,
                    "trigger": doc["message_type"],
                },
            )
        return n

    def _dead_letter(self, msg: Incoming, reason: str) -> None:
        log.warning("malformed message sent to DLQ", extra={"topic": msg.topic, "offset": msg.offset, "reason": reason})
        headers = {
            "dlq.reason": "malformed_message",
            "dlq.original_topic": msg.topic,
            "dlq.partition": str(msg.partition),
            "dlq.offset": str(msg.offset),
            "dlq.error": reason[:500],
        }
        self.dlq.send([(self.cfg.topic_dlq, msg.key or "", msg.value, headers)])
        if (mx := metrics.active()) is not None:
            mx.dlq.labels("malformed_message").inc()
