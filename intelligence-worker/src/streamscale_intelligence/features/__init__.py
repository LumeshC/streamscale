"""Feature implementations and the per-feature run identity (config hash)."""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass
from typing import Any

from . import keywords, prompts

# Features this worker version runs. structured and embeddings arrive in milestone 9.2.
SUPPORTED = ("summary", "entities", "classification", "topics", "keywords")


@dataclass(frozen=True)
class RunIdentity:
    provider: str
    model: str
    prompt_version: str
    config_hash: str


def identity(feature: str, provider: str, model: str, max_input_tokens: int, max_output_tokens: int) -> RunIdentity:
    """Everything that changes a feature's output goes into its config hash, so a different
    prompt, model or limit is a new run, and the same configuration is never run twice."""
    if feature == "keywords":
        provider, model, version = "builtin", keywords.VERSION, keywords.VERSION
        parts: dict[str, Any] = {"feature": feature, "version": version}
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
    canon = json.dumps(parts, sort_keys=True, separators=(",", ":")).encode()
    return RunIdentity(provider, model, version, "sha256:" + hashlib.sha256(canon).hexdigest())
