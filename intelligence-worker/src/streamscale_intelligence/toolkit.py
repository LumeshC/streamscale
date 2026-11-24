"""Provider selection: configuration picks the backend; business logic sees only a Toolkit."""

from __future__ import annotations

from .config import Config
from .features.keywords import StatisticalKeywords
from .features.model_features import ModelFeatures
from .providers.base import Toolkit
from .providers.fake import HeuristicFeatures
from .providers.ollama import OllamaTextModel


def build_toolkit(cfg: Config) -> Toolkit:
    if cfg.provider == "fake":
        h = HeuristicFeatures()
        return Toolkit("fake", h.model, h, h, h, StatisticalKeywords())
    if cfg.provider == "ollama":
        # Context window: the input budget plus room for the instructions and the reply.
        num_ctx = cfg.max_input_tokens + cfg.max_output_tokens + 1024
        model = OllamaTextModel(cfg.ollama_url, cfg.text_model, cfg.request_timeout_s, num_ctx)
        f = ModelFeatures(model, cfg.max_input_tokens, cfg.max_output_tokens)
        return Toolkit("ollama", cfg.text_model, f, f, f, StatisticalKeywords())
    raise ValueError(f"unknown AI provider {cfg.provider!r}")
