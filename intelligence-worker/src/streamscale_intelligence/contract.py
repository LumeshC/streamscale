"""Versioned Kafka contracts: incoming extraction.source_processed and intelligence.request
messages, outgoing intelligence run events. Validated against the shared JSON Schemas."""

from __future__ import annotations

import json
import uuid
from datetime import UTC, datetime
from functools import lru_cache
from typing import Any

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

from .config import schema_dir
from .db import Terminal

TYPE_PROCESSED = "extraction.source_processed"
TYPE_REQUEST = "intelligence.request"
TYPE_SUCCEEDED = "intelligence.run_succeeded"
TYPE_FAILED = "intelligence.run_failed"

# Must equal namespace in pkg/intelligence/contract/contract.go.
NAMESPACE = uuid.UUID("b7d0e4a1-3c55-4f0e-8d2a-6e9f1c2b3a40")
EXTRACTION_BASE = "https://schemas.streamscale.dev/extraction/v1/"


class SchemaError(ValueError):
    pass


@lru_cache(maxsize=2)
def _validators(contract_dir: str) -> dict[str, Draft202012Validator]:
    ext = schema_dir(contract_dir, "extraction")
    intel = schema_dir(contract_dir, "intelligence")
    resources = [
        (
            EXTRACTION_BASE + f"{n}.schema.json",
            Resource.from_contents(json.loads((ext / f"{n}.schema.json").read_text())),
        )
        for n in ("common", "source_processed")
    ]
    registry: Registry[Any] = Registry().with_resources(resources)
    return {
        TYPE_PROCESSED: Draft202012Validator(
            registry.contents(EXTRACTION_BASE + "source_processed.schema.json"), registry=registry
        ),
        TYPE_REQUEST: Draft202012Validator(json.loads((intel / "request.schema.json").read_text())),
        "run_event": Draft202012Validator(json.loads((intel / "run_event.schema.json").read_text())),
    }


def _check(contract_dir: str, key: str, doc: Any) -> None:
    errs = sorted(_validators(contract_dir)[key].iter_errors(doc), key=lambda e: list(e.path))
    if errs:
        where = "/".join(str(p) for p in errs[0].path) or "<root>"
        raise SchemaError(f"{key}: {where}: {errs[0].message[:200]}")


def decode(contract_dir: str, raw: bytes) -> dict[str, Any]:
    """Parse and validate an incoming message; SchemaError means it belongs in the DLQ."""
    try:
        doc = json.loads(raw)
    except ValueError as exc:
        raise SchemaError("not valid JSON") from exc
    if not isinstance(doc, dict):
        raise SchemaError("not a JSON object")
    mt = doc.get("message_type")
    if mt not in (TYPE_PROCESSED, TYPE_REQUEST):
        raise SchemaError(f"unknown message_type {str(mt)[:64]!r}")
    if doc.get("schema_version") != 1:
        raise SchemaError(f"unsupported schema_version {str(doc.get('schema_version'))[:16]}")
    _check(contract_dir, mt, doc)
    return doc


def message_id(*parts: str) -> str:
    return str(uuid.uuid5(NAMESPACE, ":".join(parts)))


def run_event(contract_dir: str, t: Terminal) -> tuple[str, bytes, dict[str, str]]:
    """(key, value, headers) for intelligence.events."""
    mt = TYPE_SUCCEEDED if t.status == "succeeded" else TYPE_FAILED
    doc: dict[str, Any] = {
        "schema_version": 1,
        "message_type": mt,
        "message_id": message_id(t.run_id, str(t.attempts), mt),
        "produced_at": datetime.now(UTC).isoformat().replace("+00:00", "Z"),
        "job_id": t.job_id,
        "source_id": t.source_id,
        "run_id": t.run_id,
        "feature": t.feature,
        "status": t.status,
        "attempts": max(1, t.attempts),
        "provider": t.provider,
        "model": t.model,
        "input_tokens": t.input_tokens,
        "output_tokens": t.output_tokens,
        "error": None
        if t.error_code is None or t.status == "succeeded"
        else {"code": t.error_code, "class": t.error_class or "permanent", "message": (t.error_message or "")[:1024]},
    }
    _check(contract_dir, "run_event", doc)
    value = json.dumps(doc, separators=(",", ":")).encode()
    return t.source_id, value, {"schema_version": "1", "message_type": mt}
