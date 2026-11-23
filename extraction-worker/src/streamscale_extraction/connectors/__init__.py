"""Connector registry: exactly one connector per source type."""

from __future__ import annotations

from typing import Any

from ..errors import ExtractionError
from .archive import ZipConnector
from .base import Connector
from .data import CsvConnector, JsonConnector, RestApiConnector, XmlConnector
from .documents import DocxConnector, ImageConnector, PdfConnector, XlsxConnector
from .html import HtmlConnector, HtmlRenderedConnector

# Milestones 7.1-7.3: one connector per source type.
_CONNECTORS: list[Connector] = [
    HtmlConnector(),
    JsonConnector(),
    RestApiConnector(),
    XmlConnector(),
    CsvConnector(),
    PdfConnector(),
    DocxConnector(),
    XlsxConnector(),
    ImageConnector(),
    ZipConnector(),
    HtmlRenderedConnector(),
]

PLANNED: dict[str, str] = {}


def registry() -> dict[str, Connector]:
    out: dict[str, Connector] = {}
    for c in _CONNECTORS:
        for st in c.source_types:
            if st in out:
                raise RuntimeError(f"two connectors claim source type {st}")
            out[st] = c
    return out


def connector_for(source_type: str) -> Connector:
    reg = registry()
    if source_type in reg:
        return reg[source_type]
    if source_type in PLANNED:
        raise ExtractionError(
            "unsupported_content_type", f"no {source_type} connector yet (planned for milestone {PLANNED[source_type]})"
        )
    raise ExtractionError("unsupported_content_type", f"no connector for {source_type}")


def extract_sandboxed(source_type: str, payload: Any, classification: Any, ctx: Any) -> Any:
    """Entry point executed inside the sandbox child (module-level, so it pickles by reference)."""
    return connector_for(source_type).extract(payload, classification, ctx)
