"""Summary, entities, classification and topics over a scripted model: output validation,
the single repair request, invalid output, evidence verification and long inputs."""

from __future__ import annotations

import pytest

from streamscale_intelligence.errors import AIError, Usage
from streamscale_intelligence.features.model_features import ModelFeatures, verify_entities
from streamscale_intelligence.providers.base import Generation

from .helpers import ScriptedModel, doc

TEXT = (
    "Ada Lovelace met Charles Babbage in London in June 1833. Babbage showed her the Difference Engine.\n\n"
    "The Analytical Engine was never completed. The British government spent £17,000 on the project."
)


def features(model: ScriptedModel, max_in: int = 6000) -> ModelFeatures:
    return ModelFeatures(model, max_input_tokens=max_in, max_output_tokens=512)


def test_summary_valid_output_one_call() -> None:
    m = ScriptedModel({"summary": "Ada Lovelace met Charles Babbage, who showed her his engines."})
    r = features(m).summarize(doc(TEXT))
    assert r.output["summary"].startswith("Ada Lovelace")
    assert r.output["parts"] == 1 and r.output["truncated_input"] is False
    assert r.usage == Usage(1, 100, 20)
    assert "<document>" in m.prompts[0] and "untrusted" not in m.prompts[0]  # the warning is in the system prompt


def test_summary_invalid_then_repaired() -> None:
    m = ScriptedModel("not json at all", {"summary": "A valid summary of the document text."})
    r = features(m).summarize(doc(TEXT))
    assert r.output["summary"] == "A valid summary of the document text."
    assert r.usage.calls == 2
    assert "previous reply was not valid" in m.prompts[1] and "not valid JSON" in m.prompts[1]


def test_summary_invalid_twice_fails_permanently_with_usage() -> None:
    m = ScriptedModel({"summary": "too short"}, {"wrong_key": 1})
    with pytest.raises(AIError) as ei:
        features(m).summarize(doc(TEXT))
    assert ei.value.code == "invalid_model_output" and not ei.value.retryable
    assert ei.value.usage.calls == 2 and ei.value.usage.input_tokens == 200


def test_output_cut_off_twice_is_output_truncated() -> None:
    cut = Generation('{"summary": "The doc', 100, 512, truncated=True)
    m = ScriptedModel(cut, cut)
    with pytest.raises(AIError) as ei:
        features(m).summarize(doc(TEXT))
    assert ei.value.code == "output_truncated"
    assert "cut off" in m.prompts[1]


def test_provider_failure_keeps_usage_of_earlier_calls() -> None:
    m = ScriptedModel("{}", AIError("provider_timeout", "timed out"))
    with pytest.raises(AIError) as ei:
        features(m).summarize(doc(TEXT))
    assert ei.value.code == "provider_timeout" and ei.value.retryable
    assert ei.value.usage.calls == 1


def test_long_document_is_summarized_in_parts_then_merged() -> None:
    long_text = ("Paragraph about engines. " * 40 + "\n\n") * 12  # ~12 KB
    m = ScriptedModel(*([{"summary": "Part summary about engines and more."}] * 7))
    r = features(m, max_in=500).summarize(doc(long_text))  # budget 1500 chars -> many parts, capped at 6
    assert r.output["parts"] == 6
    assert r.output["truncated_input"] is True  # more text than 6 parts cover
    assert r.usage.calls == 7  # 6 parts + 1 merge
    assert "consecutive parts" in m.prompts[-1]


def test_stored_text_cut_is_reported() -> None:
    m = ScriptedModel({"summary": "A valid summary of the document text."})
    r = features(m).summarize(doc(TEXT, text_length=len(TEXT) * 10))
    assert r.output["truncated_input"] is True


def test_entities_keep_only_verified_quotes_with_offsets() -> None:
    m = ScriptedModel(
        {
            "entities": [
                {"text": "Ada Lovelace", "type": "person", "quote": "Ada  Lovelace met charles babbage"},
                {"text": "Charles Babbage", "type": "person", "quote": "met Charles Babbage in London"},
                {"text": "Isaac Newton", "type": "person", "quote": "Isaac Newton was there"},  # not in text
                {"text": "Paris", "type": "location", "quote": "Babbage showed her"},  # quote lacks entity
                {"text": "London", "type": "location", "quote": "in London in June 1833"},
                {"text": "London", "type": "location", "quote": "in London in June 1833"},  # duplicate
            ]
        }
    )
    out = features(m).extract_entities(doc(TEXT)).output
    names = [e["text"] for e in out["entities"]]
    assert names == ["Ada Lovelace", "Charles Babbage", "London"]  # by mentions, then name
    assert out["dropped_unverified"] == 2
    ada = next(e for e in out["entities"] if e["text"] == "Ada Lovelace")
    ev = ada["evidence"][0]
    assert TEXT[ev["start"] : ev["end"]] == ev["quote"] == "Ada Lovelace met Charles Babbage"
    assert ev["source"] == "quote"
    babbage = next(e for e in out["entities"] if e["text"] == "Charles Babbage")
    assert babbage["mentions"] == 1
    london = next(e for e in out["entities"] if e["text"] == "London")
    assert len(london["evidence"]) == 1


def test_verify_entities_counts_mentions_case_insensitively() -> None:
    out = verify_entities(
        "Babbage and BABBAGE and babbage.",
        [{"text": "Babbage", "type": "person", "quote": "Babbage and"}],
        truncated=False,
    )
    assert out["entities"][0]["mentions"] == 3


def test_entity_without_usable_quote_gets_located_evidence() -> None:
    # Small models often leave the quote empty or copy an unrelated sentence. The entity is in
    # the text, so the worker takes the sentence around it as evidence.
    out = verify_entities(
        TEXT,
        [
            {"text": "Charles Babbage", "type": "person", "quote": ""},
            {"text": "London", "type": "location", "quote": "The Analytical Engine was never completed."},
        ],
        truncated=False,
    )
    ev = {e["text"]: e["evidence"][0] for e in out["entities"]}
    assert ev["Charles Babbage"]["source"] == "located" and ev["London"]["source"] == "located"
    for e in ev.values():
        assert TEXT[e["start"] : e["end"]] == e["quote"]
    assert ev["London"]["quote"] == "Ada Lovelace met Charles Babbage in London in June 1833."
    assert out["dropped_unverified"] == 0


def test_implausible_and_partial_word_entities_are_dropped() -> None:
    out = verify_entities(
        "This domain is for use in examples. Adams wrote it. The UN met. 5 June 2024 and $5.",
        [
            {"text": "in", "type": "product", "quote": "for use in examples"},  # not a name
            {"text": "examples", "type": "other", "quote": "use in examples"},  # lower case word
            {"text": "Ada", "type": "person", "quote": "Adams wrote it"},  # only inside "Adams"
            {"text": "UN", "type": "organization", "quote": "The UN met"},  # short, whole word
            {"text": "5 June 2024", "type": "date", "quote": "5 June 2024"},
            {"text": "This", "type": "location", "quote": "This domain is"},  # capitalized stopword
        ],
        truncated=False,
    )
    assert [e["text"] for e in out["entities"]] == ["5 June 2024", "UN"]
    assert out["dropped_implausible"] == 3 and out["dropped_unverified"] == 1


def test_located_evidence_starts_and_ends_on_word_boundaries() -> None:
    text = "x" * 50 + " " + "word " * 60 + "Babbage spoke " + "more " * 60
    ev = verify_entities(text, [{"text": "Babbage", "type": "person", "quote": ""}], truncated=False)["entities"][0][
        "evidence"
    ][0]
    assert text[ev["start"] - 1].isspace() and ev["quote"].split()[0] == "word"
    assert ev["end"] == len(text) or text[ev["end"]].isspace()


def test_classification_enum_enforced_with_repair() -> None:
    m = ScriptedModel({"label": "history", "confidence": "high"}, {"label": "reference", "confidence": "medium"})
    out = features(m).classify(doc(TEXT)).output
    assert out == {"label": "reference", "confidence": "medium", "taxonomy": "taxonomy/v1", "truncated_input": False}
    assert "history" not in str(out)


def test_topics_normalized_and_deduplicated() -> None:
    m = ScriptedModel({"topics": ["Computing  History", "computing history", "Charles Babbage", "engines"]})
    out = features(m).topics(doc(TEXT)).output
    assert out["topics"] == ["computing history", "charles babbage", "engines"]


def test_topics_too_long_is_repaired() -> None:
    m = ScriptedModel({"topics": ["x" * 200]}, {"topics": ["history"]})
    assert features(m).topics(doc(TEXT)).output["topics"] == ["history"]
