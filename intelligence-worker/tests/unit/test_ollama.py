"""Ollama client: request shape and the mapping of every failure to a classified error."""

from __future__ import annotations

import json

import httpx
import pytest
import respx

from streamscale_intelligence.errors import AIError
from streamscale_intelligence.providers.ollama import OllamaEmbeddingModel, OllamaTextModel

URL = "http://ollama.test:11434"
SCHEMA = {"type": "object", "properties": {"summary": {"type": "string"}}, "required": ["summary"]}


def model() -> OllamaTextModel:
    return OllamaTextModel(URL, "llama3.2:3b", timeout_s=5, num_ctx=8192)


@respx.mock
def test_generate_sends_schema_and_reads_usage() -> None:
    route = respx.post(f"{URL}/api/chat").mock(
        return_value=httpx.Response(
            200,
            json={
                "message": {"content": '{"summary": "ok"}'},
                "prompt_eval_count": 321,
                "eval_count": 12,
                "done_reason": "stop",
            },
        )
    )
    g = model().generate(system="sys", prompt="p", schema=SCHEMA, max_tokens=256)
    assert (g.text, g.input_tokens, g.output_tokens, g.truncated) == ('{"summary": "ok"}', 321, 12, False)
    body = json.loads(route.calls[0].request.content)
    assert body["format"] == SCHEMA and body["stream"] is False
    assert body["options"] == {"temperature": 0, "num_predict": 256, "num_ctx": 8192}
    assert [m["role"] for m in body["messages"]] == ["system", "user"]


@respx.mock
def test_length_stop_is_reported_as_truncated() -> None:
    respx.post(f"{URL}/api/chat").mock(
        return_value=httpx.Response(200, json={"message": {"content": "{"}, "done_reason": "length"})
    )
    assert model().generate(system="s", prompt="p", schema=SCHEMA, max_tokens=10).truncated


@pytest.mark.parametrize(
    ("response", "code", "retryable"),
    [
        (httpx.Response(404, json={"error": "model 'llama3.2:3b' not found"}), "model_not_found", False),
        (httpx.Response(429, json={"error": "busy"}), "provider_rate_limited", True),
        (httpx.Response(503, json={"error": "server busy, please try again"}), "provider_rate_limited", True),
        (httpx.Response(500, json={"error": "boom"}), "provider_error", True),
        (httpx.Response(400, json={"error": "invalid format"}), "provider_rejected", False),
        (httpx.Response(200, json={"unexpected": True}), "provider_error", True),
    ],
)
@respx.mock
def test_http_failures_are_classified(response: httpx.Response, code: str, retryable: bool) -> None:
    respx.post(f"{URL}/api/chat").mock(return_value=response)
    with pytest.raises(AIError) as ei:
        model().generate(system="s", prompt="p", schema=SCHEMA, max_tokens=10)
    assert ei.value.code == code and ei.value.retryable is retryable


@respx.mock
def test_timeout_and_unreachable_server_are_transient() -> None:
    respx.post(f"{URL}/api/chat").mock(side_effect=httpx.ReadTimeout("slow"))
    with pytest.raises(AIError) as ei:
        model().generate(system="s", prompt="p", schema=SCHEMA, max_tokens=10)
    assert ei.value.code == "provider_timeout" and ei.value.retryable

    respx.post(f"{URL}/api/chat").mock(side_effect=httpx.ConnectError("refused"))
    with pytest.raises(AIError) as ei:
        model().generate(system="s", prompt="p", schema=SCHEMA, max_tokens=10)
    assert ei.value.code == "provider_unavailable" and ei.value.retryable


@respx.mock
def test_embeddings_use_task_prefixes_and_check_count() -> None:
    route = respx.post(f"{URL}/api/embed").mock(
        return_value=httpx.Response(200, json={"embeddings": [[0.1, 0.2], [0.3, 0.4]], "prompt_eval_count": 9})
    )
    e = OllamaEmbeddingModel(URL, "nomic-embed-text", timeout_s=5).embed(["a", "b"], "document")
    assert e.vectors == [[0.1, 0.2], [0.3, 0.4]] and e.input_tokens == 9
    assert json.loads(route.calls[0].request.content)["input"] == ["search_document: a", "search_document: b"]

    respx.post(f"{URL}/api/embed").mock(return_value=httpx.Response(200, json={"embeddings": [[0.1]]}))
    with pytest.raises(AIError):
        OllamaEmbeddingModel(URL, "nomic-embed-text", timeout_s=5).embed(["a", "b"], "query")
