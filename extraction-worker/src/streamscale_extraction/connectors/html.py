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
from . import audit, customer, profiles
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


def _clean(s: str | None) -> str | None:
    if s is None:
        return None
    s = re.sub(r"\s+", " ", s).strip()
    return s or None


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
        product_meta: dict[str, str] = {}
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
            elif prop.startswith("article:") and prop[8:] in ("published_time", "modified_time", "section"):
                meta["article_" + prop[8:]] = content[:200]
            elif prop.startswith("product:") and len(product_meta) < 20:
                product_meta[prop[8:]] = content[:200]
        if product_meta:
            meta["product_meta"] = product_meta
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

        if ctx.audit:
            meta["audit"] = audit.page_facts(doc, base, payload.final_url)
            meta["audit"]["canonical"] = meta.get("canonical")
            meta["audit"]["customer"] = customer.customer_facts(doc, base, jsonld)
            meta["audit"]["share"] = audit.share_facts(og, doc)
        md = profiles.microdata(doc)  # before scripts/nav are dropped below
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
        if ctx.audit:
            meta["audit"]["words"] = customer.word_count(visible)
            if lead := customer.lead(visible):
                meta["audit"]["lead"] = lead

        detected = profiles.detect(jsonld, og.get("type"), {str(m.get("@type")) for m in md})
        meta["detected_profile"] = detected
        applied = detected if ctx.profile == "auto" else ctx.profile
        sd: dict[str, Any] = {}
        if jsonld:
            sd["jsonld"] = jsonld
        if md:
            sd["microdata"] = md[:20]
        if applied == "news":
            article, main = profiles.news(text, payload.final_url, jsonld, meta)
            sd["article"] = article
            if main:
                meta["visible_text_length"] = len(visible)
                out.text = main  # main content, without navigation/boilerplate
            else:
                out.warn("profile_no_data", "news profile: no main article content found; full visible text kept")
        elif applied == "ecommerce":
            product = profiles.ecommerce(jsonld, md, meta)
            if product is not None:
                sd["product"] = product
            else:
                out.warn("profile_no_data", "ecommerce profile: no schema.org Product or product meta tags found")
        out.profile = applied
        meta.pop("product_meta", None)  # only an input to the ecommerce profile
        meta["word_count"] = len((out.text or "").split())
        out.metadata = meta
        out.structured_data = sd or None
        return out


class HtmlRenderedConnector(HtmlConnector):
    """The DOM produced by the isolated renderer, extracted like static HTML."""

    name = "html_rendered"
    version = "1.0.0"
    source_types = frozenset({"html_rendered"})
