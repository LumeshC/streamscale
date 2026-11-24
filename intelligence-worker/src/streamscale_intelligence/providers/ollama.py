"""Ollama backend (local, free models): JSON-schema constrained chat and embeddings.

API: POST /api/chat {model, messages, format: <JSON Schema>, stream: false, options}
and POST /api/embed {model, input}. Every failure maps to a classified AIError."""

from __future__ import annotations

import logging
from typing import Any, Literal

import httpx

from ..errors import AIError
from .base import Embeddings, Generation

log = logging.getLogger("intelligence-worker.ollama")

# nomic-embed-text expects task prefixes; other models ignore them harmlessly.
_EMBED_PREFIX = {"document": "search_document: ", "query": "search_query: "}


def _error_for(exc: Exception) -> AIError:
    if isinstance(exc, httpx.TimeoutException):
        return AIError("provider_timeout", f"model request timed out ({type(exc).__name__})")
    if isinstance(exc, httpx.TransportError):
        return AIError("provider_unavailable", f"cannot reach the model server ({type(exc).__name__})")
    return AIError("internal", type(exc).__name__)


def _status_error(resp: httpx.Response, model: str) -> AIError:
    detail = ""
    try:
        body = resp.json()
        detail = str(body.get("error", ""))[:200] if isinstance(body, dict) else ""
    except ValueError:
        pass
    if resp.status_code == 404 and "not found" in detail.lower():
        return AIError("model_not_found", f"model {model!r} is not installed (ollama pull {model})")
    if resp.status_code in (429, 503):
        return AIError("provider_rate_limited", f"model server busy (HTTP {resp.status_code})")
    if resp.status_code >= 500:
        return AIError("provider_error", f"model server error (HTTP {resp.status_code}): {detail}")
    return AIError("provider_rejected", f"model server rejected the request (HTTP {resp.status_code}): {detail}")


class OllamaTextModel:
    provider = "ollama"

    def __init__(self, base_url: str, model: str, timeout_s: float, num_ctx: int, client: httpx.Client | None = None):
        self.model = model
        self._url = base_url.rstrip("/")
        self._num_ctx = num_ctx
        self._client = client or httpx.Client(timeout=httpx.Timeout(timeout_s, connect=5.0))

    def generate(self, *, system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> Generation:
        body = {
            "model": self.model,
            "messages": [{"role": "system", "content": system}, {"role": "user", "content": prompt}],
            "format": schema,
            "stream": False,
            "keep_alive": "10m",
            # temperature 0: as deterministic as the server allows (same input, same output).
            "options": {"temperature": 0, "num_predict": max_tokens, "num_ctx": self._num_ctx},
        }
        try:
            resp = self._client.post(f"{self._url}/api/chat", json=body)
        except httpx.HTTPError as exc:
            raise _error_for(exc) from exc
        if resp.status_code != 200:
            raise _status_error(resp, self.model)
        try:
            data = resp.json()
            text = str(data["message"]["content"])
        except (ValueError, KeyError, TypeError) as exc:
            raise AIError("provider_error", "unexpected response shape from the model server") from exc
        return Generation(
            text=text,
            input_tokens=int(data.get("prompt_eval_count") or 0),
            output_tokens=int(data.get("eval_count") or 0),
            truncated=data.get("done_reason") == "length",
        )


class OllamaEmbeddingModel:
    provider = "ollama"

    def __init__(self, base_url: str, model: str, timeout_s: float, client: httpx.Client | None = None):
        self.model = model
        self._url = base_url.rstrip("/")
        self._client = client or httpx.Client(timeout=httpx.Timeout(timeout_s, connect=5.0))

    def embed(self, texts: list[str], kind: Literal["document", "query"]) -> Embeddings:
        prefix = _EMBED_PREFIX[kind]
        try:
            resp = self._client.post(
                f"{self._url}/api/embed",
                json={"model": self.model, "input": [prefix + t for t in texts], "keep_alive": "10m"},
            )
        except httpx.HTTPError as exc:
            raise _error_for(exc) from exc
        if resp.status_code != 200:
            raise _status_error(resp, self.model)
        try:
            data = resp.json()
            vectors = [[float(x) for x in v] for v in data["embeddings"]]
        except (ValueError, KeyError, TypeError) as exc:
            raise AIError("provider_error", "unexpected embedding response from the model server") from exc
        if len(vectors) != len(texts):
            raise AIError("provider_error", f"expected {len(texts)} embeddings, got {len(vectors)}")
        return Embeddings(vectors=vectors, input_tokens=int(data.get("prompt_eval_count") or 0))


def ping(base_url: str, timeout_s: float = 2.0) -> str:
    """Server version, for /readyz (informational)."""
    try:
        r = httpx.get(f"{base_url.rstrip('/')}/api/version", timeout=timeout_s)
        r.raise_for_status()
        return str(r.json().get("version", "unknown"))
    except (httpx.HTTPError, ValueError) as exc:
        raise _error_for(exc) if isinstance(exc, httpx.HTTPError) else AIError("provider_error", "bad version") from exc
