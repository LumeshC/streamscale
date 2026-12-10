"""Chunking, evidence matching, keywords, the fake provider, config and run events."""

from __future__ import annotations

import itertools

import pytest

from streamscale_intelligence import contract
from streamscale_intelligence.config import Config
from streamscale_intelligence.db import Terminal
from streamscale_intelligence.features import keywords
from streamscale_intelligence.features.evidence import EvidenceIndex
from streamscale_intelligence.features.text import chunk_spans, head
from streamscale_intelligence.providers.fake import HeuristicFeatures

from .helpers import doc


def test_head_cuts_at_paragraph_or_sentence() -> None:
    text = "First sentence here. " * 10 + "\n\n" + "Second part. " * 10
    cut, was_cut = head(text, 230)
    assert was_cut and cut.endswith(".") and len(cut) <= 230
    assert head("short", 100) == ("short", False)


def test_chunk_spans_cover_text_with_overlap_and_word_boundaries() -> None:
    text = ("Alpha beta gamma delta. " * 30 + "\n\n") * 5
    spans = chunk_spans(text, 400, 50)
    assert spans[0][0] == 0 and spans[-1][1] == len(text)
    for (s1, e1), (s2, _) in itertools.pairwise(spans):
        assert s2 < e1  # overlap
        assert s2 == 0 or text[s2 - 1].isspace()  # starts at a word
        assert e1 - s1 <= 400
    with pytest.raises(ValueError):
        chunk_spans(text, 10, 10)


def test_evidence_matches_whitespace_and_case_variants_with_original_offsets() -> None:
    text = "The Analytical\n  Engine was designed by Charles Babbage."
    idx = EvidenceIndex(text)
    ev = idx.find("the analytical engine was")
    assert ev is not None and text[ev.start : ev.end] == ev.quote == "The Analytical\n  Engine was"
    assert idx.find("Analytical Engine was built") is None
    assert idx.find("ab") is None  # too short to be evidence
    assert idx.count("babbage") == 1


def test_keywords_are_deterministic_and_skip_stopwords() -> None:
    text = (
        "Stream processing handles events in real time. Stream processing systems use Kafka. "
        "Kafka partitions events. The dashboard shows stream processing metrics."
    )
    a = keywords.extract(text, "Stream processing with Kafka")
    assert a == keywords.extract(text, "Stream processing with Kafka")
    terms = [k["term"] for k in a]
    assert terms[0] == "stream processing" and "kafka" in terms
    assert not {"the", "in", "with"} & set(terms)
    assert a[0]["score"] == 1.0 and all(0 < float(str(k["score"])) <= 1 for k in a)
    assert keywords.extract("") == []


def test_fake_provider_outputs_pass_evidence_checks() -> None:
    d = doc("Grace Hopper joined Remington Rand Inc in March 1950. The UNIVAC cost $159,000. Price in stock today.")
    f = HeuristicFeatures()
    ents = f.extract_entities(d).output["entities"]
    by_type = {e["type"] for e in ents}
    assert {"date", "money"} <= by_type
    for e in ents:
        for ev in e["evidence"]:
            assert d.text[ev["start"] : ev["end"]] == ev["quote"]
    assert f.classify(d).output["label"] == "product"
    assert 20 <= len(f.summarize(d).output["summary"]) <= 400
    assert f.topics(d).output["topics"]


def test_config_validation() -> None:
    Config().check()
    for bad in (
        Config(provider="openai"),
        Config(max_attempts=0),
        Config(embed_dim=1024),
        Config(lease_s=100, request_timeout_s=120),
    ):
        with pytest.raises(ValueError):
            bad.check()


def test_run_event_validates_against_schema() -> None:
    t = Terminal(
        "0a1b2c3d-0000-4000-8000-000000000003",
        "0a1b2c3d-0000-4000-8000-000000000001",
        "0a1b2c3d-0000-4000-8000-000000000002",
        "summary",
        "failed",
        3,
        "ollama",
        "llama3.2:3b",
        10,
        2,
        "provider_timeout",
        "transient",
        "timed out",
    )
    key, value, headers = contract.run_event(Config().contract_dir, t)
    assert key == t.source_id and headers["message_type"] == "intelligence.run_failed"
    assert b'"provider_timeout"' in value
    ok = Terminal(
        t.run_id, t.job_id, t.source_id, "keywords", "succeeded", 1, "builtin", "keywords/v1", 0, 0, None, None, None
    )
    contract.run_event(Config().contract_dir, ok)
