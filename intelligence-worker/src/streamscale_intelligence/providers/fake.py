"""Deterministic provider for tests, CI and demos (AI_PROVIDER=fake): no model, no network.

Its outputs are simple heuristics over the document, so they are reproducible and always
pass the same validation and evidence checks as model output. They are not meant to be
good; they exercise the pipeline."""

from __future__ import annotations

import re

from ..errors import Usage
from ..features import keywords
from ..features.model_features import verify_entities
from .base import Document, FeatureResult

MODEL = "heuristic-v1"

_SENTENCE = re.compile(r"(?<=[.!?])\s+")
_PROPER = re.compile(r"\b(?:[A-Z][a-z]+(?:\s+(?:of|de|la|von)\s+)?)(?:\s*[A-Z][a-z]+)+\b|\b[A-Z]{2,}\b")
_DATE = re.compile(
    r"\b(?:\d{1,2}\s+)?(?:January|February|March|April|May|June|July|August|September|October|November|December)"
    r"(?:\s+\d{1,2})?,?\s+\d{4}\b|\b\d{4}-\d{2}-\d{2}\b"
)
_MONEY = re.compile(r"(?:[$€£]\s?\d[\d,]*(?:\.\d+)?|\b\d[\d,]*(?:\.\d+)?\s?(?:USD|EUR|GBP)\b)")
_ORG_HINT = re.compile(r"\b(?:Inc|Ltd|Corp|GmbH|LLC|University|Agency|Ministry|Council|Company)\b")

_CLASS_RULES = [
    ("product", ("price", "add to cart", "in stock", "buy", "sku")),
    ("news", ("reported", "said on", "according to", "press", "breaking")),
    ("documentation", ("install", "configuration", "usage", "api", "example")),
    ("legal", ("terms", "agreement", "liability", "pursuant")),
    ("financial", ("revenue", "earnings", "quarter", "shares")),
    ("scientific", ("study", "abstract", "results", "methods")),
]


def _sentences(text: str) -> list[str]:
    return [s.strip() for s in _SENTENCE.split(text.strip()) if s.strip()]


class HeuristicFeatures:
    provider = "fake"
    model = MODEL

    def summarize(self, doc: Document) -> FeatureResult:
        picked: list[str] = []
        for s in _sentences(doc.text):
            if len(" ".join([*picked, s])) > 400:
                break
            picked.append(s)
        summary = " ".join(picked) or doc.text[:400].strip() or (doc.title or "")
        if len(summary) < 20:
            summary = (summary + " (very short document)").strip()
        return FeatureResult({"summary": summary, "parts": 1, "truncated_input": doc.stored_text_cut}, Usage())

    def extract_entities(self, doc: Document) -> FeatureResult:
        raw: list[dict[str, str]] = []
        for rx, etype in ((_DATE, "date"), (_MONEY, "money"), (_PROPER, "other")):
            for m in rx.finditer(doc.text):
                name = m.group(0).strip()
                kind = "organization" if etype == "other" and _ORG_HINT.search(name) else etype
                raw.append({"text": name, "type": kind, "quote": name})
                if len(raw) >= 50:
                    break
        return FeatureResult(verify_entities(doc.text, raw, truncated=doc.stored_text_cut), Usage())

    def classify(self, doc: Document) -> FeatureResult:
        low = ((doc.title or "") + " " + doc.text[:20_000]).lower()
        label, best = "other", 0
        for name, cues in _CLASS_RULES:
            hits = sum(low.count(c) for c in cues)
            if hits > best:
                label, best = name, hits
        return FeatureResult(
            {"label": label, "confidence": "low", "taxonomy": "taxonomy/v1", "truncated_input": doc.stored_text_cut},
            Usage(),
        )

    def topics(self, doc: Document) -> FeatureResult:
        terms = [str(k["term"]) for k in keywords.extract(doc.text, doc.title, limit=5)]
        return FeatureResult({"topics": terms[:5], "truncated_input": doc.stored_text_cut}, Usage())
