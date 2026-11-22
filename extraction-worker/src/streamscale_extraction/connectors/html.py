"""Static HTML connector (lxml; no network, no script execution)."""

from __future__ import annotations

import json
import re
from typing import Any
from urllib.parse import urljoin, urlsplit

import lxml.html
from lxml import etree

from ..classify import Classification
from ..errors import ExtractionError
from ..fetch import FetchedPayload
from .base import ConnectorOutput, ExtractContext, Link, decode_text

_DROP_TAGS = ("script", "style", "noscript", "template", "svg", "iframe", "object", "embed", "nav", "canvas")
_BLOCK_TAGS = {
    "p",
    "div",
    "section",
    "article",
    "main",
    "aside",
    "header",
    "footer",
    "li",
    "ul",
    "ol",
    "br",
    "tr",
    "table",
    "h1",
    "h2",
    "h3",
    "h4",
    "h5",
    "h6",
    "pre",
    "blockquote",
    "dd",
    "dt",
    "figcaption",
    "form",
}
_LINK_RELS = {"canonical": "canonical", "alternate": "alternate", "next": "next", "prev": "prev"}
_MAX_JSONLD_BLOCKS = 20
_MAX_JSONLD_BYTES = 1 << 20
_NEWS_TYPES = {"NewsArticle", "Article", "BlogPosting", "ReportageNewsArticle"}


def _clean(s: str | None) -> str | None:
    if s is None:
        return None
    s = re.sub(r"\s+", " ", s).strip()
    return s or None


def _types(block: Any) -> set[str]:
    out: set[str] = set()
    if isinstance(block, list):
        for b in block:
            out |= _types(b)
    elif isinstance(block, dict):
        t = block.get("@type")
        if isinstance(t, str):
            out.add(t)
        elif isinstance(t, list):
            out |= {x for x in t if isinstance(x, str)}
        if "@graph" in block:
            out |= _types(block["@graph"])
    return out


def detect_profile(jsonld: list[Any], og_type: str | None) -> str:
    types: set[str] = set()
    for b in jsonld:
        types |= _types(b)
    if types & _NEWS_TYPES or og_type == "article":
        return "news"
    if "Product" in types or og_type == "product":
        return "ecommerce"
    return "generic"


def http_link(base: str, href: str | None) -> str | None:
    if not href:
        return None
    href = href.strip()
    if href.startswith(("javascript:", "mailto:", "tel:", "data:", "#")):
        return None
    try:
        absolute = urljoin(base, href)
        p = urlsplit(absolute)
    except ValueError:
        return None
    if p.scheme not in ("http", "https") or not p.hostname or len(absolute) > 2048:
        return None
    return absolute.split("#", 1)[0]


class HtmlConnector:
    name = "html"
    version = "1.0.0"
    source_types = frozenset({"html"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        text = decode_text(payload.body, c.charset)
        if not text.strip():
            raise ExtractionError("parse_error", "empty HTML document")
        try:
            parser = lxml.html.HTMLParser(
                no_network=True, remove_comments=True, remove_pis=True, huge_tree=False, recover=True
            )
            doc = lxml.html.document_fromstring(text, parser=parser)
        except (etree.ParserError, ValueError) as exc:
            raise ExtractionError("parse_error", f"HTML could not be parsed ({type(exc).__name__})") from exc
        ctx.check_deadline()
        out = ConnectorOutput()
        base = payload.final_url
        base_el = doc.find(".//base[@href]")
        if base_el is not None:
            base = http_link(payload.final_url, base_el.get("href")) or base

        meta: dict[str, Any] = {}
        og: dict[str, str] = {}
        for m in doc.iter("meta"):
            name = (m.get("name") or "").lower()
            prop = (m.get("property") or "").lower()
            content = _clean(m.get("content"))
            if not content:
                continue
            if name in ("description", "author", "keywords", "robots", "generator"):
                meta[name] = content[:2000]
            if prop.startswith("og:") and len(og) < 50:
                og[prop[3:]] = content[:2000]
        if og:
            meta["opengraph"] = og
        lang = doc.get("lang") or doc.get("xml:lang")
        if lang:
            meta["language"] = lang[:35]

        jsonld: list[Any] = []
        for s in doc.iter("script"):
            if (s.get("type") or "").lower() == "application/ld+json" and len(jsonld) < _MAX_JSONLD_BLOCKS:
                raw = (s.text or "").strip()
                if raw and len(raw) <= _MAX_JSONLD_BYTES:
                    try:
                        jsonld.append(json.loads(raw))
                    except ValueError:
                        out.warn("jsonld_invalid", "a JSON-LD block could not be parsed")

        title_el = doc.find(".//title")
        out.title = _clean(title_el.text_content() if title_el is not None else None) or og.get("title")

        links: dict[tuple[str, str], Link] = {}
        for el in doc.iter("link"):
            rels = (el.get("rel") or "").lower().split()
            for r in rels:
                if r in _LINK_RELS:
                    u = http_link(base, el.get("href"))
                    if u:
                        if r == "canonical":
                            meta["canonical"] = u
                        links.setdefault((u, _LINK_RELS[r]), Link(u, None, r, _LINK_RELS[r]))
        for a in doc.iter("a"):
            if len(links) >= ctx.limits.max_links:
                out.warn("links_capped", f"more than {ctx.limits.max_links} links; extra links dropped")
                out.partial = True
                break
            u = http_link(base, a.get("href"))
            if u and (u, "anchor") not in links:
                t = _clean(a.text_content())
                links[(u, "anchor")] = Link(u, t[:500] if t else None, a.get("rel"), "anchor")
        out.links = list(links.values())[: ctx.limits.max_links]
        ctx.check_deadline()

        body = doc.find("body")
        root = body if body is not None else doc
        for bad in root.xpath("|".join(f".//{t}" for t in _DROP_TAGS)):
            bad.drop_tree()
        for el in root.iter():
            if isinstance(el.tag, str) and el.tag in _BLOCK_TAGS:
                el.tail = "\n" + (el.tail or "")
        lines = (re.sub(r"[ \t\r\f\v\u00a0]+", " ", ln).strip() for ln in root.text_content().split("\n"))
        visible = "\n".join(ln for ln in lines if ln)
        if len(visible.encode()) > ctx.limits.max_text_bytes:
            visible = visible.encode()[: ctx.limits.max_text_bytes].decode(errors="ignore")
            out.warn("text_truncated", "visible text exceeded the size limit")
            out.partial = True
        out.text = visible or None

        detected = detect_profile(jsonld, og.get("type"))
        requested = ctx.profile
        if requested in ("news", "ecommerce"):
            out.warn(
                "profile_unavailable", f"the {requested} profile ships in milestone 7.3; generic extraction applied"
            )
        meta["detected_profile"] = detected
        if ctx.render_mode == "always":
            out.warn("render_unavailable", "JavaScript rendering ships in milestone 7.3; static HTML extracted")
        out.profile = "generic"
        meta["word_count"] = len(visible.split())
        out.metadata = meta
        out.structured_data = {"jsonld": jsonld} if jsonld else None
        return out
