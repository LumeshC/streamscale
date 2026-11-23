"""Module-level targets for sandbox tests (must be importable by the child process)."""

from __future__ import annotations

import time

from streamscale_extraction.errors import ExtractionError


def ok(x: int) -> int:
    return x * 2


def hang() -> None:
    time.sleep(60)


def burn_memory() -> int:
    blocks = []
    while True:
        blocks.append(bytearray(64 * 1024 * 1024))
        if len(blocks) > 1000:
            return len(blocks)


def raise_extraction() -> None:
    raise ExtractionError("parse_error", "bad document")


def crash() -> None:
    raise KeyError("secret-payload-should-not-leak")
