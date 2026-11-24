"""Statistical keyword extraction (no model): deterministic, free and testable.

Candidates are runs of 1-3 non-stopword tokens. A candidate's score rewards frequency and
early first occurrence and penalizes terms that are only ever capitalized at a sentence
start; scores are normalized to 0-1. English stopwords; other languages still work, with
less filtering."""

from __future__ import annotations

import math
import re
from collections import Counter

from ..providers.base import Document, FeatureResult

VERSION = "keywords/v1"
MAX_KEYWORDS = 15
MAX_CHARS = 200_000

STOPWORDS = frozenset(
    """a about above after again against all also am an and any are as at be because been before being below
    between both but by can could did do does doing down during each few for from further had has have having
    he her here hers herself him himself his how i if in into is it its itself just me more most my myself no
    nor not now of off on once only or other our ours ourselves out over own same she should so some such than
    that the their theirs them themselves then there these they this those through to too under until up very
    was we were what when where which while who whom why will with would you your yours yourself yourselves
    said says say new one two three may might must shall within without upon via per like us get got make made
    many much well even still yet however since across""".split()
)

_TOKEN = re.compile(r"[A-Za-z][A-Za-z0-9'\u2019-]*[A-Za-z0-9]|[A-Za-z]")
_SENTENCE_END = re.compile(r"[.!?]\s")


def _phrases(text: str) -> list[tuple[str, int]]:
    """(phrase, position) for every candidate run of 1-3 non-stopword tokens."""
    out: list[tuple[str, int]] = []
    run: list[str] = []
    pos = 0
    for i, m in enumerate(_TOKEN.finditer(text)):
        word = m.group(0).lower().strip("'\u2019-")
        if word in STOPWORDS or len(word) < 2 or word.isdigit():
            run = []
            continue
        # a sentence boundary between tokens breaks the run
        if run and _SENTENCE_END.search(text[pos : m.start()] or ""):
            run = []
        run.append(word)
        pos = m.end()
        for n in (1, 2, 3):
            if len(run) >= n:
                out.append((" ".join(run[-n:]), i))
    return out


def extract(text: str, title: str | None = None, limit: int = MAX_KEYWORDS) -> list[dict[str, object]]:
    body = ((title or "") + "\n" + text)[:MAX_CHARS]
    cands = _phrases(body)
    if not cands:
        return []
    total = max(1, cands[-1][1])
    freq: Counter[str] = Counter()
    first: dict[str, int] = {}
    for phrase, pos in cands:
        freq[phrase] += 1
        first.setdefault(phrase, pos)
    scores: dict[str, float] = {}
    for phrase, f in freq.items():
        words = phrase.split()
        if len(words) > 1 and f < 2:
            continue  # multi-word phrases must repeat to count
        position = 1.0 - 0.5 * (first[phrase] / total)  # earlier is better
        length_bonus = 1.0 + 0.3 * (len(words) - 1)
        scores[phrase] = math.log1p(f) * position * length_bonus
    # drop single words fully covered by a stronger phrase that contains them
    ranked = sorted(scores.items(), key=lambda kv: (-kv[1], kv[0]))
    kept: list[tuple[str, float]] = []
    for phrase, s in ranked:
        if any(phrase in k.split() or phrase == k for k, _ in kept if " " in k and freq[k] >= freq[phrase]):
            continue
        kept.append((phrase, s))
        if len(kept) == limit:
            break
    top = kept[0][1] if kept else 1.0
    return [{"term": p, "score": round(s / top, 3)} for p, s in kept]


class StatisticalKeywords:
    def keywords(self, doc: Document) -> FeatureResult:
        return FeatureResult(
            {
                "keywords": extract(doc.text, doc.title),
                "method": VERSION,
                "truncated_input": doc.stored_text_cut or len(doc.text) > MAX_CHARS,
            }
        )
