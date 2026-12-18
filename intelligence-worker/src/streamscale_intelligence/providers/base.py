"""Provider-independent interfaces.

Two layers:
- Capability interfaces used by business logic: Summarizer, EntityExtractor, Classifier,
  StructuredExtractor (9.2) and Embedder. Nothing outside providers/ and features/
  knows which model or vendor sits behind them.
- Backend interfaces a model provider implements: TextModel (JSON-constrained generation)
  and EmbeddingModel. The prompt-based capability implementations in features/ work with
  any TextModel; adding a provider means implementing these two, not touching features.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Literal, Protocol

from ..errors import Usage


@dataclass(frozen=True)
class Document:
    """The text an AI run works on: the stored extraction text (first 256 KiB)."""

    source_id: str
    title: str | None
    text: str
    source_type: str
    text_length: int  # length of the full extracted text; > len(text) when the stored copy is cut

    @property
    def stored_text_cut(self) -> bool:
        return self.text_length > len(self.text)


@dataclass(frozen=True)
class Chunk:
    """A span of the document text with its embedding."""

    index: int
    start: int
    end: int
    text: str
    vector: list[float]


@dataclass
class FeatureResult:
    output: dict[str, Any]
    usage: Usage = field(default_factory=Usage)
    chunks: list[Chunk] = field(default_factory=list)  # embeddings only


@dataclass(frozen=True)
class Generation:
    text: str
    input_tokens: int
    output_tokens: int
    truncated: bool  # the model stopped at the output-token limit


class TextModel(Protocol):
    provider: str
    model: str

    def generate(self, *, system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> Generation:
        """Return JSON text constrained to `schema`. Raises AIError on provider failures."""
        ...


@dataclass(frozen=True)
class Embeddings:
    vectors: list[list[float]]
    input_tokens: int


class EmbeddingModel(Protocol):
    provider: str
    model: str

    def embed(self, texts: list[str], kind: Literal["document", "query"]) -> Embeddings: ...


class Summarizer(Protocol):
    def summarize(self, doc: Document) -> FeatureResult: ...


class EntityExtractor(Protocol):
    def extract_entities(self, doc: Document) -> FeatureResult: ...


class Classifier(Protocol):
    def classify(self, doc: Document) -> FeatureResult: ...

    def topics(self, doc: Document) -> FeatureResult: ...


class KeywordExtractor(Protocol):
    def keywords(self, doc: Document) -> FeatureResult: ...


class StructuredExtractor(Protocol):
    def extract_structured(self, doc: Document, schema: dict[str, Any]) -> FeatureResult: ...


class GuideMaker(Protocol):
    """Guidance on a website report (Phase 15.3): plan, suggestions or an answer."""

    def run(self, kind: str, inp: dict[str, Any], question: str | None = None) -> FeatureResult: ...


class DocumentEmbedder(Protocol):
    def embed_document(self, doc: Document) -> FeatureResult: ...

    def embed_query(self, text: str) -> list[float]: ...


@dataclass(frozen=True)
class Toolkit:
    """The capabilities a configured provider offers, plus what identifies its output."""

    provider: str
    text_model: str
    summarizer: Summarizer
    entities: EntityExtractor
    classifier: Classifier
    keywords: KeywordExtractor
    structured: StructuredExtractor
    embeddings: DocumentEmbedder
    embed_model: str
    guide: GuideMaker | None = None  # Phase 15.3
