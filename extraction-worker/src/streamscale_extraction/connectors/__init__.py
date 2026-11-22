"""Connector registry: exactly one connector per source type."""

from __future__ import annotations

from ..errors import ExtractionError
from .base import Connector
from .data import CsvConnector, JsonConnector, RestApiConnector, XmlConnector
from .html import HtmlConnector

# Milestone 7.1 connectors. pdf/docx/xlsx/image/zip (7.2) and html_rendered (7.3)
# are classified already but have no connector yet.
_CONNECTORS: list[Connector] = [HtmlConnector(), JsonConnector(), RestApiConnector(), XmlConnector(), CsvConnector()]

PLANNED = {"pdf": "7.2", "docx": "7.2", "xlsx": "7.2", "image": "7.2", "zip": "7.2", "html_rendered": "7.3"}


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
