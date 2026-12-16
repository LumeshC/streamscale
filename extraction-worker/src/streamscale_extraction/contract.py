"""Versioned contracts: Kafka messages and the extraction-result/1 document.
Validated against the shared JSON Schemas in pkg/extraction/contract/schemas/v1."""

from __future__ import annotations

import json
import uuid
from datetime import UTC, datetime
from functools import lru_cache
from pathlib import Path
from typing import Any

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

SCHEMA_VERSION = 1
RESULT_SCHEMA_VERSION = "extraction-result/1"
TYPE_JOB = "extraction.job"
TYPE_ATTEMPT_SUCCEEDED = "extraction.attempt_succeeded"
TYPE_ATTEMPT_FAILED = "extraction.attempt_failed"
TYPE_SOURCE_PROCESSED = "extraction.source_processed"
# api_key_id of the jobs a website report creates. Must equal SiteReportCredential in
# pkg/extraction/contract/contract.go (no API key can have an ID with a colon).
SITE_REPORT_CREDENTIAL = "internal:site-report"
SCHEMA_BASE = "https://schemas.streamscale.dev/extraction/v1/"

# Must equal messageNamespace in pkg/extraction/contract/contract.go.
MESSAGE_NAMESPACE = uuid.UUID("6f3c1d52-8a0e-4b7e-9a35-1c2d7e0f9b44")

_SCHEMA_FOR = {
    TYPE_JOB: "job",
    TYPE_ATTEMPT_SUCCEEDED: "attempt_succeeded",
    TYPE_ATTEMPT_FAILED: "attempt_failed",
    TYPE_SOURCE_PROCESSED: "source_processed",
}


def is_site_report(job: dict[str, Any]) -> bool:
    """Whether a job message belongs to a website report (Phase 13)."""
    return job.get("api_key_id") == SITE_REPORT_CREDENTIAL


def message_id(source_id: str, attempt: int, message_type: str) -> str:
    """Deterministic ID (UUIDv5), identical to contract.MessageID in Go."""
    return str(uuid.uuid5(MESSAGE_NAMESPACE, f"{source_id}:{attempt}:{message_type}"))


def now_rfc3339() -> str:
    return datetime.now(UTC).isoformat().replace("+00:00", "Z")


def rfc3339(ts: datetime) -> str:
    return ts.astimezone(UTC).isoformat().replace("+00:00", "Z")


@lru_cache(maxsize=4)
def _validators(contract_dir: str) -> dict[str, Draft202012Validator]:
    d = Path(contract_dir)
    resources = []
    for name in ("common", "job", "attempt_succeeded", "attempt_failed", "source_processed", "result"):
        doc = json.loads((d / f"{name}.schema.json").read_text())
        resources.append((SCHEMA_BASE + f"{name}.schema.json", Resource.from_contents(doc)))
    registry: Registry[Any] = Registry().with_resources(resources)
    out = {}
    for name in ("job", "attempt_succeeded", "attempt_failed", "source_processed", "result"):
        schema = registry.contents(SCHEMA_BASE + f"{name}.schema.json")
        out[name] = Draft202012Validator(schema, registry=registry)
    return out


class SchemaError(ValueError):
    pass


def validate(contract_dir: str, schema: str, doc: Any) -> None:
    v = _validators(contract_dir)[schema]
    errors = sorted(v.iter_errors(doc), key=lambda e: list(e.path))
    if errors:
        e = errors[0]
        where = "/".join(str(p) for p in e.path) or "<root>"
        raise SchemaError(f"{schema}: {where}: {e.message[:200]}")


def validate_message(contract_dir: str, doc: dict[str, Any]) -> None:
    schema = _SCHEMA_FOR.get(str(doc.get("message_type")))
    if schema is None:
        raise SchemaError(f"unknown message_type {doc.get('message_type')!r}")
    validate(contract_dir, schema, doc)


def envelope(message_type: str, job_id: str, source_id: str, attempt: int, request_id: str | None) -> dict[str, Any]:
    return {
        "schema_version": SCHEMA_VERSION,
        "message_type": message_type,
        "message_id": message_id(source_id, attempt, message_type),
        "produced_at": now_rfc3339(),
        "job_id": job_id,
        "source_id": source_id,
        "attempt": attempt,
        "request_id": request_id,
    }


def encode(doc: dict[str, Any]) -> bytes:
    data = json.dumps(doc, ensure_ascii=False, separators=(",", ":")).encode()
    if len(data) >= 64 * 1024:
        raise SchemaError("Kafka message must be < 64 KiB (messages carry references, not content)")
    return data
