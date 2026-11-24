"""Evidence verification: a quote counts only if it really occurs in the source text.

Matching ignores differences in whitespace and letter case (models often reflow lines or
change capitalization), and returns offsets into the original text."""

from __future__ import annotations

import re
from dataclasses import dataclass

MIN_QUOTE_CHARS = 3
MAX_QUOTE_CHARS = 500


@dataclass(frozen=True)
class Evidence:
    quote: str  # the exact source text (not the model's version)
    start: int
    end: int

    def as_dict(self) -> dict[str, object]:
        return {"quote": self.quote, "start": self.start, "end": self.end}


def _normalize(text: str) -> tuple[str, list[int]]:
    """Lower-cased text with whitespace runs collapsed to one space, and for each
    normalized character the index of the original character it came from."""
    out: list[str] = []
    index: list[int] = []
    prev_space = False
    for i, ch in enumerate(text):
        if ch.isspace():
            if prev_space:
                continue
            out.append(" ")
            prev_space = True
        else:
            out.append(ch.lower())
            prev_space = False
        index.append(i)
    return "".join(out), index


class EvidenceIndex:
    """Normalizes the source once; locates many quotes."""

    def __init__(self, text: str) -> None:
        self.text = text
        self._norm, self._map = _normalize(text)

    def find(self, quote: str) -> Evidence | None:
        q, _ = _normalize(quote.strip())
        if not MIN_QUOTE_CHARS <= len(q) <= MAX_QUOTE_CHARS:
            return None
        i = self._norm.find(q)
        if i < 0:
            return None
        start = self._map[i]
        end = self._map[i + len(q) - 1] + 1
        return Evidence(self.text[start:end], start, end)

    def count(self, phrase: str) -> int:
        q, _ = _normalize(phrase.strip())
        if not q:
            return 0
        n, i = 0, self._norm.find(q)
        while i >= 0:
            n += 1
            i = self._norm.find(q, i + len(q))
        return n

    @staticmethod
    def _name_pattern(name: str) -> re.Pattern[str] | None:
        words = name.split()
        if not words or len(name.strip()) < 2:
            return None
        body = r"\s+".join(re.escape(w) for w in words)
        return re.compile(r"(?<!\w)" + body + r"(?!\w)", re.IGNORECASE)

    def find_name(self, name: str) -> Evidence | None:
        """First whole-word occurrence of a name (any whitespace between words, any case)."""
        p = self._name_pattern(name)
        m = p.search(self.text) if p else None
        return Evidence(m.group(0), m.start(), m.end()) if m else None

    def count_name(self, name: str) -> int:
        p = self._name_pattern(name)
        return sum(1 for _ in p.finditer(self.text)) if p else 0

    def context(self, start: int, end: int, reach: int = 160) -> Evidence:
        """The sentence (or line) around [start, end), at most `reach` characters on each side."""
        lo = max(0, start - reach)
        hi = min(len(self.text), end + reach)
        left = self.text[lo:start]
        cut = max(left.rfind(". "), left.rfind("\n"), left.rfind("! "), left.rfind("? "))
        s = lo + cut + 1 if cut >= 0 else lo
        right = self.text[end:hi]
        ends = [i for i in (right.find(". "), right.find("\n"), right.find("! "), right.find("? ")) if i >= 0]
        e = end + min(ends) + 1 if ends else hi
        if cut < 0 and s > 0:  # no boundary found: do not start inside a word
            while s < start and not self.text[s - 1].isspace():
                s += 1
        if not ends and e < len(self.text):  # nor end inside one
            while e > end and not self.text[e].isspace():
                e -= 1
        while s < start and self.text[s].isspace():
            s += 1
        while e > end and self.text[e - 1].isspace():
            e -= 1
        return Evidence(self.text[s:e], s, e)
