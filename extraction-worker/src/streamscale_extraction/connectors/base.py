"""Connector contract (spec "Connectors → Common interface")."""

from __future__ import annotations

import time
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import TYPE_CHECKING, Any, Protocol

from ..classify import Classification
from ..clean import WARNING as CLEAN_WARNING
from ..clean import clean
from ..errors import ExtractionError
from ..fetch import FetchedPayload

if TYPE_CHECKING:
    from .archive import ArchiveLimits

LINK_KINDS = {"anchor", "canonical", "alternate", "next", "prev", "image", "document", "api_next"}


@dataclass(frozen=True)
class Limits:
    max_links: int = 1000
    max_text_bytes: int = 10_485_760
    inline_structured_bytes: int = 256 * 1024
    json_max_depth: int = 64
    xml_max_nodes: int = 200_000
    csv_max_rows: int = 1_000_000
    csv_inline_rows: int = 1000
    api_max_pages: int = 5


@dataclass
class ExtractContext:
    deadline: float  # time.monotonic() deadline
    profile: str = "auto"
    render_mode: str = "auto"
    options: dict[str, Any] = field(default_factory=dict)
    limits: Limits = field(default_factory=Limits)
    # rest_api: fetch a next page (same fetch layer, robots and proxy); injected by the worker.
    # Not picklable: set to None before crossing into the sandbox.
    fetch_page: Callable[[str], FetchedPayload] | None = None
    archive_limits: ArchiveLimits = field(default_factory=lambda: _archive_limits())
    ocr_enabled: bool = False
    audit: bool = False  # collect facts for a website report (audit.py)

    def remaining(self) -> float:
        return self.deadline - time.monotonic()

    def check_deadline(self) -> None:
        if time.monotonic() > self.deadline:
            raise ExtractionError("parse_timeout", "extraction exceeded its time budget")


@dataclass
class Link:
    url: str
    text: str | None
    rel: str | None
    kind: str


@dataclass
class ConnectorOutput:
    title: str | None = None
    text: str | None = None
    structured_data: dict[str, Any] | None = None
    # Large structured content stored as the "structured" artifact (e.g. CSV rows as JSONL).
    structured_artifact: bytes | None = None
    metadata: dict[str, Any] = field(default_factory=dict)
    links: list[Link] = field(default_factory=list)
    warnings: list[dict[str, str]] = field(default_factory=list)
    partial: bool = False
    profile: str = "generic"
    source_type: str | None = None  # connectors may refine (e.g. rest_api pages)

    def warn(self, code: str, message: str) -> None:
        self.warnings.append({"code": code, "message": message})

    def warn_cleaned(self) -> None:
        if not any(w["code"] == CLEAN_WARNING[0] for w in self.warnings):
            self.warn(*CLEAN_WARNING)

    def make_storable(self) -> None:
        """Replace what the database cannot hold in every extracted value (see clean.py)."""
        changed = False
        for name in ("title", "text", "structured_data", "metadata", "warnings"):
            value, c = clean(getattr(self, name))
            if c:
                setattr(self, name, value)
                changed = True
        for i, ln in enumerate(self.links):
            fields, c = clean((ln.url, ln.text, ln.rel, ln.kind))
            if c:
                self.links[i] = Link(*fields)
                changed = True
        if changed:
            self.warn_cleaned()


class Connector(Protocol):
    name: str
    version: str
    source_types: frozenset[str]

    def supports(self, c: Classification) -> bool: ...

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput: ...


def decode_text(body: bytes, charset: str | None) -> str:
    """Decode with BOM, declared charset, then charset detection."""
    for bom, enc in ((b"\xef\xbb\xbf", "utf-8"), (b"\xff\xfe", "utf-16"), (b"\xfe\xff", "utf-16")):
        if body.startswith(bom):
            return body.decode(enc, errors="replace").lstrip("﻿")
    if charset:
        try:
            return body.decode(charset, errors="replace")
        except LookupError:
            pass
    try:
        return body.decode("utf-8")
    except UnicodeDecodeError:
        from charset_normalizer import from_bytes

        best = from_bytes(body[:1_000_000]).best()
        enc = best.encoding if best is not None else "latin-1"
        return body.decode(enc, errors="replace")


def json_depth_ok(text: str, max_depth: int) -> bool:
    """Pre-scan nesting depth without parsing (avoids recursion bombs)."""
    depth = 0
    in_str = False
    esc = False
    for ch in text:
        if in_str:
            if esc:
                esc = False
            elif ch == "\\":
                esc = True
            elif ch == '"':
                in_str = False
            continue
        if ch == '"':
            in_str = True
        elif ch in "[{":
            depth += 1
            if depth > max_depth:
                return False
        elif ch in "]}":
            depth -= 1
    return True


def schema_summary(doc: Any, max_keys: int = 100) -> dict[str, Any]:
    def t(v: Any) -> str:
        if v is None:
            return "null"
        if isinstance(v, bool):
            return "boolean"
        if isinstance(v, int | float):
            return "number"
        if isinstance(v, str):
            return "string"
        if isinstance(v, list):
            return "array"
        return "object"

    out: dict[str, Any] = {"type": t(doc)}
    if isinstance(doc, dict):
        out["keys"] = {k: t(v) for k, v in list(doc.items())[:max_keys]}
        arrays = {k: len(v) for k, v in doc.items() if isinstance(v, list)}
        if arrays:
            out["array_lengths"] = dict(list(arrays.items())[:max_keys])
    elif isinstance(doc, list):
        out["length"] = len(doc)
        objs = [x for x in doc if isinstance(x, dict)]
        if objs:
            keys: dict[str, str] = {}
            for o in objs[:100]:
                for k, v in o.items():
                    keys.setdefault(k, t(v))
            out["record_count"] = len(objs)
            out["record_keys"] = dict(list(keys.items())[:max_keys])
    return out


def _archive_limits() -> ArchiveLimits:
    from .archive import ArchiveLimits

    return ArchiveLimits()
