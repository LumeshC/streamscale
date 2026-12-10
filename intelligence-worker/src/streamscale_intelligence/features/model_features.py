"""Prompt-based capabilities over any TextModel: summary, entities, classification, topics."""

from __future__ import annotations

from typing import Any

from ..errors import Usage
from ..providers.base import Document, FeatureResult, TextModel
from . import prompts
from .evidence import EvidenceIndex
from .keywords import STOPWORDS
from .llm import ask_json
from .text import budget_chars, head

MAX_SUMMARY_PARTS = 6
SUMMARY_MIN_CHARS, SUMMARY_MAX_CHARS = 20, 2000
TOPIC_MIN_CHARS, TOPIC_MAX_CHARS = 2, 60


def _check_summary(d: dict[str, Any]) -> list[str]:
    s = str(d.get("summary", "")).strip()
    if not SUMMARY_MIN_CHARS <= len(s) <= SUMMARY_MAX_CHARS:
        return [f"summary must be {SUMMARY_MIN_CHARS}-{SUMMARY_MAX_CHARS} characters, got {len(s)}"]
    return []


def _check_topics(d: dict[str, Any]) -> list[str]:
    bad = [t for t in d.get("topics", []) if not TOPIC_MIN_CHARS <= len(str(t).strip()) <= TOPIC_MAX_CHARS]
    return [f"topic labels must be {TOPIC_MIN_CHARS}-{TOPIC_MAX_CHARS} characters"] if bad else []


class ModelFeatures:
    """Implements Summarizer, EntityExtractor and Classifier with one TextModel."""

    def __init__(self, model: TextModel, max_input_tokens: int, max_output_tokens: int) -> None:
        self.model = model
        self.budget = budget_chars(max_input_tokens)
        self.max_out = max_output_tokens

    # ---- summary: whole document when it fits, else map-reduce over up to 6 parts ----
    def summarize(self, doc: Document) -> FeatureResult:
        usage = Usage()
        text = doc.text.strip()
        if len(text) <= self.budget:
            out = ask_json(
                self.model,
                system=prompts.SYSTEM,
                prompt=prompts.summary_prompt(prompts.wrap(doc.title, text)),
                schema=prompts.SUMMARY_SCHEMA,
                max_tokens=self.max_out,
                usage=usage,
                check=_check_summary,
            )
            return FeatureResult(
                {"summary": out["summary"].strip(), "parts": 1, "truncated_input": doc.stored_text_cut}, usage
            )
        parts: list[str] = []
        rest = text
        while rest and len(parts) < MAX_SUMMARY_PARTS:
            piece, _ = head(rest, self.budget)
            rest = rest[len(piece) :].lstrip()
            label = f"part {len(parts) + 1}"
            out = ask_json(
                self.model,
                system=prompts.SYSTEM,
                prompt=prompts.summary_prompt(prompts.wrap(doc.title, piece), part=label),
                schema=prompts.SUMMARY_SCHEMA,
                max_tokens=self.max_out,
                usage=usage,
                check=_check_summary,
            )
            parts.append(out["summary"].strip())
        merged = ask_json(
            self.model,
            system=prompts.SYSTEM,
            prompt=prompts.summary_merge_prompt(parts),
            schema=prompts.SUMMARY_SCHEMA,
            max_tokens=self.max_out,
            usage=usage,
            check=_check_summary,
        )
        return FeatureResult(
            {
                "summary": merged["summary"].strip(),
                "parts": len(parts),
                "truncated_input": bool(rest) or doc.stored_text_cut,
            },
            usage,
        )

    # ---- entities: every entity needs a quote that really occurs in the document ----
    def extract_entities(self, doc: Document) -> FeatureResult:
        usage = Usage()
        text, cut = head(doc.text, self.budget)
        out = ask_json(
            self.model,
            system=prompts.SYSTEM,
            prompt=prompts.entities_prompt(prompts.wrap(doc.title, text)),
            schema=prompts.ENTITIES_SCHEMA,
            max_tokens=self.max_out,
            usage=usage,
        )
        return FeatureResult(verify_entities(doc.text, out["entities"], truncated=cut or doc.stored_text_cut), usage)

    # ---- classification and topics ----
    def classify(self, doc: Document) -> FeatureResult:
        usage = Usage()
        text, cut = head(doc.text, self.budget)
        out = ask_json(
            self.model,
            system=prompts.SYSTEM,
            prompt=prompts.classification_prompt(prompts.wrap(doc.title, text)),
            schema=prompts.CLASSIFICATION_SCHEMA,
            max_tokens=128,
            usage=usage,
        )
        return FeatureResult(
            {
                "label": out["label"],
                "confidence": out["confidence"],
                "taxonomy": prompts.TAXONOMY_VERSION,
                "truncated_input": cut or doc.stored_text_cut,
            },
            usage,
        )

    def topics(self, doc: Document) -> FeatureResult:
        usage = Usage()
        text, cut = head(doc.text, self.budget)
        out = ask_json(
            self.model,
            system=prompts.SYSTEM,
            prompt=prompts.topics_prompt(prompts.wrap(doc.title, text)),
            schema=prompts.TOPICS_SCHEMA,
            max_tokens=256,
            usage=usage,
            check=_check_topics,
        )
        seen: list[str] = []
        for t in out["topics"]:
            label = " ".join(str(t).split()).lower()
            if label and label not in seen:
                seen.append(label)
        return FeatureResult({"topics": seen[:5], "truncated_input": cut or doc.stored_text_cut}, usage)


def _plausible(name: str, etype: str) -> bool:
    """Named entities in Latin script carry a capital letter or a digit (names, dates, amounts).
    Text in scripts without letter case is accepted as is."""
    if len(name) < 2:
        return False
    if " " not in name and name.lower() in STOPWORDS:  # "This", "The" at a sentence start
        return False
    if etype in ("money", "date") and any(ch.isdigit() for ch in name):
        return True
    latin = all(ord(ch) < 0x250 for ch in name if ch.isalpha())
    return not latin or any(ch.isupper() or ch.isdigit() for ch in name)


def verify_entities(text: str, raw: list[dict[str, Any]], *, truncated: bool) -> dict[str, Any]:
    """Keep entities that occur in the text, with evidence taken from the text.

    The entity itself must occur in the source (otherwise it is dropped as unverified). The
    evidence is the model's quote when that quote occurs in the source and contains the entity;
    otherwise the worker uses the sentence around the entity's first occurrence. Either way the
    evidence is exact source text with offsets; `source` says which way it was found."""
    idx = EvidenceIndex(text)
    merged: dict[tuple[str, str], dict[str, Any]] = {}
    dropped = implausible = 0
    for e in raw:
        name = " ".join(str(e.get("text", "")).split())
        etype = str(e.get("type", "other"))
        if not _plausible(name, etype):
            implausible += 1
            continue
        at = idx.find_name(name)
        if at is None:
            dropped += 1
            continue
        ev = idx.find(str(e.get("quote", "")))
        source = "quote"
        if ev is None or name.lower() not in " ".join(ev.quote.split()).lower():
            ev, source = idx.context(at.start, at.end), "located"
        key = (name.lower(), etype)
        evd = {**ev.as_dict(), "source": source}
        if key in merged:
            known = [(x["start"], x["end"]) for x in merged[key]["evidence"]]
            if (ev.start, ev.end) not in known and len(merged[key]["evidence"]) < 3:
                merged[key]["evidence"].append(evd)
            continue
        merged[key] = {"text": at.quote, "type": etype, "mentions": max(1, idx.count_name(name)), "evidence": [evd]}
    entities = sorted(merged.values(), key=lambda x: (-int(x["mentions"]), str(x["text"]).lower()))[
        : prompts.MAX_ENTITIES
    ]
    return {
        "entities": entities,
        "dropped_unverified": dropped,
        "dropped_implausible": implausible,
        "truncated_input": truncated,
    }
