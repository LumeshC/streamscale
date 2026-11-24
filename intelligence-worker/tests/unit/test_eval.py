"""The evaluation harness runs end to end (fake provider) and its scoring rules hold."""

from __future__ import annotations

from eval.run_eval import run, value_matches

from streamscale_intelligence.config import Config


def test_value_matching_rules() -> None:
    assert value_matches("the Harbor Bridge", "Harbor Bridge") and value_matches(48.0, 48)
    assert value_matches(True, True) and not value_matches(1, True) and not value_matches("x", 1)
    assert not value_matches("", "a") and not value_matches(None, "a")


def test_harness_runs_with_fake_provider() -> None:
    out = run(Config(provider="fake"))
    s = out["summary"]
    assert out["dataset"]["documents"] == 12 and s["semantic"]["queries"] == 24
    assert set(s["structured"]["outcomes"]) <= {
        "correct",
        "wrong",
        "uncertain",
        "missed",
        "abstained",
        "flagged",
        "invented",
    }
    assert s["structured"]["fields_absent"] > 0 and s["failures"] == []
    assert 0 <= s["semantic"]["mrr"] <= 1
