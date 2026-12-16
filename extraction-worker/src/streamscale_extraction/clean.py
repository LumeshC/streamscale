"""Make extracted values storable. PostgreSQL text and jsonb cannot hold NUL, UTF-8 cannot
encode lone surrogates, and JSON has no NaN or Infinity, yet pages contain all of them.
The raw bytes are stored untouched; only the extracted copy is changed."""

from __future__ import annotations

import math
import re
from typing import Any

_BAD = re.compile("[\x00\ud800-\udfff]")
REPLACEMENT = "�"
WARNING = (
    "content_cleaned",
    "characters or numbers that cannot be stored (NUL, broken Unicode, NaN, Infinity) were replaced",
)


def clean(value: Any) -> tuple[Any, bool]:
    """(storable copy, whether anything changed). Strings: NUL and lone surrogates become
    U+FFFD. Numbers: NaN and Infinity become None. Unchanged values are returned as they are."""
    if isinstance(value, str):
        s, n = _BAD.subn(REPLACEMENT, value)
        return (s, True) if n else (value, False)
    if isinstance(value, float):
        return (value, False) if math.isfinite(value) else (None, True)
    if isinstance(value, dict):
        out: dict[Any, Any] = {}
        changed = False
        for k, v in value.items():
            k2, ck = clean(k)
            v2, cv = clean(v)
            while ck and (k2 in out or k2 in value):  # never drop a field because its cleaned name is taken
                k2 += REPLACEMENT
            out[k2] = v2
            changed = changed or ck or cv
        return (out, True) if changed else (value, False)
    if isinstance(value, list | tuple):
        items = [clean(v) for v in value]
        if not any(c for _, c in items):
            return value, False
        return type(value)(v for v, _ in items), True
    return value, False
