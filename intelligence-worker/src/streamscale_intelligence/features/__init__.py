"""Feature implementations and the per-feature run identity (config hash)."""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass
from typing import Any

from . import embeddings, keywords, prompts

# Features this worker version runs.
SUPPORTED = ("summary", "entities", "classification", "topics", "keywords", "structured", "embeddings")


@dataclass(frozen=True)
class RunIdentity:
    provider: str
    model: str
    prompt_version: str
    config_hash: str


def identity(
    feature: str,
    provider: str,
    model: str,
    max_input_tokens: int,
    max_output_tokens: int,
    *,
    embed_model: str = "",
    embed_dim: int = 768,
    schema_hash: str = "",
) -> RunIdentity:
    """Everything that changes a feature's output goes into its config hash, so a different
    prompt, model, limit or user schema is a new run, and the same configuration is never
    run twice."""
    if feature == "keywords":
        provider, model, version = "builtin", keywords.VERSION, keywords.VERSION
        parts: dict[str, Any] = {"feature": feature, "version": version}
    elif feature == "embeddings":
        model, version = embed_model, embeddings.EMBED_VERSION
        parts = {"feature": feature, "version": version, "provider": provider, "model": model, "dim": embed_dim}
    else:
        version = prompts.VERSIONS[feature]
        parts = {
            "feature": feature,
            "version": version,
            "provider": provider,
            "model": model,
            "max_input_tokens": max_input_tokens,
            "max_output_tokens": max_output_tokens,
        }
        if feature == "classification":
            parts["taxonomy"] = prompts.TAXONOMY_VERSION
        if feature == "structured":
            parts["schema_hash"] = schema_hash
    canon = json.dumps(parts, sort_keys=True, separators=(",", ":")).encode()
    return RunIdentity(provider, model, version, "sha256:" + hashlib.sha256(canon).hexdigest())
