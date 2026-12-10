"""Text budgeting and chunking. Token counts are estimated conservatively at 3 characters
per token, so a prompt never exceeds the model's context (Ollama would silently drop
the start of an oversized prompt, including the instructions)."""

from __future__ import annotations

import re

CHARS_PER_TOKEN = 3
_PARA = re.compile(r"\n\s*\n")


def budget_chars(max_tokens: int) -> int:
    return max(500, max_tokens * CHARS_PER_TOKEN)


def head(text: str, limit: int) -> tuple[str, bool]:
    """The first `limit` characters, cut at a paragraph or sentence end when one is near."""
    if len(text) <= limit:
        return text, False
    cut = text[:limit]
    for sep in ("\n\n", ". ", "\n"):
        i = cut.rfind(sep)
        if i >= limit * 0.8:
            return cut[: i + len(sep)].rstrip(), True
    return cut, True


def chunk_spans(text: str, size: int, overlap: int) -> list[tuple[int, int]]:
    """[start, end) spans of at most `size` characters, preferring paragraph then sentence
    boundaries, consecutive spans overlapping by about `overlap` characters."""
    if size <= overlap:
        raise ValueError("size must exceed overlap")
    n = len(text)
    spans: list[tuple[int, int]] = []
    start = 0
    while start < n:
        end = min(n, start + size)
        if end < n:
            window = text[start:end]
            best = -1
            for m in _PARA.finditer(window):
                if m.start() >= size * 0.5:
                    best = m.start()
            if best < 0:
                dot = window.rfind(". ")
                best = dot + 1 if dot >= size * 0.5 else -1
            if best > 0:
                end = start + best
        spans.append((start, end))
        if end >= n:
            break
        start = max(end - overlap, start + 1)
        # do not start a chunk inside a word
        while start < end and start > 0 and not text[start - 1].isspace():
            start += 1
    return spans
