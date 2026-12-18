"""Facts about a page for a website report (Phase 13.2): what the page declares, not what it says.
Only facts are collected here; the API decides what is a finding."""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import urljoin, urlsplit

MAX_TEXT = 500
MAX_EXAMPLES = 3
# Directives with a value ("max-image-preview: none") say nothing about being listed.
_VALUED = re.compile(r"\b(?:max-[a-z-]+|unavailable_after)\s*:[^,]*")
_SPLIT = re.compile(r"[\s,:;]+")
_SPACE = re.compile(r"\s+")
# Elements that load something as part of the page, with the attribute that names it.
_LOADS = {
    "img": "src",
    "script": "src",
    "iframe": "src",
    "embed": "src",
    "audio": "src",
    "video": "src",
    "source": "src",
    "track": "src",
    "object": "data",
    "form": "action",
}
_LOADING_RELS = {"stylesheet", "icon", "preload", "modulepreload", "manifest", "apple-touch-icon"}


def has_noindex(value: str | None) -> bool:
    """Whether a robots meta tag or X-Robots-Tag header keeps the page out of search engines."""
    return not {"noindex", "none"}.isdisjoint(_SPLIT.split(_VALUED.sub("", (value or "").lower())))


def _text(s: str | None) -> str | None:
    s = _SPACE.sub(" ", s or "").strip()
    return s[:MAX_TEXT] or None


def _srcset(value: str | None) -> list[str]:
    return [part.split()[0] for part in (value or "").split(",") if part.split()]


def page_facts(doc: Any, base: str, final_url: str) -> dict[str, Any]:
    """Facts of a parsed HTML document (lxml). base resolves its relative addresses."""
    out: dict[str, Any] = {"title": None, "description": None, "noindex": False, "viewport": False}
    title = doc.find(".//head/title")
    if title is not None:
        out["title"] = _text(title.text_content())
    for m in doc.iter("meta"):
        name = (m.get("name") or "").lower()
        equiv = (m.get("http-equiv") or "").lower()
        content = m.get("content")
        if name == "description" and out["description"] is None:
            out["description"] = _text(content)
        elif name in ("robots", "googlebot"):
            out["noindex"] = out["noindex"] or has_noindex(content)
        elif name == "viewport":
            out["viewport"] = bool((content or "").strip())
        elif name == "referrer" and (content or "").strip():
            out["meta_referrer"] = True
        elif equiv == "content-security-policy" and (content or "").strip():
            out["meta_csp"] = True
    out["lang"] = bool((doc.get("lang") or doc.get("xml:lang") or "").strip())
    h1 = list(doc.iter("h1"))
    out["h1"] = len(h1)
    # Phase 15.3: what the page is about, for suggested titles. Masked like the lead text (customer.lead).
    heading = next((t for t in (_text(h.text_content()) for h in h1) if t), None)
    if heading:
        from .customer import mask

        out["heading"] = mask(heading)[:200]
    images = [
        i for i in doc.iter("img") if i.get("role") not in ("presentation", "none") and i.get("aria-hidden") != "true"
    ]
    out["images"] = len(images)
    out["images_without_alt"] = sum(1 for i in images if i.get("alt") is None)

    insecure: dict[str, None] = {}
    if urlsplit(final_url).scheme == "https":
        for el in doc.iter(*_LOADS, "link"):
            if el.tag == "link":
                loads = not _LOADING_RELS.isdisjoint((el.get("rel") or "").lower().split())
                values = [el.get("href")] if loads else []
            else:
                values = [el.get(_LOADS[el.tag]), *_srcset(el.get("srcset"))]
            for v in values:
                if not v:
                    continue
                try:
                    u = urlsplit(urljoin(base, v.strip()))
                except ValueError:
                    continue
                if u.scheme == "http" and u.hostname:
                    # Without user info and parameters: they may hold secrets.
                    insecure[f"http://{u.hostname}{u.path}"[:300]] = None
    out["insecure_content"] = len(insecure)
    out["insecure_examples"] = list(insecure)[:MAX_EXAMPLES]
    return out


def share_facts(og: dict[str, str], doc: Any) -> dict[str, Any]:
    """How the page introduces itself when somebody shares its address (Open Graph, else Twitter's tags)."""
    tw = {
        (m.get("name") or m.get("property") or "").lower(): m.get("content")
        for m in doc.iter("meta")
        if (m.get("name") or m.get("property") or "").lower().startswith("twitter:")
    }
    return {
        "title": _text(og.get("title") or tw.get("twitter:title")),
        "description": _text(og.get("description") or tw.get("twitter:description")),
        "image": any(
            (v or "").strip()
            for v in (og.get("image"), og.get("image:url"), og.get("image:secure_url"), tw.get("twitter:image"))
        ),
    }
