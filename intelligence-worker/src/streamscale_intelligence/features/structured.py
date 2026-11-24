"""Schema-constrained extraction with grounded fields.

The model fills each top-level field of the user's schema with a value (or null) and a quote.
The worker then decides, per field, what can be trusted:

- found: every scalar in the value occurs in the source text (strings as whole words, numbers
  by value whatever their formatting), or, for booleans and enum labels that cannot be
  located, the model's quote occurs in the text. Evidence is exact source text with offsets.
- uncertain: the model gave a value that the text does not support. The proposal is shown in
  `fields` but NOT put into `data`.
- missing: the model said the document does not state it (null or an empty list).

`data` contains only found values (others null) and is validated against the user schema
with nullable fields; `schema_valid` says whether it also passes the strict schema (all
required fields found)."""

from __future__ import annotations

import re
from typing import Any

from jsonschema import Draft202012Validator

from ..errors import AIError, Usage
from ..providers.base import Document, FeatureResult, TextModel
from . import prompts, userschema
from .evidence import Evidence, EvidenceIndex
from .llm import ask_json
from .text import budget_chars, head

_NUMBER = re.compile("\\d[\\d,.\u202f\u00a0 ]*\\d|\\d")


_SMALL = (
    "zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen "
    "seventeen eighteen nineteen twenty"
).split()
_TENS = {"thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "seventy": 70, "eighty": 80, "ninety": 90, "hundred": 100}
_WORD_NUMBERS = {w: i for i, w in enumerate(_SMALL)} | _TENS
_NUMBER_WORD = re.compile(r"\b(" + "|".join(_WORD_NUMBERS) + r")\b", re.IGNORECASE)


def _numbers(text: str) -> list[tuple[float, int, int]]:
    """Every number in the text with its span: digits (any grouping) and English number
    words up to twenty plus round tens ("ten working days", "forty minutes")."""
    out: list[tuple[float, int, int]] = []
    for m in _NUMBER.finditer(text):
        raw = re.sub("[,\u202f\u00a0 ]", "", m.group(0))
        try:
            out.append((float(raw), m.start(), m.end()))
        except ValueError:
            continue
    for m in _NUMBER_WORD.finditer(text):
        out.append((float(_WORD_NUMBERS[m.group(1).lower()]), m.start(), m.end()))
    return out


class Grounder:
    def __init__(self, text: str) -> None:
        self.idx = EvidenceIndex(text)
        self.nums = _numbers(text)

    def locate(self, leaf: Any) -> Evidence | None:
        if isinstance(leaf, bool) or leaf is None:
            return None
        if isinstance(leaf, int | float):
            for v, start, end in self.nums:
                if abs(v - float(leaf)) < 1e-9:
                    return Evidence(self.idx.text[start:end], start, end)
            return None
        word = str(leaf).strip()
        if not word:
            return None
        return self.idx.find_name(word) if len(word) <= 200 else self.idx.find(word)

    def ground(self, value: Any, quote: str, sub: dict[str, Any]) -> tuple[str, list[dict[str, Any]]]:
        leaves = list(_leaves(value, sub))
        if value is None or not leaves:
            return "missing", []
        q = self.idx.find(quote) if quote else None
        located: list[Evidence] = []
        quote_supports = False  # the verified quote states (part of) this value
        for leaf, needs_quote in leaves:
            if needs_quote:
                # booleans and enum labels cannot be located: only a verified quote supports them
                if q is None:
                    return "uncertain", []
                quote_supports = True
                continue
            ev = self.locate(leaf)
            if ev is None:
                return "uncertain", [{**q.as_dict(), "source": "quote"}] if q else []
            located.append(ev)
            if q is not None and q.start <= ev.start and ev.end <= q.end:
                quote_supports = True
            elif q is not None and isinstance(leaf, str) and leaf.lower() in q.quote.lower():
                quote_supports = True
        if q is not None and quote_supports:
            return "found", [{**q.as_dict(), "source": "quote"}]
        # the model's quote is missing or does not mention the value: show where the value is
        return "found", [{**self.idx.context(located[0].start, located[0].end).as_dict(), "source": "located"}]


def _leaves(value: Any, sub: dict[str, Any]) -> list[tuple[Any, bool]]:
    """(scalar, needs_quote) for every scalar in a value."""
    if value is None:
        return []
    if isinstance(value, list):
        items = sub.get("items", {}) if isinstance(sub, dict) else {}
        return [x for v in value for x in _leaves(v, items)]
    if isinstance(value, dict):
        props = sub.get("properties", {}) if isinstance(sub, dict) else {}
        return [x for k, v in value.items() for x in _leaves(v, props.get(k, {}))]
    needs_quote = isinstance(value, bool) or (isinstance(sub, dict) and "enum" in sub)
    return [(value, needs_quote)]


def ground_answer(text: str, schema: dict[str, Any], answer: dict[str, Any], *, truncated: bool) -> dict[str, Any]:
    g = Grounder(text)
    data: dict[str, Any] = {}
    fields: dict[str, Any] = {}
    for name, sub in schema["properties"].items():
        entry = answer.get(name) or {}
        value = entry.get("value")
        status, evidence = g.ground(value, str(entry.get("quote") or ""), sub)
        fields[name] = {"status": status, "value": value if status != "missing" else None, "evidence": evidence}
        data[name] = value if status == "found" else None
    Draft202012Validator(userschema.data_schema(schema)).validate(data)  # always holds; guards bugs
    # Strict check on the found values only: absent optional fields are fine, absent
    # required ones are not.
    present = {k: v for k, v in data.items() if v is not None}
    strict_errors = list(Draft202012Validator(userschema.strict(schema)).iter_errors(present))
    return {
        "data": data,
        "fields": fields,
        "missing": [k for k, f in fields.items() if f["status"] == "missing"],
        "uncertain": [k for k, f in fields.items() if f["status"] == "uncertain"],
        "schema_valid": not strict_errors,
        "truncated_input": truncated,
    }


class ModelStructured:
    """StructuredExtractor over any TextModel."""

    def __init__(self, model: TextModel, max_input_tokens: int, max_output_tokens: int) -> None:
        self.model = model
        self.budget = budget_chars(max_input_tokens)
        self.max_out = max_output_tokens

    def extract_structured(self, doc: Document, schema: dict[str, Any]) -> FeatureResult:
        bad = userschema.problems(schema)
        if bad:
            raise AIError("invalid_schema", "; ".join(bad))
        usage = Usage()
        text, cut = head(doc.text, self.budget)
        answer = ask_json(
            self.model,
            system=prompts.SYSTEM,
            prompt=prompts.structured_prompt(prompts.wrap(doc.title, text), userschema.describe(schema)),
            schema=userschema.answer_schema(schema),
            max_tokens=self.max_out,
            usage=usage,
        )
        out = ground_answer(doc.text, schema, answer, truncated=cut or doc.stored_text_cut)
        return FeatureResult(out, usage)
