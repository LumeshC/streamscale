"""Deterministic test doubles for model providers."""

from __future__ import annotations

import json
from collections.abc import Callable
from typing import Any

from streamscale_intelligence.errors import AIError
from streamscale_intelligence.providers.base import Document, Generation

Reply = str | dict[str, Any] | AIError | Generation


class ScriptedModel:
    """A TextModel that returns scripted replies in order and records every prompt."""

    provider = "scripted"
    model = "scripted-1"

    def __init__(self, *replies: Reply | Callable[[str], Reply]) -> None:
        self.replies = list(replies)
        self.prompts: list[str] = []

    def generate(self, *, system: str, prompt: str, schema: dict[str, Any], max_tokens: int) -> Generation:
        self.prompts.append(prompt)
        if not self.replies:
            raise AssertionError("unexpected model call")
        r = self.replies.pop(0)
        if callable(r):
            r = r(prompt)
        if isinstance(r, AIError):
            raise r
        if isinstance(r, Generation):
            return r
        text = r if isinstance(r, str) else json.dumps(r)
        return Generation(text=text, input_tokens=100, output_tokens=20, truncated=False)


def doc(text: str, title: str | None = "Title", text_length: int | None = None) -> Document:
    return Document("00000000-0000-4000-8000-000000000001", title, text, "html", text_length or len(text))
