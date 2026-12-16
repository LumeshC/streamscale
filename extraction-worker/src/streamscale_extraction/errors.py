"""Extraction error model. Classes come from the shared catalog
(pkg/extraction/contract/schemas/v1/error_codes.json): one source of truth for Go and Python."""

from __future__ import annotations

import json
from dataclasses import dataclass
from functools import lru_cache
from pathlib import Path
from typing import Any

MALFORMED = "malformed"
PERMANENT = "permanent"
TRANSIENT = "transient"


@lru_cache(maxsize=4)
def _catalog(contract_dir: str) -> dict[str, Any]:
    data: dict[str, Any] = json.loads((Path(contract_dir) / "error_codes.json").read_text())
    return data


_CONTRACT_DIR: list[str] = []


def init_catalog(contract_dir: str) -> None:
    _CONTRACT_DIR[:] = [contract_dir]
    _catalog(contract_dir)


def _cat() -> dict[str, Any]:
    if not _CONTRACT_DIR:
        from .config import _default_contract_dir

        init_catalog(_default_contract_dir())
    return _catalog(_CONTRACT_DIR[0])


def class_of(code: str) -> str:
    cat = _cat()
    codes: dict[str, str] = cat["codes"]
    if code in codes:
        return codes[code]
    if len(code) == 8 and code.startswith("http_") and code[5:].isdigit():
        n = int(code[5:])
        if n in cat["http_status"]["transient"] or n >= 500:
            return TRANSIENT
        return PERMANENT
    return PERMANENT


def known_codes() -> dict[str, str]:
    return dict(_cat()["codes"])


def code_for_http_status(status: int) -> str:
    named: dict[str, str] = _cat()["http_status"]["permanent_named"]
    return named.get(str(status), f"http_{status}")


@dataclass
class ExtractionError(Exception):
    """A classified failure of one source attempt."""

    code: str
    message: str
    http_status: int | None = None
    retry_after_s: float | None = None

    def __post_init__(self) -> None:
        super().__init__(f"{self.code}: {self.message}")

    @property
    def error_class(self) -> str:
        return class_of(self.code)

    @property
    def retryable(self) -> bool:
        return self.error_class == TRANSIENT


class InfraError(Exception):
    """The worker's own dependency (PostgreSQL, S3, Kafka) failed. Never charged to the source."""

    def __init__(self, dependency: str, cause: BaseException) -> None:
        super().__init__(f"{dependency}: {type(cause).__name__}")
        self.dependency = dependency
        self.cause = cause


class ResultRejected(Exception):
    """PostgreSQL is up but refuses this result's data. Retrying cannot help: the source fails
    (unstorable_content) instead of blocking the queue as a dependency outage would."""

    def __init__(self, cause: BaseException) -> None:
        super().__init__(type(cause).__name__)  # the type only: the message can quote page content


class LeaseLost(Exception):
    """Another worker (or the sweeper) took over this source; drop our result."""
