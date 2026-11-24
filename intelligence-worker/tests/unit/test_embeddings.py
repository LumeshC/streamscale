"""Chunking and embeddings, the deterministic hashing embedder (relevance on controlled
fixtures), and the /internal/embed endpoint."""

from __future__ import annotations

import json
import math
import re
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any, Literal

import pytest

from streamscale_intelligence.errors import AIError
from streamscale_intelligence.features.embeddings import (
    BATCH,
    EMBED_VERSION,
    EmbeddingFeature,
    HashingEmbeddingModel,
)
from streamscale_intelligence.health import serve
from streamscale_intelligence.providers.base import Embeddings

from .helpers import doc

FIXTURES = Path(__file__).resolve().parents[3] / "testdata" / "extraction"


def page_text(name: str) -> str:
    return re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", (FIXTURES / name).read_text())).strip()


class CountingModel:
    provider, model = "test", "counting"

    def __init__(self, dim: int = 768) -> None:
        self.calls: list[int] = []
        self.dim = dim

    def embed(self, texts: list[str], kind: Literal["document", "query"]) -> Embeddings:
        self.calls.append(len(texts))
        return Embeddings([[1.0] + [0.0] * (self.dim - 1) for _ in texts], input_tokens=5 * len(texts))


def cos(a: list[float], b: list[float]) -> float:
    return sum(x * y for x, y in zip(a, b, strict=True)) / (
        math.sqrt(sum(x * x for x in a)) * math.sqrt(sum(y * y for y in b))
    )


def test_long_document_is_chunked_and_embedded_in_batches() -> None:
    text = ("A sentence about stream processing and dashboards. " * 40 + "\n\n") * 20  # ~41 KB
    m = CountingModel()
    r = EmbeddingFeature(m, 768).embed_document(doc(text))
    n = r.output["chunks"]
    assert n == len(r.chunks) > 20
    assert all(c <= BATCH for c in m.calls) and sum(m.calls) == n
    assert r.usage.calls == len(m.calls) and r.usage.input_tokens == 5 * n
    assert r.output["version"] == EMBED_VERSION and r.output["model"] == "counting"
    for c in r.chunks:
        assert text[c.start : c.end] == c.text and len(c.text) <= 2000
    assert r.chunks[0].start == 0 and r.chunks[-1].end >= len(text.rstrip())


def test_wrong_dimension_is_a_permanent_error() -> None:
    with pytest.raises(AIError) as ei:
        EmbeddingFeature(CountingModel(dim=1024), 768).embed_document(doc("Some text to embed here."))
    assert ei.value.code == "embedding_dimension" and not ei.value.retryable


def test_hashing_embedder_is_deterministic_and_normalized() -> None:
    m = HashingEmbeddingModel()
    a, b = (
        m.embed(["Bake the bread in a hot oven"], "document").vectors[0],
        m.embed(["Bake the bread in a hot oven"], "query").vectors[0],
    )
    assert a == b and abs(math.sqrt(sum(x * x for x in a)) - 1) < 1e-9 and len(a) == 768


@pytest.mark.parametrize(
    ("query", "expected"),
    [
        ("how long to bake bread dough with flour and yeast", "topic-baking.html"),
        ("which planets can I see through a telescope", "topic-astronomy.html"),
        ("tacking a sailboat against the wind", "topic-sailing.html"),
    ],
)
def test_controlled_fixture_relevance_with_hashing_embedder(query: str, expected: str) -> None:
    m = HashingEmbeddingModel()
    names = ["topic-baking.html", "topic-astronomy.html", "topic-sailing.html"]
    docs = dict(zip(names, m.embed([page_text(n) for n in names], "document").vectors, strict=True))
    q = m.embed([query], "query").vectors[0]
    ranked = sorted(names, key=lambda n: -cos(q, docs[n]))
    assert ranked[0] == expected, [(n, round(cos(q, docs[n]), 3)) for n in ranked]


def _post(port: int, body: Any) -> tuple[int, dict[str, Any]]:
    data = json.dumps(body).encode() if not isinstance(body, bytes) else body
    req = urllib.request.Request(
        f"http://127.0.0.1:{port}/internal/embed", data=data, headers={"Content-Type": "application/json"}
    )
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


def test_embed_endpoint() -> None:
    calls: list[str] = []

    def embed(text: str) -> dict[str, Any]:
        calls.append(text)
        if text == "down":
            raise AIError("provider_unavailable", "model server down")
        if text == "broken":
            raise AIError("embedding_dimension", "bad dim")
        return {"model": "m", "version": EMBED_VERSION, "dim": 3, "vector": [0.1, 0.2, 0.3]}

    srv = serve("127.0.0.1:0", lambda: (True, {}), embed)
    port = srv.server_address[1]
    try:
        assert _post(port, {"text": "bread"}) == (
            200,
            {"model": "m", "version": EMBED_VERSION, "dim": 3, "vector": [0.1, 0.2, 0.3]},
        )
        assert _post(port, {"text": ""})[0] == 400
        assert _post(port, {"text": "x" * 1001})[0] == 400
        assert _post(port, {"nope": 1})[0] == 400
        assert _post(port, b"not json")[0] == 400
        assert _post(port, {"text": "down"}) == (503, {"error": "provider_unavailable", "message": "model server down"})
        assert _post(port, {"text": "broken"})[0] == 502
        assert calls == ["bread", "down", "broken"]
    finally:
        srv.shutdown()
