"""Schema-constrained extraction: schema checks, grounding (found / uncertain / missing),
invalid model output, and the fake provider on the baking fixture."""

from __future__ import annotations

import re
from pathlib import Path
from typing import Any

import pytest

from streamscale_intelligence.errors import AIError
from streamscale_intelligence.features import userschema
from streamscale_intelligence.features.structured import ModelStructured, ground_answer
from streamscale_intelligence.providers.fake import HeuristicStructured

from .helpers import ScriptedModel, doc

FIXTURES = Path(__file__).resolve().parents[3] / "testdata" / "extraction"

TEXT = (
    "Simple Country Bread\nAuthor: Grace Baker\nServings: 8\nOven temperature: 230 °C\nVegan: yes\n"
    "This loaf needs only flour, water, salt and yeast. Bake it for forty minutes.\n"
    "Price: 1,250.50 EUR\nIngredients: 500 g bread flour, 350 ml water, 10 g salt, 5 g dried yeast."
)

SCHEMA: dict[str, Any] = {
    "type": "object",
    "properties": {
        "author": {"type": "string", "description": "who wrote the recipe"},
        "servings": {"type": "integer"},
        "oven_temperature": {"type": "number"},
        "vegan": {"type": "boolean"},
        "difficulty": {"type": "string", "enum": ["easy", "medium", "hard"]},
        "price": {"type": "number"},
        "ingredients": {"type": "array", "items": {"type": "string"}},
        "cuisine": {"type": "string"},
    },
    "required": ["author", "servings"],
}


def answer(**fields: tuple[Any, str]) -> dict[str, Any]:
    out = {name: {"value": None, "quote": ""} for name in SCHEMA["properties"]}
    out.update({k: {"value": v, "quote": q} for k, (v, q) in fields.items()})
    return out


def test_schema_subset_rules() -> None:
    assert userschema.problems(SCHEMA) == []
    for bad in (
        {"type": "array", "items": {"type": "string"}},  # root must be an object
        {"type": "object", "properties": {"a": {"$ref": "#/x"}}},
        {"type": "object", "properties": {"a": {"type": "date"}}},
        {"type": "object", "properties": {"bad name": {"type": "string"}}},
        {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["b"]},
        {"type": "object", "properties": {"a": {"type": "object", "properties": {}}}},
    ):
        assert userschema.problems(bad), bad
    deep: dict[str, Any] = {"type": "string"}
    for _ in range(6):
        deep = {"type": "object", "properties": {"x": deep}}
    assert userschema.problems(deep)


def test_grounding_found_uncertain_and_missing() -> None:
    out = ground_answer(
        TEXT,
        SCHEMA,
        answer(
            author=("Grace Baker", "Author: Grace Baker"),
            servings=(8, ""),  # a number found in the text by value, no quote needed
            oven_temperature=(230, "Oven temperature: 230 °C"),
            vegan=(True, "Vegan: yes"),  # booleans need a verified quote
            difficulty=("easy", "it is an easy loaf"),  # quote not in the text -> uncertain
            price=(1250.5, ""),  # "1,250.50" in the text
            ingredients=(["bread flour", "water", "salt"], ""),
            cuisine=(None, ""),
        ),
        truncated=False,
    )
    f = out["fields"]
    assert {k: v["status"] for k, v in f.items()} == {
        "author": "found",
        "servings": "found",
        "oven_temperature": "found",
        "vegan": "found",
        "difficulty": "uncertain",
        "price": "found",
        "ingredients": "found",
        "cuisine": "missing",
    }
    assert out["data"]["difficulty"] is None and f["difficulty"]["value"] == "easy"  # proposal kept aside
    assert out["data"]["author"] == "Grace Baker" and out["data"]["price"] == 1250.5
    assert out["missing"] == ["cuisine"] and out["uncertain"] == ["difficulty"]
    assert out["schema_valid"] is True  # required fields found
    for name in ("author", "servings", "price", "ingredients"):
        ev = f[name]["evidence"][0]
        assert TEXT[ev["start"] : ev["end"]] == ev["quote"]
    assert f["author"]["evidence"][0]["source"] == "quote"
    assert f["servings"]["evidence"][0]["source"] == "located"


def test_quote_that_does_not_mention_the_value_is_replaced_by_located_evidence() -> None:
    out = ground_answer(TEXT, SCHEMA, answer(author=("Grace Baker", "Bake it for forty minutes.")), truncated=False)
    f = out["fields"]["author"]
    assert f["status"] == "found" and f["evidence"][0]["source"] == "located"
    assert "Grace Baker" in f["evidence"][0]["quote"]


def test_invented_values_are_never_in_data() -> None:
    out = ground_answer(
        TEXT,
        SCHEMA,
        answer(
            author=("Paul Hollywood", "Author: Grace Baker"),  # quote real, value not in the text
            servings=(12, "Servings: 8"),  # wrong number with a real quote
            vegan=(False, ""),  # boolean without a verifiable quote
            ingredients=(["flour", "butter"], ""),  # one invented element
        ),
        truncated=False,
    )
    for name in ("author", "servings", "vegan", "ingredients"):
        assert out["fields"][name]["status"] == "uncertain", name
        assert out["data"][name] is None
    assert out["schema_valid"] is False  # required author and servings are not found


def test_model_output_with_wrong_types_is_repaired_once_then_fails() -> None:
    good = answer(author=("Grace Baker", "Author: Grace Baker"), servings=(8, "Servings: 8"))
    bad = answer(author=("Grace Baker", ""), servings=("eight", ""))  # string for an integer
    m = ScriptedModel(bad, good)
    r = ModelStructured(m, 6000, 512).extract_structured(doc(TEXT), SCHEMA)
    assert r.output["data"]["servings"] == 8 and r.usage.calls == 2
    assert "servings" in m.prompts[1].split("previous reply")[1]

    with pytest.raises(AIError) as ei:
        ModelStructured(ScriptedModel(bad, bad), 6000, 512).extract_structured(doc(TEXT), SCHEMA)
    assert ei.value.code == "invalid_model_output"


def test_prompt_lists_fields_and_never_guess_instruction() -> None:
    m = ScriptedModel(answer())
    ModelStructured(m, 6000, 512).extract_structured(doc(TEXT), SCHEMA)
    p = m.prompts[0]
    assert "- author (string): who wrote the recipe" in p and "(one of: easy, medium, hard)" in p
    assert "Never" in p and "null" in p


def test_invalid_schema_fails_permanently_without_model_call() -> None:
    with pytest.raises(AIError) as ei:
        ModelStructured(ScriptedModel(), 6000, 512).extract_structured(doc(TEXT), {"type": "array"})
    assert ei.value.code == "invalid_schema" and not ei.value.retryable


def test_fake_structured_on_the_baking_fixture() -> None:
    html = (FIXTURES / "topic-baking.html").read_text()
    text = re.sub(r"\s*\n\s*", "\n", re.sub(r"<[^>]+>", "\n", html)).strip()
    out = HeuristicStructured().extract_structured(doc(text), SCHEMA).output
    assert out["data"]["author"] == "Grace Baker" and out["data"]["servings"] == 8
    assert out["data"]["oven_temperature"] == 230.0 and out["data"]["vegan"] is True
    assert out["fields"]["cuisine"]["status"] == "missing"
    assert "500 g bread flour" in out["data"]["ingredients"]


def test_numbers_written_as_words_are_grounded() -> None:
    text = "Applications are processed within ten working days. Bake for forty minutes. Costs 3 dollars."
    schema = {
        "type": "object",
        "properties": {"days": {"type": "integer"}, "minutes": {"type": "integer"}, "nine": {"type": "integer"}},
    }
    out = ground_answer(
        text,
        schema,
        {"days": {"value": 10, "quote": ""}, "minutes": {"value": 40, "quote": ""}, "nine": {"value": 9, "quote": ""}},
        truncated=False,
    )
    f = out["fields"]
    assert f["days"]["status"] == "found" and "ten working days" in f["days"]["evidence"][0]["quote"]
    assert f["minutes"]["status"] == "found"
    assert f["nine"]["status"] == "uncertain"  # "nine" is not in the text
