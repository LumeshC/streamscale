"""Normalized content for change detection (Phase 10).

The normalized snapshot is what "the same content" means: two extractions with the same
snapshot hash are the same version. It deliberately ignores values that change on every
fetch without the content changing:

- whitespace and line wrapping;
- volatile tokens in text: ISO date-times, clock times and relative times ("5 minutes ago",
  "just now"), replaced by placeholders. Calendar dates such as "4 March 2024" are content
  and are kept;
- tracking parameters in links (utm_*, fbclid, gclid, …), link order and duplicates;
- fetch-time metadata (HTTP headers, status, timings) and fetch-time keys in structured data.

Changing any rule changes what counts as a change, so the rules are versioned
(NORMALIZER_VERSION, stored with every version); shared test vectors pin them."""

from __future__ import annotations

import difflib
import hashlib
import json
import re
from typing import Any
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

NORMALIZER_VERSION = "normalizer/1"

TRACKING_PARAMS = frozenset(
    {"fbclid", "gclid", "dclid", "msclkid", "mc_cid", "mc_eid", "_ga", "igshid", "ref_src", "yclid", "_hsenc", "_hsmi"}
)
# Metadata produced by the fetch, not by the content.
VOLATILE_METADATA = frozenset(
    {"headers", "http_status", "timings", "fetched_at", "fetch_ms", "extract_ms", "request_id", "response_time_ms"}
)
# Structured-data keys that carry fetch or render time, not content.
VOLATILE_STRUCTURED = frozenset(
    {"@timestamp", "crawled_at", "fetched_at", "retrieved_at", "scraped_at", "cache_buster"}
)

_ISO = re.compile(r"\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?")
_CLOCK = re.compile(r"\b\d{1,2}:\d{2}(?::\d{2})?(?:\s?[AaPp]\.?[Mm]\.?)?(?:\s?(?:UTC|GMT|[A-Z]{2,4}T))?\b")
_RELATIVE = re.compile(
    r"\b(?:\d+|an?|one|a few)\s+(?:seconds?|secs?|minutes?|mins?|hours?|hrs?|days?|weeks?)\s+ago\b|\bjust now\b",
    re.IGNORECASE,
)
_PARA = re.compile(r"\n\s*\n+")
_WS = re.compile(r"\s+")

MAX_PARAGRAPHS = 5000
MAX_SNAPSHOT_TEXT = 256 * 1024


def mask_volatile(text: str) -> str:
    text = _ISO.sub("⟨datetime⟩", text)
    text = _RELATIVE.sub("⟨relative-time⟩", text)
    return _CLOCK.sub("⟨time⟩", text)


def paragraphs(text: str) -> list[str]:
    """Blank-line separated blocks, whitespace collapsed, volatile tokens masked; a text without
    blank lines is split on line breaks instead."""
    text = text[:MAX_SNAPSHOT_TEXT]
    blocks = _PARA.split(text) if _PARA.search(text) else text.splitlines()
    out = [mask_volatile(_WS.sub(" ", b).strip()) for b in blocks]
    return [p for p in out if p][:MAX_PARAGRAPHS]


def canonical_link(url: str) -> str:
    try:
        p = urlsplit(url.strip())
    except ValueError:
        return url.strip()
    query = sorted(
        (k, v)
        for k, v in parse_qsl(p.query, keep_blank_values=True)
        if not k.lower().startswith("utm_") and k.lower() not in TRACKING_PARAMS
    )
    return urlunsplit((p.scheme.lower(), p.netloc.lower(), p.path or "/", urlencode(query), ""))


def _strip_structured(v: Any) -> Any:
    if isinstance(v, dict):
        return {k: _strip_structured(x) for k, x in sorted(v.items()) if k not in VOLATILE_STRUCTURED}
    if isinstance(v, list):
        return [_strip_structured(x) for x in v]
    return v


def snapshot(
    title: str | None, text: str, metadata: dict[str, Any], structured: Any, links: list[str]
) -> dict[str, Any]:
    meta = {k: v for k, v in sorted(metadata.items()) if k not in VOLATILE_METADATA and not isinstance(v, dict | list)}
    return {
        "v": NORMALIZER_VERSION,
        "title": _WS.sub(" ", title).strip() if title else None,
        "paragraphs": paragraphs(text),
        "metadata": meta,
        "structured": _strip_structured(structured) if structured is not None else None,
        "links": sorted({canonical_link(u) for u in links}),
    }


def snapshot_hash(snap: dict[str, Any]) -> str:
    canon = json.dumps(snap, sort_keys=True, ensure_ascii=False, separators=(",", ":")).encode()
    return "sha256:" + hashlib.sha256(canon).hexdigest()


def _flatten(v: Any, prefix: str = "", out: dict[str, Any] | None = None, limit: int = 5000) -> dict[str, Any]:
    out = {} if out is None else out
    if len(out) >= limit:
        return out
    if isinstance(v, dict):
        for k, x in v.items():
            _flatten(x, f"{prefix}.{k}" if prefix else str(k), out, limit)
    elif isinstance(v, list):
        for i, x in enumerate(v):
            _flatten(x, f"{prefix}[{i}]", out, limit)
    else:
        out[prefix or "$"] = v
    return out


def _keyed_diff(old: dict[str, Any], new: dict[str, Any], sample: int = 20) -> dict[str, Any]:
    added = sorted(k for k in new if k not in old)
    removed = sorted(k for k in old if k not in new)
    changed = sorted(k for k in new if k in old and new[k] != old[k])
    return {
        "added": len(added),
        "removed": len(removed),
        "changed": len(changed),
        "examples": {"added": added[:sample], "removed": removed[:sample], "changed": changed[:sample]},
    }


def change_summary(old: dict[str, Any] | None, new: dict[str, Any]) -> dict[str, Any]:
    """What changed between two snapshots. `old` None: the previous content is no longer stored."""
    if old is None:
        return {"previous_available": False}
    op, np_ = old.get("paragraphs") or [], new.get("paragraphs") or []
    sm = difflib.SequenceMatcher(a=op, b=np_, autojunk=False)
    added = removed = changed = 0
    for tag, i1, i2, j1, j2 in sm.get_opcodes():
        if tag == "insert":
            added += j2 - j1
        elif tag == "delete":
            removed += i2 - i1
        elif tag == "replace":
            common = min(i2 - i1, j2 - j1)
            changed += common
            removed += (i2 - i1) - common
            added += (j2 - j1) - common
    ol, nl = set(old.get("links") or []), set(new.get("links") or [])
    return {
        "previous_available": True,
        "title_changed": old.get("title") != new.get("title"),
        "text": {
            "paragraphs_added": added,
            "paragraphs_removed": removed,
            "paragraphs_changed": changed,
            "similarity": round(sm.ratio(), 3),
        },
        "metadata": _keyed_diff(old.get("metadata") or {}, new.get("metadata") or {}),
        "structured": _keyed_diff(_flatten(old.get("structured")), _flatten(new.get("structured"))),
        "links": {
            "added": len(nl - ol),
            "removed": len(ol - nl),
            "examples": {"added": sorted(nl - ol)[:10], "removed": sorted(ol - nl)[:10]},
        },
    }
