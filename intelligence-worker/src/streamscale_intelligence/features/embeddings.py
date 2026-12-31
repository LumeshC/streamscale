"""Chunking and embeddings for semantic search.

Text is split into chunks of about 2000 characters (~650 tokens, inside nomic-embed-text's
context) overlapping by 250, on paragraph or sentence boundaries. Each chunk is embedded as a
"document"; queries are embedded as "query" (task prefixes for nomic-embed-text). Vectors are
stored with the model name and EMBED_VERSION; search only compares vectors with the same pair."""

from __future__ import annotations

import hashlib
import math
import re
from typing import Literal

from ..errors import AIError, Usage
from ..providers.base import Chunk, Document, EmbeddingModel, Embeddings, FeatureResult
from .text import chunk_spans

EMBED_VERSION = "chunks-2000-250/v1"
CHUNK_CHARS, OVERLAP_CHARS = 2000, 250
MAX_CHUNKS = 160  # 256 KiB of stored text needs at most ~150
BATCH = 16

# Search leaves out passages less similar to the query than this, by embedding model. Similarities of different
# models cannot be compared, so a model without a measured value gets no cut-off. Measured with make search-eval.
MIN_SCORES: dict[str, float] = {"nomic-embed-text": 0.56}


class EmbeddingFeature:
    def __init__(self, model: EmbeddingModel, dim: int) -> None:
        self.model = model
        self.dim = dim

    def check(self, vectors: list[list[float]]) -> None:
        for v in vectors:
            if len(v) != self.dim:
                raise AIError(
                    "embedding_dimension",
                    f"model {self.model.model!r} returns {len(v)}-dimensional vectors; the database expects {self.dim}",
                )

    def embed_document(self, doc: Document) -> FeatureResult:
        spans = [(s, e) for s, e in chunk_spans(doc.text, CHUNK_CHARS, OVERLAP_CHARS) if doc.text[s:e].strip()]
        cut = len(spans) > MAX_CHUNKS
        spans = spans[:MAX_CHUNKS]
        usage = Usage()
        chunks: list[Chunk] = []
        for i in range(0, len(spans), BATCH):
            batch = spans[i : i + BATCH]
            try:
                emb = self.model.embed([doc.text[s:e] for s, e in batch], "document")
            except AIError as exc:
                exc.usage.add(usage)
                raise
            usage.add(Usage(1, emb.input_tokens, 0))
            self.check(emb.vectors)
            for j, ((s, e), vec) in enumerate(zip(batch, emb.vectors, strict=True)):
                chunks.append(Chunk(i + j, s, e, doc.text[s:e], vec))
        out = {
            "chunks": len(chunks),
            "model": self.model.model,
            "version": EMBED_VERSION,
            "dim": self.dim,
            "truncated_input": cut or doc.stored_text_cut,
        }
        return FeatureResult(out, usage, chunks)

    def embed_query(self, text: str) -> list[float]:
        emb = self.model.embed([text], "query")
        self.check(emb.vectors)
        return emb.vectors[0]


_WORD = re.compile(r"[a-z0-9]+")


class HashingEmbeddingModel:
    """Deterministic embeddings for tests and demos (AI_PROVIDER=fake): hashed bag of word
    stems, L2-normalized. Similar texts share words, so cosine similarity tracks word overlap.
    It is lexical, not semantic; real semantic quality comes from a real model."""

    provider = "fake"
    model = "hash-embed-v1"

    def __init__(self, dim: int = 768) -> None:
        self.dim = dim

    def _vec(self, text: str) -> list[float]:
        v = [0.0] * self.dim
        for w in _WORD.findall(text.lower()):
            if len(w) < 3:
                continue
            stem = w[:-1] if w.endswith("s") and len(w) > 3 else w
            h = int.from_bytes(hashlib.sha256(stem.encode()).digest()[:8], "big")
            v[h % self.dim] += 1.0 if (h >> 63) & 1 else -1.0
        norm = math.sqrt(sum(x * x for x in v)) or 1.0
        return [x / norm for x in v]

    def embed(self, texts: list[str], kind: Literal["document", "query"]) -> Embeddings:
        return Embeddings([self._vec(t) for t in texts], input_tokens=0)
