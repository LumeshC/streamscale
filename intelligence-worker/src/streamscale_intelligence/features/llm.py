"""JSON generation with validation and exactly one repair request."""

from __future__ import annotations

import json
from collections.abc import Callable
from typing import Any

from jsonschema import Draft202012Validator

from ..errors import AIError, Usage
from ..providers.base import TextModel

Check = Callable[[dict[str, Any]], list[str]]

REPAIR = (
    "\n\nYour previous reply was not valid: {problems}. Reply again with JSON that matches the schema "
    "exactly, following all the instructions above."
)


def problems_of(text: str, truncated: bool, schema: dict[str, Any], check: Check | None) -> tuple[Any, list[str]]:
    if truncated:
        return None, ["the reply was cut off at the output limit; answer more briefly"]
    try:
        data = json.loads(text)
    except ValueError:
        return None, ["the reply is not valid JSON"]
    errs = sorted(Draft202012Validator(schema).iter_errors(data), key=lambda e: list(e.path))
    if errs:
        return data, [f"{'/'.join(str(p) for p in e.path) or 'reply'}: {e.message[:160]}" for e in errs[:5]]
    if check is not None:
        extra = check(data)
        if extra:
            return data, extra[:5]
    return data, []


def ask_json(
    model: TextModel,
    *,
    system: str,
    prompt: str,
    schema: dict[str, Any],
    max_tokens: int,
    usage: Usage,
    check: Check | None = None,
) -> dict[str, Any]:
    """Generate, validate (schema + `check`), and on failure ask once more quoting the
    problems. Usage of every call is added to `usage`, also when this raises."""
    current = prompt
    for attempt in (1, 2):
        try:
            gen = model.generate(system=system, prompt=current, schema=schema, max_tokens=max_tokens)
        except AIError as exc:
            exc.usage.add(usage)
            raise
        usage.add(Usage(1, gen.input_tokens, gen.output_tokens))
        data, problems = problems_of(gen.text, gen.truncated, schema, check)
        if not problems:
            assert isinstance(data, dict)
            return data
        if attempt == 2:
            code = "output_truncated" if gen.truncated else "invalid_model_output"
            raise AIError(
                code, "; ".join(problems)[:1000], usage=Usage(usage.calls, usage.input_tokens, usage.output_tokens)
            )
        current = prompt + REPAIR.format(problems="; ".join(problems))
    raise AssertionError("unreachable")
