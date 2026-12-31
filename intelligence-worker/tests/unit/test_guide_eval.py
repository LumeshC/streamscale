"""The AI quality gate (P1-4): the recorded replies of the model, judged by today's code, must score no more than
5 points below the committed baseline. A changed prompt makes the recording stale and fails too."""

from __future__ import annotations

import copy
import json
from typing import Any

import pytest
from eval.guide_eval import BASELINE, RECORDING, REPORTS, Player, Recorder, Stale, cases, drops, evaluate
from eval.guide_questions import ABOUT, Question, problems, questions
from eval.search_eval import choose, effect, passages

from streamscale_intelligence.features.embeddings import MIN_SCORES
from streamscale_intelligence.features.guide import Guide

from .helpers import ScriptedModel

REPORT_LIST: list[dict[str, Any]] = json.loads(REPORTS.read_text())


def test_quality_has_not_dropped() -> None:
    result = evaluate(json.loads(RECORDING.read_text()), REPORT_LIST)
    assert drops(result["scores"], json.loads(BASELINE.read_text())["scores"]) == []


def test_there_are_enough_reports_and_questions() -> None:
    all_cases = cases(REPORT_LIST)
    assert len(REPORT_LIST) >= 30 and len({c.id for c in all_cases}) == len(all_cases)
    asked = [c.question for c in all_cases if c.question]
    assert sum(q.answerable for q in asked) >= 100 and sum(not q.answerable for q in asked) >= 50
    # Every kind of finding that is asked about occurs in a report, or its question would never be used.
    assert set(ABOUT) <= {f["id"] for r in REPORT_LIST for f in r["input"].get("findings") or []}


def test_a_drop_of_more_than_five_points_fails() -> None:
    assert drops({"a": 85.0, "b": 100.0}, {"a": 90.0, "b": 80.0}) == []
    assert drops({"a": 84.9}, {"a": 90.0, "b": 80.0}) == ["a: 84.9 %, baseline 90.0 %", "b: None %, baseline 80.0 %"]


def test_a_worse_recording_scores_lower_and_a_changed_prompt_is_stale() -> None:
    recording = json.loads(RECORDING.read_text())
    good = evaluate(recording, REPORT_LIST)["scores"]
    worse = copy.deepcopy(recording)
    for case, replies in worse["replies"].items():
        if "/answer/" in case:
            replies[1]["text"] = '{"same_subject": false}'
    scores = evaluate(worse, REPORT_LIST)["scores"]
    assert scores["answers_right"] == 0 and scores["answers_refused"] == 100
    assert any(d.startswith("answers_right") for d in drops(scores, good))
    changed = copy.deepcopy(REPORT_LIST)
    changed[0]["input"]["website"]["name"] = "Another name"
    with pytest.raises(Stale, match="guide-eval-record"):
        evaluate(recording, changed)


def test_recorded_replies_are_played_back() -> None:
    case = next(c for c in cases(REPORT_LIST) if c.kind == "answer")
    rec = Recorder(ScriptedModel({"about": "pages_read"}, {"same_subject": True}))
    first = Guide(rec, 512).run("answer", case.input, "Why?").output
    assert Guide(Player("m", rec.replies), 512).run("answer", case.input, "Why?").output == first
    with pytest.raises(Stale):
        Guide(Player("m", rec.replies), 512).run("answer", case.input, "Why not?")


def _out(answer: str, *refs: str, answerable: bool = True) -> dict[str, Any]:
    return {"answerable": answerable, "answer": answer, "based_on": [{"id": r} for r in refs]}


def test_answers_are_judged_by_what_is_known() -> None:
    q = Question("How many?", True, ("broken_page",), (r"\b2\b",), (r"^no\b",))
    assert problems(q, _out("There are 2 pages.", "broken_page", "speed")) == []
    assert len(problems(q, _out("There are 3 pages.", "speed"))) == 2
    assert problems(q, _out("No, 2.", "broken_page")) and problems(q, _out("", answerable=False))
    no = Question("How many visitors?", False)
    assert problems(no, _out("", answerable=False)) == [] and problems(no, _out("Many.", "speed"))


def test_expected_values_come_from_the_report() -> None:
    data = copy.deepcopy(REPORT_LIST[0]["input"]) | {"findings": []}
    data["report"]["pages_read"] = 7
    q = next(q for n in range(9) for q in questions(data, n) if q.text.startswith("How many pages did"))
    assert problems(q, _out("I read seven pages.", "report")) == []
    assert problems(q, _out("I read 17 pages.", "report"))


def test_search_cut_off_rule() -> None:
    scores = [0.5 + i / 100 for i in range(40)]
    assert choose(scores, 100) == 0.5 and choose(scores, 90) == 0.54
    got = effect(0.6, [{"score": 0.7, "others": [0.65, 0.5]}, {"score": 0.55, "others": []}], [{"others": [0.59, 0.4]}])
    assert got == {
        "right_passage_kept_pct": 50.0,
        "unrelated_queries_without_results_pct": 100.0,
        "wrong_results_removed_pct": 75.0,
    }
    texts, queries = passages()
    assert len({t[0] for t in texts}) == len(texts) and {s for _, s in queries} <= {t[1] for t in texts}


def test_search_cut_off_in_use_is_the_measured_one() -> None:
    path = REPORTS.parents[3] / "docs/benchmarks/p1-4-search-eval.json"
    measured = json.loads(path.read_text())
    assert MIN_SCORES == {measured["embed_model"]: measured["min_score"]}
