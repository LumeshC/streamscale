"""Triggers: which messages queue which runs; malformed input goes to the DLQ."""

from __future__ import annotations

import json
from typing import Any

from streamscale_intelligence.config import Config
from streamscale_intelligence.db import EnqueueTarget, NewRun
from streamscale_intelligence.features import identity
from streamscale_intelligence.triggers import Incoming, TriggerHandler

JOB = "0a1b2c3d-0000-4000-8000-000000000001"
SRC = "0a1b2c3d-0000-4000-8000-000000000002"


def processed(final_status: str = "succeeded") -> bytes:
    return json.dumps(
        {
            "schema_version": 1,
            "message_type": "extraction.source_processed",
            "message_id": "0a1b2c3d-0000-4000-8000-0000000000aa",
            "produced_at": "2026-11-23T12:00:00Z",
            "job_id": JOB,
            "source_id": SRC,
            "attempt": 1,
            "request_id": None,
            "final_status": final_status,
            "result_ref": "s3://b/extraction/v1/x/result.json" if final_status == "succeeded" else None,
            "error": None
            if final_status == "succeeded"
            else {"code": "not_found", "class": "permanent", "message": "x", "retryable": False},
            "attempts": 1,
            "job_status": "succeeded",
        }
    ).encode()


def request() -> bytes:
    return json.dumps(
        {
            "schema_version": 1,
            "message_type": "intelligence.request",
            "message_id": "0a1b2c3d-0000-4000-8000-0000000000bb",
            "produced_at": "2026-11-23T12:00:00Z",
            "job_id": JOB,
            "source_id": SRC,
            "request_id": "rid",
        }
    ).encode()


class Store:
    def __init__(
        self, options: dict[str, Any] | None, job_status: str = "succeeded", content_hash: str | None = "sha256:a"
    ):
        self.target = EnqueueTarget(JOB, SRC, "user:u", options, job_status, "succeeded", content_hash)
        self.calls: list[tuple[list[NewRun], bool]] = []

    def enqueue_target(self, job_id: str, source_id: str) -> EnqueueTarget | None:
        return self.target

    def enqueue(self, t: EnqueueTarget, runs: list[NewRun], max_attempts: int, *, reset_failed: bool) -> int:
        self.calls.append((runs, reset_failed))
        return len(runs)


class DLQ:
    def __init__(self) -> None:
        self.sent: list[tuple[str, str, bytes, dict[str, str]]] = []

    def send(self, messages: list[tuple[str, str, bytes, dict[str, str]]]) -> None:
        self.sent.extend(messages)


def handler(store: Store) -> tuple[TriggerHandler, DLQ]:
    dlq = DLQ()
    return TriggerHandler(Config(), store, dlq, "ollama", "llama3.2:3b", "nomic-embed-text"), dlq


def msg(value: bytes, topic: str = "extraction.processed") -> Incoming:
    return Incoming(topic, 0, 7, SRC, value)


def test_processed_success_queues_supported_features() -> None:
    s = Store({"version": 1, "features": ["summary", "keywords", "structured"]})  # structured without schema
    h, dlq = handler(s)
    assert h.handle(msg(processed())) == 2
    runs, reset = s.calls[0]
    assert [r.feature for r in runs] == ["summary", "keywords"]  # the API never stores structured without one
    assert reset is False and dlq.sent == []
    summary = runs[0]
    assert summary.config_hash == identity("summary", "ollama", "llama3.2:3b", 6000, 1024).config_hash
    assert runs[1].provider == "builtin"


def test_explicit_request_requeues_failed_runs() -> None:
    s = Store({"version": 1, "features": ["topics"]})
    h, _ = handler(s)
    h.handle(msg(request(), "intelligence.requests"))
    assert s.calls[0][1] is True


def test_nothing_queued_without_options_failure_deletion_or_result() -> None:
    for store, value in (
        (Store(None), processed()),
        (Store({"version": 1, "features": ["summary"]}), processed("failed")),
        (Store({"version": 1, "features": ["summary"]}, job_status="deleting"), processed()),
        (Store({"version": 1, "features": ["summary"]}, content_hash=None), processed()),
    ):
        h, _ = handler(store)
        assert h.handle(msg(value)) == 0
        assert store.calls == []


def test_malformed_and_unknown_messages_go_to_dlq() -> None:
    for bad in (
        b"not json",
        b"[]",
        json.dumps({"message_type": "other", "schema_version": 1}).encode(),
        json.dumps({**json.loads(processed()), "schema_version": 2}).encode(),
        json.dumps({**json.loads(processed()), "job_id": "nope"}).encode(),
    ):
        s = Store({"version": 1, "features": ["summary"]})
        h, dlq = handler(s)
        assert h.handle(msg(bad)) == 0
        assert len(dlq.sent) == 1 and dlq.sent[0][0] == "intelligence.dlq"
        assert dlq.sent[0][3]["dlq.reason"] == "malformed_message"
        assert s.calls == []


def test_config_hash_changes_with_model_prompt_and_limits() -> None:
    a = identity("summary", "ollama", "llama3.2:3b", 6000, 1024).config_hash
    assert a == identity("summary", "ollama", "llama3.2:3b", 6000, 1024).config_hash
    assert a != identity("summary", "ollama", "qwen2.5:7b", 6000, 1024).config_hash
    assert a != identity("summary", "ollama", "llama3.2:3b", 4000, 1024).config_hash
    assert a != identity("entities", "ollama", "llama3.2:3b", 6000, 1024).config_hash
    # keywords do not depend on the model at all
    assert identity("keywords", "ollama", "a", 1, 1) == identity("keywords", "fake", "b", 2, 2)
    # structured depends on the user schema; embeddings on the embedding model, not the text model
    s1 = identity("structured", "ollama", "m", 6000, 1024, schema_hash="sha256:1").config_hash
    assert s1 != identity("structured", "ollama", "m", 6000, 1024, schema_hash="sha256:2").config_hash
    e1 = identity("embeddings", "ollama", "llama3.2:3b", 6000, 1024, embed_model="nomic-embed-text")
    assert e1.model == "nomic-embed-text" and e1.prompt_version.startswith("chunks-")
    assert e1 == identity("embeddings", "ollama", "other-text-model", 1, 1, embed_model="nomic-embed-text")
    assert e1 != identity("embeddings", "ollama", "llama3.2:3b", 6000, 1024, embed_model="mxbai-embed-large")


def test_structured_and_embeddings_runs_carry_their_options() -> None:
    schema = {"type": "object", "properties": {"author": {"type": "string"}}}
    s = Store(
        {"version": 1, "features": ["structured", "embeddings"], "schema": schema, "schema_hash": "sha256:" + "f" * 64}
    )
    h, _ = handler(s)
    assert h.handle(msg(processed())) == 2
    structured, emb = s.calls[0][0]
    assert structured.options == {"schema": schema, "schema_hash": "sha256:" + "f" * 64}
    assert structured.model == "llama3.2:3b" and structured.prompt_version == "structured/v2"
    assert emb.model == "nomic-embed-text" and emb.options == {}
