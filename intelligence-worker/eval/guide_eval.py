"""Evaluation of the website guide (P1-4) on reports of 32 made-up websites with known faults.

    make guide-eval-record     # asks the local model; writes recording.json and the results
    make guide-eval            # replays the recording through the current code, no model needed
    make guide-eval-accept     # makes the results of the recording the new baseline

CI has no model. It replays the recorded replies (tests/unit/test_guide_eval.py) through today's prompts, checks and
scoring, and fails if
- a prompt, schema or question changed since the recording (the model has to be asked again), or
- a score is more than MAX_DROP points below baseline.json.

Scores, all in percent, higher is better (docs/p1-4-ai-quality.md):
- plan_made, suggestions_made, answers_made: the model's reply passed the guide's checks, at most one repair;
- plan_problems_named: of the problems that a plan has room for, how many it names;
- suggestions_on_topic: titles that share a word with the page's own title, heading or first words;
- suggestions_nothing_to_check: suggestions without a name or number that is not on the page;
- answers_right: questions the report answers, answered with the right finding or fact and the right value;
- answers_refused: questions the report cannot answer, refused;
- claims_in_report: first replies (before a repair) of plans without a claim outside the report.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import statistics
import sys
import time
from dataclasses import asdict, dataclass, replace
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from streamscale_intelligence.config import Config
from streamscale_intelligence.errors import AIError
from streamscale_intelligence.features import guide
from streamscale_intelligence.features.claims import Report
from streamscale_intelligence.providers.base import Generation, TextModel
from streamscale_intelligence.providers.ollama import OllamaTextModel

from .guide_questions import Question, problems, questions

DIR = Path(__file__).parent / "guide"
REPORTS, RECORDING, BASELINE = DIR / "reports.json", DIR / "recording.json", DIR / "baseline.json"
MAX_DROP = 5.0  # points


class Stale(Exception):
    """The recording does not fit the current prompts."""


@dataclass(frozen=True)
class Case:
    id: str
    kind: str
    input: dict[str, Any]
    question: Question | None = None


def cases(reports: list[dict[str, Any]]) -> list[Case]:
    out = []
    for n, r in enumerate(reports):
        answer = r["input"]
        plan = {k: v for k, v in answer.items() if k != "facts"} | {"kind": "plan"}
        if plan.get("findings"):
            out.append(Case(f"{r['host']}/plan", "plan", plan))
        if r["pages"]:
            pages = {k: v for k, v in plan.items() if k != "findings"} | {"kind": "suggestions", "pages": r["pages"]}
            out.append(Case(f"{r['host']}/suggestions", "suggestions", pages))
        answer = answer | {"findings": answer.get("findings") or []}
        out += [Case(f"{r['host']}/answer/{i}", "answer", answer, q) for i, q in enumerate(questions(answer, n), 1)]
    return out


def fingerprint(system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> str:
    raw = json.dumps([system, prompt, schema, max_tokens], sort_keys=True, ensure_ascii=False)
    return hashlib.sha256(raw.encode()).hexdigest()[:16]


class Recorder:
    """Asks the model and keeps its raw replies."""

    def __init__(self, model: TextModel) -> None:
        self.model, self.provider = model.model, model.provider
        self._inner = model
        self.replies: list[dict[str, Any]] = []

    def generate(self, *, system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> Generation:
        started = time.perf_counter()
        g = self._inner.generate(system=system, prompt=prompt, schema=schema, max_tokens=max_tokens)
        self.replies.append(
            {"asked": fingerprint(system, prompt, schema, max_tokens)}
            | asdict(g)
            | {"seconds": round(time.perf_counter() - started, 2)}
        )
        return g


class Player:
    """Answers with the recorded replies, if they were given to the same prompts."""

    provider = "recording"

    def __init__(self, model: str, replies: list[dict[str, Any]]) -> None:
        self.model = model
        self._replies = list(replies)

    def generate(self, *, system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> Generation:
        asked = fingerprint(system, prompt, schema, max_tokens)
        if not self._replies or self._replies[0]["asked"] != asked:
            raise Stale("the prompt is not the recorded one")
        r = self._replies.pop(0)
        return Generation(r["text"], r["input_tokens"], r["output_tokens"], r["truncated"])


def _first_reply_claims(plan: Case, replies: list[dict[str, Any]]) -> list[str] | None:
    """Claims outside the report in the model's first reply; None if it made no text to judge. Answers need no such
    score: they are told in StreamScale's words."""
    try:
        texts = [str(s["why"]) for s in json.loads(replies[0]["text"])["steps"]]
    except (IndexError, ValueError, KeyError, TypeError):
        return None
    report = Report(guide.shown(plan.input, False))
    return [c for t in texts for c in report.outside(t)]


def _words(text: str) -> set[str]:
    return {w.lower() for w in re.findall(r"[^\W\d_]{4,}", text)}


def score(case: Case, output: dict[str, Any] | None, code: str | None, replies: list[dict[str, Any]]) -> dict[str, Any]:
    row: dict[str, Any] = {
        "case": case.id,
        "kind": case.kind,
        "made": output is not None,
        "error": code,
        "calls": len(replies),
    }
    if case.kind == "plan":
        row["claims"] = _first_reply_claims(case, replies)
        have = [f["id"] for f in case.input["findings"] if f["severity"] == "problem"]
        named = [s["check"] for s in output["steps"]] if output else []
        row |= {"problems": min(len(have), guide.MAX_STEPS), "named": len(set(have) & set(named)), "steps": named}
    elif case.kind == "suggestions":
        on_topic = clean = 0
        for p in output["pages"] if output else []:
            src = next(x for x in case.input["pages"] if x["page"] == p["page"])
            known = _words(" ".join(str(src.get(k) or "") for k in ("title", "heading", "lead")))
            on_topic += bool(known & _words(p["title"]))
            clean += not p["check_words"]
        row |= {"pages": len(case.input["pages"]), "on_topic": on_topic, "clean": clean}
    else:
        assert case.question is not None
        wrong = problems(case.question, output) if output else ["no answer was made"]
        row |= {
            "question": case.question.text,
            "answerable": case.question.answerable,
            "right": not wrong,
            "wrong": wrong,
            "answer": output["answer"] if output else None,
        }
    return row


def _pct(n: float, d: float) -> float:
    return round(100 * n / d, 1) if d else 100.0


def summarize(rows: list[dict[str, Any]]) -> dict[str, float]:
    of = {k: [r for r in rows if r["kind"] == k] for k in guide.KINDS}
    told = [r for r in of["answer"] if r["answerable"]]
    untold = [r for r in of["answer"] if not r["answerable"]]
    judged = [r for r in rows if r.get("claims") is not None]
    pages = sum(r["pages"] for r in of["suggestions"])
    return {
        "plan_made": _pct(sum(r["made"] for r in of["plan"]), len(of["plan"])),
        "plan_problems_named": _pct(sum(r["named"] for r in of["plan"]), sum(r["problems"] for r in of["plan"])),
        "suggestions_made": _pct(sum(r["made"] for r in of["suggestions"]), len(of["suggestions"])),
        "suggestions_on_topic": _pct(sum(r["on_topic"] for r in of["suggestions"]), pages),
        "suggestions_nothing_to_check": _pct(sum(r["clean"] for r in of["suggestions"]), pages),
        "answers_made": _pct(sum(r["made"] for r in of["answer"]), len(of["answer"])),
        "answers_right": _pct(sum(r["right"] for r in told), len(told)),
        "answers_refused": _pct(sum(r["right"] for r in untold), len(untold)),
        "claims_in_report": _pct(sum(not r["claims"] for r in judged), len(judged)),
    }


def _load(path: Path) -> Any:
    return json.loads(path.read_text())


def _write(path: Path, data: Any) -> None:
    path.write_text(json.dumps(data, indent=1, ensure_ascii=False) + "\n")


def _run(case: Case, model: TextModel, max_tokens: int) -> tuple[dict[str, Any] | None, str | None]:
    question = case.question.text if case.question else None
    try:
        return guide.Guide(model, max_tokens).run(case.kind, case.input, question).output, None
    except AIError as exc:
        if exc.retryable or exc.code == "model_not_found":
            raise  # the model server failed, not the model
        return None, exc.code


def record(cfg: Config, only: str = "") -> dict[str, Any]:
    num_ctx = cfg.max_input_tokens + cfg.max_output_tokens + 1024  # as toolkit.py
    model = OllamaTextModel(cfg.ollama_url, cfg.text_model, cfg.request_timeout_s, num_ctx)
    todo = [c for c in cases(_load(REPORTS)) if only in c.id]
    replies: dict[str, list[dict[str, Any]]] = {}
    for n, c in enumerate(todo, 1):
        rec = Recorder(model)
        _, code = _run(c, rec, cfg.max_output_tokens)
        replies[c.id] = rec.replies
        print(
            f"{n}/{len(todo)} {c.id} {code or 'ok'} {sum(r['seconds'] for r in rec.replies):.1f} s",
            file=sys.stderr,
            flush=True,
        )
    return {
        "recorded_at": datetime.now(UTC).isoformat(timespec="seconds").replace("+00:00", "Z"),
        "model": cfg.text_model,
        "guide_version": guide.VERSION,
        "max_output_tokens": cfg.max_output_tokens,
        "replies": replies,
    }


def evaluate(recording: dict[str, Any], reports: list[dict[str, Any]]) -> dict[str, Any]:
    """Replays a recording through the current code. Raises Stale if it does not fit."""
    rows, stale = [], []
    for c in cases(reports):
        replies = recording["replies"].get(c.id, [])
        try:
            output, code = _run(c, Player(recording["model"], replies), recording["max_output_tokens"])
        except Stale:
            stale.append(c.id)
            continue
        rows.append(score(c, output, code, replies))
    if stale:
        raise Stale(f"{len(stale)} prompts changed since the recording, e.g. {stale[0]}: run make guide-eval-record")
    seconds = [sum(r["seconds"] for r in x) for x in recording["replies"].values()]
    return {
        "recorded_at": recording["recorded_at"],
        "model": recording["model"],
        "guide_version": recording["guide_version"],
        "websites": len(reports),
        "cases": {k: sum(r["kind"] == k for r in rows) for k in guide.KINDS},
        "scores": summarize(rows),
        "repaired": sum(r["calls"] > 1 for r in rows if r["kind"] != "answer"),  # answers take two calls
        "seconds_median": round(statistics.median(seconds), 1),
        "seconds_max": round(max(seconds), 1),
        "details": rows,
    }


def drops(scores: dict[str, float], baseline: dict[str, float]) -> list[str]:
    """The scores that fell more than MAX_DROP points, or are gone."""
    return [
        f"{k}: {scores.get(k)} %, baseline {was} %"
        for k, was in baseline.items()
        if k not in scores or was - scores[k] > MAX_DROP
    ]


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("command", choices=["record", "check", "accept"])
    ap.add_argument("--only", default="", help="record: only cases whose id contains this; nothing is saved")
    ap.add_argument("--out", help="write the results as JSON")
    args = ap.parse_args()
    if args.command == "record":
        rec = record(replace(Config.from_env(), provider="ollama"), args.only)
        if args.only:
            print(json.dumps(rec, indent=1, ensure_ascii=False))
            return
        _write(RECORDING, rec)
    result = evaluate(_load(RECORDING), _load(REPORTS))
    print(json.dumps({k: v for k, v in result.items() if k != "details"}, indent=1))
    for r in result["details"]:
        faults = [*(r.get("wrong") or []), *(r.get("claims") or []), *([r["error"]] if r["error"] else [])]
        if faults:
            print(f"- {r['case']}: {r.get('question') or ''} -> {r.get('answer') or ''} [{'; '.join(faults)}]")
    if args.out:
        _write(Path(args.out), result)
    if args.command == "accept":
        _write(BASELINE, {"model": result["model"], "recorded_at": result["recorded_at"], "scores": result["scores"]})
    elif BASELINE.exists() and (bad := drops(result["scores"], _load(BASELINE)["scores"])):
        sys.exit("worse than the baseline: " + "; ".join(bad))


if __name__ == "__main__":
    main()
