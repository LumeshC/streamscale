"""The cut-off of search by meaning (P1-4): below which similarity a passage is no answer.

    make search-eval           # asks the local embedding model; writes docs/benchmarks/p1-4-search-eval.json

Passages: the pages of the 32 made-up websites and the 12 documents of Phase 9. Queries: paraphrases whose best
passage is known, and queries about something none of them is about. The cut-off is chosen on every other query
and then judged on the rest, so the reported effect is not measured on the queries that chose it.

Rule: the highest cut-off that keeps the right passage for at least KEEP percent of the queries that have one.
Losing a right result costs more than showing a weak one, which stays ranked last."""

from __future__ import annotations

import argparse
import json
import statistics
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from streamscale_intelligence.config import Config
from streamscale_intelligence.features.embeddings import EMBED_VERSION, MIN_SCORES
from streamscale_intelligence.providers.base import Document
from streamscale_intelligence.toolkit import build_toolkit

from .dataset import DOCS, UNRELATED_QUERIES
from .run_eval import cos

SITES = Path(__file__).parents[2] / "analytics-api/e2e/testdata/fixture-server/guide_sites.json"
KEEP = 97.0  # percent of the right passages

UNRELATED = [
    *UNRELATED_QUERIES,
    "how do volcanoes on Jupiter's moons form",
    "rules for offside in football",
    "best strategy for chess openings",
    "how to file a tax return online",
    "symptoms of a vitamin D deficiency",
    "when was the Roman empire divided",
    "configure a wireless router at home",
    "train timetable from Vienna to Prague",
    "how are microchips manufactured",
    "learn to speak Portuguese",
    "causes of the first world war",
    "how to change a car battery",
    "deep sea fish that glow",
    "mortgage interest rates next year",
    "recipe for Thai green curry",
    "names of the moons of Saturn",
    "how does a nuclear reactor work",
    "tips for a job interview",
    "origin of the marathon race",
    "how to knit a scarf",
    "stock market crash of 1929",
    "population of South America",
    "how do airplanes stay in the air",
    "make a podcast with a cheap microphone",
    "endangered species of the rain forest",
    "what is quantum entanglement",
    "removing stains from a carpet",
    "requirements for a visa to Australia",
    "life cycle of a butterfly",
    "how to start a vegetable oil lamp factory",
    "famous painters of the Renaissance",
    "how to write a science fiction novel",
    "treatment of a sprained ankle at home",
    "history of the Olympic games",
    "solve a quadratic equation",
    "elections in Norway",
]


def passages() -> tuple[list[tuple[str, str, str]], list[tuple[str, str]]]:
    """(id, source, text) of every passage, and (query, source) of every query with an answer."""
    texts = [(d["id"], d["id"], d["text"]) for d in DOCS]
    queries = [(q, d["id"]) for d in DOCS for q in d["queries"]]
    for s in json.loads(SITES.read_text()):
        texts += [(s["host"] + p["path"], s["host"], f"{p['heading']}\n\n{p['text']}") for p in s["pages"]]
        queries += [(q, s["host"]) for q in s["queries"]]
    return texts, queries


def choose(scores: list[float], keep: float = KEEP) -> float:
    """The highest cut-off (in hundredths) that at least `keep` percent of the scores reach."""
    cut = 1.0
    while cut > 0 and 100 * sum(s >= cut for s in scores) < keep * len(scores):
        cut = round(cut - 0.01, 2)
    return cut


def effect(cut: float, right: list[dict[str, Any]], unrelated: list[dict[str, Any]]) -> dict[str, float]:
    def pct(n: int, d: int) -> float:
        return round(100 * n / d, 1) if d else 0.0

    wrong = [s for r in right for s in r["others"]] + [s for r in unrelated for s in r["others"]]
    return {
        "right_passage_kept_pct": pct(sum(r["score"] >= cut for r in right), len(right)),
        "unrelated_queries_without_results_pct": pct(sum(r["others"][0] < cut for r in unrelated), len(unrelated)),
        "wrong_results_removed_pct": pct(sum(s < cut for s in wrong), len(wrong)),
    }


def run(cfg: Config) -> dict[str, Any]:
    kit = build_toolkit(cfg)
    texts, queries = passages()
    vectors: dict[str, list[list[float]]] = {}
    for pid, source, text in texts:
        res = kit.embeddings.embed_document(Document(pid, None, text, "html", len(text)))
        vectors.setdefault(source, []).extend(c.vector for c in res.chunks)

    def ranked(q: str) -> list[tuple[str, float]]:
        qv = kit.embeddings.embed_query(q)
        return sorted(((s, max(cos(qv, v) for v in vs)) for s, vs in vectors.items()), key=lambda x: -x[1])

    # The first page of results: that is what people see.
    right: list[dict[str, Any]] = []
    for q, source in queries:
        r = ranked(q)
        score = dict(r)[source]
        right.append(
            {
                "query": q,
                "source": source,
                "rank": [s for s, _ in r].index(source) + 1,
                "score": round(score, 4),
                "others": [round(x, 4) for s, x in r[:20] if s != source],
            }
        )
    unrelated: list[dict[str, Any]] = [
        {"query": q, "closest": (r := ranked(q))[0][0], "others": [round(x, 4) for _, x in r[:20]]} for q in UNRELATED
    ]
    cut = choose([float(r["score"]) for r in right[::2]])
    return {
        "generated_at": datetime.now(UTC).isoformat(timespec="seconds").replace("+00:00", "Z"),
        "embed_model": kit.embed_model,
        "embed_version": EMBED_VERSION,
        "sources": len(vectors),
        "passages": len(texts),
        "queries": {"with_answer": len(right), "unrelated": len(unrelated)},
        "right_source_first_pct": round(100 * statistics.mean(r["rank"] == 1 for r in right), 1),
        "right_source_in_top_3_pct": round(100 * statistics.mean(r["rank"] <= 3 for r in right), 1),
        "min_score": cut,
        "min_score_in_use": MIN_SCORES.get(kit.embed_model),
        "on_queries_that_chose_it": effect(cut, right[::2], unrelated[::2]),
        "on_other_queries": effect(cut, right[1::2], unrelated[1::2]),
        "details": {"with_answer": right, "unrelated": unrelated},
    }


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out")
    args = ap.parse_args()
    result = run(replace(Config.from_env(), provider="ollama"))
    print(json.dumps({k: v for k, v in result.items() if k != "details"}, indent=1))
    if args.out:
        Path(args.out).write_text(json.dumps(result, indent=1) + "\n")


if __name__ == "__main__":
    main()
