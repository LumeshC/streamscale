"""JSON logging with the same shape as the Go services (pkg/logging). Prompts, document
text and model output are never logged."""

from __future__ import annotations

import json
import logging
import os
import re
import sys
from datetime import UTC, datetime
from typing import Any
from urllib.parse import urlsplit

from . import tracing

_RESERVED = set(logging.LogRecord("", 0, "", 0, "", (), None).__dict__) | {"message", "asctime"}


class JSONFormatter(logging.Formatter):
    def __init__(self, service: str) -> None:
        super().__init__()
        self.service = service

    def format(self, record: logging.LogRecord) -> str:
        out: dict[str, Any] = {
            "time": datetime.fromtimestamp(record.created, UTC).isoformat().replace("+00:00", "Z"),
            "level": record.levelname.replace("WARNING", "WARN"),
            "msg": record.getMessage(),
            "service": self.service,
            **tracing.ids(),  # trace_id, span_id of the current span (Phase 11.3)
        }
        for k, v in record.__dict__.items():
            if k not in _RESERVED and not k.startswith("_"):
                out[k] = v
        if record.exc_info and record.exc_info[0] is not None:
            out["exc_type"] = record.exc_info[0].__name__
        return json.dumps(out, default=str)


def setup(service: str) -> logging.Logger:
    level = os.environ.get("LOG_LEVEL", "info").upper().replace("WARN", "WARNING")
    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(JSONFormatter(service))
    root = logging.getLogger()
    root.handlers[:] = [handler]
    root.setLevel(getattr(logging, level, logging.INFO))
    # Third-party loggers can print URLs with query strings; keep them quiet.
    for name in ("httpx", "httpcore", "urllib3"):
        logging.getLogger(name).setLevel(logging.WARNING)
    return logging.getLogger(service)


def redact_url(raw: str) -> str:
    """scheme://host/path with the query replaced by ?<redacted>; drops userinfo/fragment."""
    try:
        p = urlsplit(raw)
    except ValueError:
        return "<unparseable-url>"
    if not p.scheme or not p.hostname:
        return "<unparseable-url>"
    host = p.hostname
    if ":" in host:
        host = f"[{host}]"
    try:
        port = p.port
    except ValueError:
        port = None
    if port:
        host += f":{port}"
    out = f"{p.scheme}://{host}{p.path}"
    if p.query or raw.rstrip("#").endswith("?"):
        out += "?<redacted>"
    return out


_URL_RE = re.compile(r"https?://[^\s\"'<>]+")


def sanitize(message: str, limit: int = 1024) -> str:
    """Redact URLs inside free text and cap its length (for stored error messages)."""
    cleaned = _URL_RE.sub(lambda m: redact_url(m.group(0)), message)
    return cleaned[:limit]
