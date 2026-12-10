"""Extraction profiles for HTML (milestone 7.3).

news:      main-content text via trafilatura; article fields from JSON-LD first,
           then meta tags, then trafilatura's metadata.
ecommerce: schema.org Product/Offer from JSON-LD, then microdata, then OpenGraph
           product:* tags. Only what the public page serves in markup: no hidden API
           calls, no cart or login flows, no pagination crawling."""

from __future__ import annotations

import json
from typing import Any

NEWS_TYPES = {"NewsArticle", "Article", "BlogPosting", "ReportageNewsArticle"}


def _iter_nodes(block: Any) -> list[dict[str, Any]]:
    out: list[dict[str, Any]] = []
    if isinstance(block, list):
        for b in block:
            out.extend(_iter_nodes(b))
    elif isinstance(block, dict):
        out.append(block)
        if isinstance(block.get("@graph"), list):
            out.extend(_iter_nodes(block["@graph"]))
    return out


def _types(node: dict[str, Any]) -> set[str]:
    t = node.get("@type")
    if isinstance(t, str):
        return {t}
    if isinstance(t, list):
        return {x for x in t if isinstance(x, str)}
    return set()


def _first(nodes: list[dict[str, Any]], wanted: set[str]) -> dict[str, Any] | None:
    return next((n for n in nodes if _types(n) & wanted), None)


def _s(v: Any, limit: int = 2000) -> str | None:
    if isinstance(v, str):
        v = v.strip()
        return v[:limit] or None
    if isinstance(v, int | float) and not isinstance(v, bool):
        return str(v)
    if isinstance(v, dict):
        return _s(v.get("name") or v.get("@value") or v.get("url"), limit)
    return None


def _names(v: Any) -> list[str]:
    items = v if isinstance(v, list) else [v]
    return [n for n in (_s(i, 200) for i in items) if n][:20]


def _urls(v: Any) -> list[str]:
    items = v if isinstance(v, list) else [v]
    out = []
    for i in items:
        u = i.get("url") if isinstance(i, dict) else i
        if isinstance(u, str) and u.startswith(("http://", "https://")) and len(u) <= 2048:
            out.append(u)
    return out[:20]


def detect(jsonld: list[Any], og_type: str | None, microdata_types: set[str]) -> str:
    nodes = _iter_nodes(jsonld)
    types: set[str] = set()
    for n in nodes:
        types |= _types(n)
    if types & NEWS_TYPES or og_type == "article":
        return "news"
    if "Product" in types or "Product" in microdata_types or og_type in ("product", "og:product"):
        return "ecommerce"
    return "generic"


def news(html: str, url: str, jsonld: list[Any], meta: dict[str, Any]) -> tuple[dict[str, Any], str | None]:
    """Returns (article fields, main text or None)."""
    import trafilatura

    main = None
    tmeta: dict[str, Any] = {}
    try:
        raw = trafilatura.extract(
            html,
            url=url,
            output_format="json",
            with_metadata=True,
            include_comments=False,
            include_tables=True,
            favor_precision=True,
        )
        if raw:
            tmeta = json.loads(raw)
            main = (tmeta.get("text") or "").strip() or None
    except Exception:  # noqa: BLE001 - extraction quality issue, not a failure of the source
        tmeta = {}
    node = _first(_iter_nodes(jsonld), NEWS_TYPES) or {}
    og = meta.get("opengraph", {})
    article = {
        "headline": _s(node.get("headline")) or _s(og.get("title")) or _s(tmeta.get("title")),
        "author": _names(node.get("author"))
        or ([meta["author"]] if meta.get("author") else [])
        or _names(tmeta.get("author")),
        "published_at": _s(node.get("datePublished"))
        or _s(meta.get("article_published_time"))
        or _s(tmeta.get("date")),
        "modified_at": _s(node.get("dateModified")) or _s(meta.get("article_modified_time")),
        "section": _s(node.get("articleSection")) or _s(meta.get("article_section")),
        "publisher": _s(node.get("publisher")) or _s(og.get("site_name")) or _s(tmeta.get("sitename")),
        "language": _s(node.get("inLanguage")) or meta.get("language"),
        "description": _s(node.get("description")) or meta.get("description"),
        "word_count": len(main.split()) if main else 0,
    }
    return article, main


def _offer(o: dict[str, Any]) -> dict[str, Any]:
    avail = _s(o.get("availability"))
    if avail and "/" in avail:
        avail = avail.rsplit("/", 1)[-1]  # https://schema.org/InStock -> InStock
    seller = o.get("seller")
    return {
        "price": _s(o.get("price") or o.get("lowPrice")),
        "currency": _s(o.get("priceCurrency")),
        "availability": avail,
        "url": next(iter(_urls(o.get("url"))), None),
        "seller": _s(seller),
    }


def ecommerce(jsonld: list[Any], microdata: list[dict[str, Any]], meta: dict[str, Any]) -> dict[str, Any] | None:
    node = _first(_iter_nodes(jsonld), {"Product"}) or next((m for m in microdata if "Product" in _types(m)), None)
    og = meta.get("opengraph", {})
    product_meta = meta.get("product_meta", {})
    if node is None and not product_meta and og.get("type") not in ("product", "og:product"):
        return None
    node = node or {}
    offers_raw = node.get("offers")
    offers_list = offers_raw if isinstance(offers_raw, list) else [offers_raw] if isinstance(offers_raw, dict) else []
    offers = [_offer(o) for o in offers_list if isinstance(o, dict)][:20]
    if not offers and (product_meta.get("price:amount") or product_meta.get("price.amount")):
        offers = [
            {
                "price": product_meta.get("price:amount") or product_meta.get("price.amount"),
                "currency": product_meta.get("price:currency") or product_meta.get("price.currency"),
                "availability": product_meta.get("availability"),
                "url": None,
                "seller": None,
            }
        ]
    rating = node.get("aggregateRating") if isinstance(node.get("aggregateRating"), dict) else {}
    return {
        "name": _s(node.get("name")) or _s(og.get("title")),
        "sku": _s(node.get("sku")),
        "gtin": _s(node.get("gtin13") or node.get("gtin12") or node.get("gtin8") or node.get("gtin")),
        "mpn": _s(node.get("mpn")),
        "brand": _s(node.get("brand")),
        "description": _s(node.get("description")) or meta.get("description"),
        "images": _urls(node.get("image")) or _urls(og.get("image")),
        "offers": offers,
        "aggregate_rating": {
            "value": _s(rating.get("ratingValue")),
            "count": _s(rating.get("reviewCount") or rating.get("ratingCount")),
        }
        if rating
        else None,
    }


def microdata(doc: Any, limit: int = 50) -> list[dict[str, Any]]:
    """Minimal schema.org microdata: top-level itemscopes with their direct itemprops (and nested Offer)."""
    out: list[dict[str, Any]] = []

    def props(scope: Any, depth: int) -> dict[str, Any]:
        d: dict[str, Any] = {"@type": (scope.get("itemtype") or "").rstrip("/").rsplit("/", 1)[-1]}
        for el in scope.iterdescendants():
            # only properties belonging to this scope (not to a nested itemscope)
            owner = next((a for a in el.iterancestors() if a.get("itemscope") is not None), None)
            if owner is not scope or not el.get("itemprop"):
                continue
            name = el.get("itemprop")
            if el.get("itemscope") is not None and depth < 2:
                val: Any = props(el, depth + 1)
            else:
                val = el.get("content") or el.get("href") or el.get("src") or (el.text_content() or "").strip()
            d.setdefault(name, val)
        return d

    for scope in doc.xpath("//*[@itemscope and not(@itemprop)]")[:limit]:
        out.append(props(scope, 0))
    return out
