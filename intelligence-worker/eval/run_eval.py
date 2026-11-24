"""Evaluate the AI features against the labelled dataset with the configured provider.

Runs the same capability classes the worker runs (prompts, validation, repair, evidence
checks), without Kafka or PostgreSQL, and writes measured results as JSON.

    make ai-eval                      # local Ollama (AI_TEXT_MODEL, AI_EMBED_MODEL)
    python -m eval.run_eval --provider fake   # pipeline check, no model

Scoring (documented in docs/phase-9.md#evaluation):
- classification: exact label match.
- entities: a predicted entity matches a gold one when the lower-cased names are equal or one
  contains the other ("Harbor Bridge" ~ "the Harbor Bridge"); precision, recall, type accuracy.
- structured, per field: present in the text -> correct / wrong / uncertain / missed;
  absent -> abstained (correct) / flagged (proposed but kept out of `data`) / invented (in
  `data`). Strings match case-insensitively by equality or containment; numbers within 1e-6.
- summary: run success and length only (no automatic quality metric).
- semantic search: rank of the gold document for each paraphrased query (best chunk per
  document, cosine); recall@1, recall@3, MRR; best scores of unrelated queries.
"""

from __future__ import annotations

import argparse
import json
import math
import statistics
import time
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from streamscale_intelligence.config import Config
from streamscale_intelligence.errors import AIError
from streamscale_intelligence.features import prompts
from streamscale_intelligence.features.embeddings import EMBED_VERSION
from streamscale_intelligence.providers.base import Document
from streamscale_intelligence.toolkit import build_toolkit

from .dataset import DOCS, UNRELATED_QUERIES


def _norm(s: Any) -> str:
    return " ".join(str(s).lower().replace("the ", "").split())


def _str_match(a: Any, b: Any) -> bool:
    x, y = _norm(a), _norm(b)
    return bool(x) and bool(y) and (x == y or x in y or y in x)


def value_matches(pred: Any, gold: Any) -> bool:
    if isinstance(gold, bool) or isinstance(pred, bool):
        return pred is gold
    if isinstance(gold, int | float):
        try:
            return abs(float(pred) - float(gold)) < 1e-6
        except (TypeError, ValueError):
            return False
    return _str_match(pred, gold)


def cos(a: list[float], b: list[float]) -> float:
    na = math.sqrt(sum(x * x for x in a)) or 1.0
    nb = math.sqrt(sum(y * y for y in b)) or 1.0
    return sum(x * y for x, y in zip(a, b, strict=True)) / (na * nb)


def timed(fn: Any, *args: Any) -> tuple[Any, float, str | None]:
    t = time.perf_counter()
    try:
        return fn(*args), time.perf_counter() - t, None
    except AIError as exc:
        return None, time.perf_counter() - t, exc.code


def run(cfg: Config) -> dict[str, Any]:
    kit = build_toolkit(cfg)
    lat: dict[str, list[float]] = {k: [] for k in ("summary", "classification", "entities", "structured", "embeddings")}
    tokens = {"input": 0, "output": 0}
    failures: list[dict[str, str]] = []
    cls_rows, ent_rows, st_rows, sum_rows = [], [], [], []
    chunks: dict[str, list[list[float]]] = {}

    for d in DOCS:
        doc = Document(d["id"], d["title"], d["text"], "html", len(d["text"]))

        def account(feature: str, res: Any, secs: float, err: str | None, doc_id: str = d["id"]) -> None:
            lat[feature].append(secs)
            if err:
                failures.append({"doc": doc_id, "feature": feature, "code": err})
            elif res is not None:
                tokens["input"] += res.usage.input_tokens
                tokens["output"] += res.usage.output_tokens

        res, secs, err = timed(kit.classifier.classify, doc)
        account("classification", res, secs, err)
        cls_rows.append({"doc": d["id"], "gold": d["category"], "pred": res.output["label"] if res else None})

        res, secs, err = timed(kit.summarizer.summarize, doc)
        account("summary", res, secs, err)
        sum_rows.append(
            {"doc": d["id"], "ok": res is not None, "words": len(res.output["summary"].split()) if res else 0}
        )

        res, secs, err = timed(kit.entities.extract_entities, doc)
        account("entities", res, secs, err)
        pred = [(e["text"], e["type"]) for e in res.output["entities"]] if res else []
        gold = d["entities"]
        matched_pred = [p for p in pred if any(_str_match(p[0], g[0]) for g in gold)]
        matched_gold = [g for g in gold if any(_str_match(p[0], g[0]) for p in pred)]
        type_ok = sum(1 for p in matched_pred if any(_str_match(p[0], g[0]) and p[1] == g[1] for g in gold))
        ent_rows.append(
            {
                "doc": d["id"],
                "pred": len(pred),
                "gold": len(gold),
                "matched_pred": len(matched_pred),
                "matched_gold": len(matched_gold),
                "type_ok": type_ok,
                "dropped_unverified": res.output.get("dropped_unverified", 0) if res else 0,
                "false_positives": [p[0] for p in pred if p not in matched_pred],
                "missed": [g[0] for g in gold if g not in matched_gold],
            }
        )

        res, secs, err = timed(kit.structured.extract_structured, doc, d["schema"])
        account("structured", res, secs, err)
        if res:
            for name, gold_value in d["gold"].items():
                f = res.output["fields"][name]
                status, value = f["status"], f["value"]
                if gold_value is None:
                    outcome = {"missing": "abstained", "uncertain": "flagged", "found": "invented"}[status]
                elif status == "found":
                    outcome = "correct" if value_matches(value, gold_value) else "wrong"
                else:
                    outcome = {"uncertain": "uncertain", "missing": "missed"}[status]
                st_rows.append(
                    {
                        "doc": d["id"],
                        "field": name,
                        "gold": gold_value,
                        "status": status,
                        "value": value,
                        "outcome": outcome,
                        "model_proposed": value is not None,
                    }
                )

        res, secs, err = timed(kit.embeddings.embed_document, doc)
        account("embeddings", res, secs, err)
        chunks[d["id"]] = [c.vector for c in res.chunks] if res else []

    # ---- semantic search ----
    def ranking(q: str) -> list[tuple[str, float]]:
        qv = kit.embeddings.embed_query(q)
        scores = [(doc_id, max((cos(qv, v) for v in vs), default=-1.0)) for doc_id, vs in chunks.items()]
        return sorted(scores, key=lambda x: -x[1])

    sem_rows: list[dict[str, Any]] = []
    for d in DOCS:
        for q in d["queries"]:
            r = ranking(q)
            rank = next(i + 1 for i, (doc_id, _) in enumerate(r) if doc_id == d["id"])
            sem_rows.append(
                {
                    "query": q,
                    "gold": d["id"],
                    "rank": rank,
                    "gold_score": round(dict(r)[d["id"]], 4),
                    "top": r[0][0],
                    "top_score": round(r[0][1], 4),
                    "best_other": round(max(s for i, s in r if i != d["id"]), 4),
                }
            )
    unrelated: list[dict[str, Any]] = [
        {"query": q, "top": (r := ranking(q))[0][0], "top_score": round(r[0][1], 4)} for q in UNRELATED_QUERIES
    ]

    # ---- aggregate ----
    def pct(n: float, d: float) -> float | None:
        return round(100 * n / d, 1) if d else None

    outcomes: dict[str, int] = {}
    for row in st_rows:
        outcomes[row["outcome"]] = outcomes.get(row["outcome"], 0) + 1
    present = [r for r in st_rows if r["gold"] is not None]
    absent = [r for r in st_rows if r["gold"] is None]
    gold_top: list[float] = [float(r["gold_score"]) for r in sem_rows if r["rank"] == 1]
    unrel_top: list[float] = [float(r["top_score"]) for r in unrelated]
    threshold = None
    if gold_top and unrel_top and min(gold_top) > max(unrel_top):
        threshold = round((min(gold_top) + max(unrel_top)) / 2, 3)

    summary = {
        "classification": {
            "accuracy_pct": pct(sum(r["gold"] == r["pred"] for r in cls_rows), len(cls_rows)),
            "mistakes": [r for r in cls_rows if r["gold"] != r["pred"]],
        },
        "entities": {
            "precision_pct": pct(sum(r["matched_pred"] for r in ent_rows), sum(r["pred"] for r in ent_rows)),
            "recall_pct": pct(sum(r["matched_gold"] for r in ent_rows), sum(r["gold"] for r in ent_rows)),
            "type_accuracy_pct": pct(sum(r["type_ok"] for r in ent_rows), sum(r["matched_pred"] for r in ent_rows)),
            "dropped_unverified": sum(r["dropped_unverified"] for r in ent_rows),
        },
        "structured": {
            "fields_present": len(present),
            "fields_absent": len(absent),
            "outcomes": outcomes,
            "accuracy_on_present_pct": pct(outcomes.get("correct", 0), len(present)),
            "wrong_values_in_data_pct": pct(outcomes.get("wrong", 0), len(present)),
            "invented_in_data_pct": pct(outcomes.get("invented", 0), len(absent)),
            "model_proposed_for_absent_pct": pct(sum(r["model_proposed"] for r in absent), len(absent)),
        },
        "summary": {
            "success_pct": pct(sum(r["ok"] for r in sum_rows), len(sum_rows)),
            "mean_words": round(statistics.mean([r["words"] for r in sum_rows if r["ok"]] or [0]), 1),
        },
        "semantic": {
            "queries": len(sem_rows),
            "recall_at_1_pct": pct(sum(r["rank"] == 1 for r in sem_rows), len(sem_rows)),
            "recall_at_3_pct": pct(sum(r["rank"] <= 3 for r in sem_rows), len(sem_rows)),
            "mrr": round(statistics.mean(1 / r["rank"] for r in sem_rows), 3),
            "relevant_top_score_min": min(gold_top) if gold_top else None,
            "relevant_top_score_median": statistics.median(gold_top) if gold_top else None,
            "unrelated_top_score_max": max(unrel_top),
            "suggested_min_score": threshold,
        },
        "latency_s_median": {k: round(statistics.median(v), 2) for k, v in lat.items() if v},
        "tokens": tokens,
        "failures": failures,
    }
    return {
        "generated_at": datetime.now(UTC).isoformat().replace("+00:00", "Z"),
        "config": {
            "provider": cfg.provider,
            "text_model": kit.text_model,
            "embed_model": kit.embed_model,
            "embed_version": EMBED_VERSION,
            "prompt_versions": prompts.VERSIONS,
            "max_input_tokens": cfg.max_input_tokens,
            "max_output_tokens": cfg.max_output_tokens,
        },
        "dataset": {
            "documents": len(DOCS),
            "note": "synthetic documents written for this project; see eval/dataset.py",
        },
        "summary": summary,
        "details": {
            "classification": cls_rows,
            "entities": ent_rows,
            "structured": st_rows,
            "summaries": sum_rows,
            "semantic": sem_rows,
            "unrelated": unrelated,
        },
    }


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--provider", default=None)
    ap.add_argument("--out", default=None)
    args = ap.parse_args()
    cfg = Config.from_env()
    if args.provider:
        cfg = replace(cfg, provider=args.provider)
    result = run(cfg)
    s = result["summary"]
    print(json.dumps({"config": result["config"], "summary": s}, indent=2))
    if args.out:
        Path(args.out).write_text(json.dumps(result, indent=2) + "\n")


if __name__ == "__main__":
    main()
