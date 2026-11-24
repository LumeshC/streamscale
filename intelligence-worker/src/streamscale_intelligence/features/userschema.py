"""User JSON Schemas for the structured feature: the supported subset (same rules as the API,
checked again here), and the per-field schema the model is asked to fill."""

from __future__ import annotations

import re
from typing import Any

MAX_SCHEMA_DEPTH = 5
MAX_SCHEMA_PROPERTIES = 50
TYPES = {"object", "array", "string", "number", "integer", "boolean"}
ALLOWED = {
    "type",
    "properties",
    "required",
    "items",
    "enum",
    "description",
    "title",
    "format",
    "minItems",
    "maxItems",
    "additionalProperties",
}
_NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]{0,63}$")


def problems(schema: Any) -> list[str]:
    """Empty when the schema is inside the supported subset."""
    out: list[str] = []
    count = [0]

    def node(n: Any, path: str, depth: int) -> None:
        if not isinstance(n, dict):
            out.append(f"{path}: must be a schema object")
            return
        if depth > MAX_SCHEMA_DEPTH:
            out.append(f"{path}: nested too deeply")
            return
        for k in n:
            if k not in ALLOWED:
                out.append(f"{path}: keyword {k!r} is not supported")
        if n.get("additionalProperties", False) is not False:
            out.append(f"{path}: additionalProperties must be false")
        t = n.get("type")
        if t is None:
            if not isinstance(n.get("enum"), list) or not n["enum"]:
                out.append(f"{path}: needs a type")
            return
        if t not in TYPES:
            out.append(f"{path}: unsupported type {t!r}")
            return
        if t == "object":
            props = n.get("properties")
            if not isinstance(props, dict) or not props:
                out.append(f"{path}: an object needs properties")
                return
            for name, sub in props.items():
                count[0] += 1
                if not _NAME.match(name):
                    out.append(f"{path}: bad property name {name!r}")
                node(sub, f"{path}.{name}", depth + 1)
            for r in n.get("required", []):
                if r not in props:
                    out.append(f"{path}: required {r!r} is not a property")
        elif t == "array":
            node(n.get("items"), f"{path}[]", depth + 1)

    if not isinstance(schema, dict) or schema.get("type") != "object":
        return ["the root must be an object schema"]
    node(schema, "schema", 1)
    if count[0] > MAX_SCHEMA_PROPERTIES:
        out.append(f"schema: more than {MAX_SCHEMA_PROPERTIES} properties")
    return out[:5]


def nullable(sub: dict[str, Any]) -> dict[str, Any]:
    return {"anyOf": [sub, {"type": "null"}]}


def strict(schema: dict[str, Any]) -> dict[str, Any]:
    """The user schema with additionalProperties false on every object (generated data
    must not add fields the user did not ask for)."""
    out = dict(schema)
    if out.get("type") == "object":
        out["additionalProperties"] = False
        out["properties"] = {k: strict(v) for k, v in out["properties"].items()}
    elif out.get("type") == "array" and isinstance(out.get("items"), dict):
        out["items"] = strict(out["items"])
    return out


def answer_schema(schema: dict[str, Any]) -> dict[str, Any]:
    """What the model fills: for each top-level field, a value (or null when the document
    does not state it) and a short quote copied from the document that supports it."""
    fields = {
        name: {
            "type": "object",
            "properties": {"value": nullable(strict(sub)), "quote": {"type": "string"}},
            "required": ["value", "quote"],
            "additionalProperties": False,
        }
        for name, sub in schema["properties"].items()
    }
    return {"type": "object", "properties": fields, "required": list(fields), "additionalProperties": False}


def data_schema(schema: dict[str, Any]) -> dict[str, Any]:
    """The user schema with every top-level field allowed to be null (missing or uncertain)."""
    s = strict(schema)
    s["properties"] = {k: nullable(v) for k, v in s["properties"].items()}
    s["required"] = list(s["properties"])
    return s


def describe(schema: dict[str, Any]) -> str:
    """One line per top-level field for the prompt."""
    lines = []
    for name, sub in schema["properties"].items():
        kind = sub.get("type") or "one of " + ", ".join(map(str, sub.get("enum", [])))
        if sub.get("type") == "array":
            kind = f"list of {sub.get('items', {}).get('type', 'values')}"
        if "enum" in sub:
            kind += " (one of: " + ", ".join(map(str, sub["enum"])) + ")"
        desc = f": {sub['description']}" if isinstance(sub.get("description"), str) else ""
        lines.append(f"- {name} ({kind}){desc}")
    return "\n".join(lines)
