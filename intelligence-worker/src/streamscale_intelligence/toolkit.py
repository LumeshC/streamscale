"""Provider selection: configuration picks the backend; business logic sees only a Toolkit."""

from __future__ import annotations

from .config import Config
from .features.embeddings import EmbeddingFeature, HashingEmbeddingModel
from .features.guide import Guide, HeuristicGuide
from .features.keywords import StatisticalKeywords
from .features.model_features import ModelFeatures
from .features.structured import ModelStructured
from .providers.base import Toolkit
from .providers.fake import HeuristicFeatures, HeuristicStructured
from .providers.ollama import OllamaEmbeddingModel, OllamaTextModel


def build_toolkit(cfg: Config) -> Toolkit:
    if cfg.provider == "fake":
        h = HeuristicFeatures()
        emb = HashingEmbeddingModel(cfg.embed_dim)
        return Toolkit(
            "fake",
            h.model,
            h,
            h,
            h,
            StatisticalKeywords(),
            HeuristicStructured(),
            EmbeddingFeature(emb, cfg.embed_dim),
            emb.model,
            HeuristicGuide(),
        )
    if cfg.provider == "ollama":
        # Context window: the input budget plus room for the instructions and the reply.
        num_ctx = cfg.max_input_tokens + cfg.max_output_tokens + 1024
        model = OllamaTextModel(cfg.ollama_url, cfg.text_model, cfg.request_timeout_s, num_ctx)
        f = ModelFeatures(model, cfg.max_input_tokens, cfg.max_output_tokens)
        st = ModelStructured(model, cfg.max_input_tokens, cfg.max_output_tokens)
        emb_model = OllamaEmbeddingModel(cfg.ollama_url, cfg.embed_model, cfg.request_timeout_s)
        return Toolkit(
            "ollama",
            cfg.text_model,
            f,
            f,
            f,
            StatisticalKeywords(),
            st,
            EmbeddingFeature(emb_model, cfg.embed_dim),
            cfg.embed_model,
            Guide(model, cfg.max_output_tokens),
        )
    raise ValueError(f"unknown AI provider {cfg.provider!r}")
