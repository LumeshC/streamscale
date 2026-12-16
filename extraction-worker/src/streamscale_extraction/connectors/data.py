"""JSON, REST API, XML and CSV connectors."""

from __future__ import annotations

import csv
import datetime as dt
import io
import json
import re
from typing import Any
from urllib.parse import urljoin

from defusedxml import DefusedXmlException
from defusedxml import ElementTree as DET

from ..classify import Classification, has_next_page
from ..clean import clean
from ..errors import ExtractionError
from ..fetch import FetchedPayload
from ..urlpolicy import same_origin
from .base import ConnectorOutput, ExtractContext, Link, decode_text, json_depth_ok, schema_summary


def _load_json(body: bytes, charset: str | None, ctx: ExtractContext, out: ConnectorOutput) -> Any:
    text = decode_text(body, charset)
    if not json_depth_ok(text, ctx.limits.json_max_depth):
        raise ExtractionError("parse_error", f"JSON nesting exceeds depth {ctx.limits.json_max_depth}")
    try:
        doc = json.loads(text)
    except ValueError as exc:
        raise ExtractionError("parse_error", "invalid JSON document") from exc
    # Cleaned here, not only before saving, so the structured artifact is valid JSON too.
    doc, changed = clean(doc)
    if changed:
        out.warn_cleaned()
    return doc


def _inline_or_artifact(out: ConnectorOutput, key: str, value: Any, ctx: ExtractContext) -> None:
    raw = json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode()
    sd = out.structured_data if out.structured_data is not None else {}
    if len(raw) <= ctx.limits.inline_structured_bytes:
        sd[key] = value
    else:
        out.structured_artifact = raw
        sd[f"{key}_artifact"] = "structured"
        out.warn("structured_data_external", f"{key} is larger than the inline limit; see the structured artifact")
    out.structured_data = sd


class JsonConnector:
    name = "json"
    version = "1.0.0"
    source_types = frozenset({"json"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        out = ConnectorOutput()
        doc = _load_json(payload.body, c.charset, ctx, out)
        out.structured_data = {"schema_summary": schema_summary(doc)}
        _inline_or_artifact(out, "document", doc, ctx)
        return out


def _next_url(doc: Any, link_header: str | None, base: str) -> str | None:
    if link_header:
        for part in link_header.split(","):
            m = re.match(r"\s*<([^>]+)>\s*;(.*)", part)
            if m and re.search(r'rel="?next"?', m.group(2), re.I):
                return urljoin(base, m.group(1).strip())
    if isinstance(doc, dict):
        for key in ("next", "next_url"):
            v = doc.get(key)
            if isinstance(v, str) and v:
                return urljoin(base, v)
        links = doc.get("links")
        if isinstance(links, dict):
            v = links.get("next")
            if isinstance(v, dict):
                v = v.get("href")
            if isinstance(v, str) and v:
                return urljoin(base, v)
    return None


def _record_count(doc: Any) -> int:
    if isinstance(doc, list):
        return len(doc)
    if isinstance(doc, dict):
        return sum(len(v) for v in doc.values() if isinstance(v, list))
    return 0


class RestApiConnector:
    """Paginated JSON APIs: follows rel=next (same origin only, bounded pages)."""

    name = "rest_api"
    version = "1.0.0"
    source_types = frozenset({"rest_api"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        out = ConnectorOutput()
        pages: list[dict[str, Any]] = []
        doc = _load_json(payload.body, c.charset, ctx, out)
        url, link_header = payload.final_url, payload.link_header
        seen = {url}
        records = 0
        while True:
            pages.append({"url": url, "document": doc})
            records += _record_count(doc)
            nxt = _next_url(doc, link_header, url)
            if not nxt:
                break
            out.links.append(Link(nxt, None, "next", "api_next"))
            if len(pages) >= ctx.limits.api_max_pages:
                out.warn("api_pages_capped", f"stopped after {ctx.limits.api_max_pages} pages")
                out.partial = True
                break
            if not same_origin(payload.final_url, nxt):
                out.warn("api_next_cross_origin", "next page is on another origin; not followed")
                break
            if nxt in seen or ctx.fetch_page is None:
                break
            seen.add(nxt)
            ctx.check_deadline()
            try:
                page = ctx.fetch_page(nxt)
            except ExtractionError as exc:
                # The first page succeeded; a failing later page makes the result partial.
                out.warn("api_page_failed", f"page {len(pages) + 1} failed ({exc.code})")
                out.partial = True
                break
            doc = _load_json(page.body, None, ctx, out)
            url, link_header = page.final_url, page.link_header
        out.structured_data = {
            "page_count": len(pages),
            "record_count": records,
            "schema_summary": schema_summary(pages[0]["document"]),
        }
        _inline_or_artifact(out, "pages", pages, ctx)
        out.metadata["has_more"] = bool(has_next_page(doc, link_header)) and out.partial
        return out


def _local(tag: str) -> str:
    return tag.rsplit("}", 1)[-1] if tag.startswith("{") else tag


def _is_http(url: str) -> bool:
    return url.startswith(("http://", "https://")) and len(url) <= 2048


class XmlConnector:
    """XML via defusedxml: no DTDs, no entity expansion, no external access."""

    name = "xml"
    version = "1.0.0"
    source_types = frozenset({"xml"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        try:
            root = DET.fromstring(payload.body, forbid_dtd=True, forbid_entities=True, forbid_external=True)
        except DefusedXmlException as exc:
            raise ExtractionError("parse_error", f"unsafe XML rejected ({type(exc).__name__})") from exc
        except DET.ParseError as exc:
            raise ExtractionError("parse_error", "invalid XML document") from exc
        out = ConnectorOutput()
        nodes = 0
        namespaces: set[str] = set()
        texts: list[str] = []

        def conv(el: Any, depth: int) -> Any:
            nonlocal nodes
            nodes += 1
            if nodes > ctx.limits.xml_max_nodes or depth > ctx.limits.json_max_depth:
                raise ExtractionError("parse_error", "XML document exceeds node or depth limits")
            if el.tag.startswith("{"):
                namespaces.add(el.tag[1:].split("}", 1)[0])
            d: dict[str, Any] = {f"@{_local(k)}": v for k, v in el.attrib.items()}
            txt = (el.text or "").strip()
            if txt:
                texts.append(txt)
            for child in el:
                key = _local(child.tag)
                val = conv(child, depth + 1)
                if key in d:
                    if not isinstance(d[key], list):
                        d[key] = [d[key]]
                    d[key].append(val)
                else:
                    d[key] = val
            if txt:
                if not d:
                    return txt
                d["#text"] = txt
            return d

        document = {_local(root.tag): conv(root, 0)}
        ctx.check_deadline()
        root_name = _local(root.tag)
        sd: dict[str, Any] = {"root": root_name, "namespaces": sorted(namespaces)}
        feed = self._feed(root, root_name)
        if feed is not None:
            sd["feed"] = feed
            out.title = feed.get("title")
            for item in feed["items"][: ctx.limits.max_links]:
                if item.get("link"):
                    out.links.append(Link(item["link"], item.get("title"), None, "anchor"))
        if root_name in ("urlset", "sitemapindex"):  # sitemaps.org: one <loc> per entry
            locs = [(ch.text or "").strip() for e in root for ch in e if _local(ch.tag) == "loc"]
            if len(locs) > ctx.limits.max_links:
                out.warn("links_capped", f"more than {ctx.limits.max_links} links; extra links dropped")
            out.links.extend(Link(u, None, None, "anchor") for u in locs[: ctx.limits.max_links] if _is_http(u))
        out.structured_data = sd
        _inline_or_artifact(out, "document", document, ctx)
        text = "\n".join(texts)
        out.text = text[: ctx.limits.max_text_bytes] or None
        return out

    @staticmethod
    def _feed(root: Any, name: str) -> dict[str, Any] | None:
        def child_text(el: Any, local: str) -> str | None:
            for ch in el:
                if _local(ch.tag) == local:
                    return (ch.text or "").strip() or None
            return None

        if name == "rss":
            channel = next((ch for ch in root if _local(ch.tag) == "channel"), None)
            if channel is None:
                return None
            items = [
                {"title": child_text(i, "title"), "link": child_text(i, "link"), "published": child_text(i, "pubDate")}
                for i in channel
                if _local(i.tag) == "item"
            ]
            return {"format": "rss", "title": child_text(channel, "title"), "items": items}
        if name == "feed":
            items = []
            for e in root:
                if _local(e.tag) != "entry":
                    continue
                link = next((ch.get("href") for ch in e if _local(ch.tag) == "link" and ch.get("href")), None)
                items.append(
                    {
                        "title": child_text(e, "title"),
                        "link": link,
                        "published": child_text(e, "published") or child_text(e, "updated"),
                    }
                )
            return {"format": "atom", "title": child_text(root, "title"), "items": items}
        return None


_INT = re.compile(r"^[+-]?\d+$")
_FLOAT = re.compile(r"^[+-]?(\d+\.\d*|\.\d+|\d+)([eE][+-]?\d+)?$")


def _infer(values: list[str]) -> str:
    vals = [v.strip() for v in values if v.strip()]
    if not vals:
        return "string"
    if all(_INT.match(v) for v in vals):
        return "integer"
    if all(_FLOAT.match(v) for v in vals):
        return "number"
    if all(v.lower() in ("true", "false", "yes", "no") for v in vals):
        return "boolean"
    try:
        for v in vals:
            dt.date.fromisoformat(v[:10])
        return "date"
    except ValueError:
        return "string"


class CsvConnector:
    name = "csv"
    version = "1.0.0"
    source_types = frozenset({"csv"})

    def supports(self, c: Classification) -> bool:
        return c.source_type in self.source_types

    def extract(self, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> ConnectorOutput:
        text, cleaned = clean(decode_text(payload.body, c.charset))
        sample = text[:16384]
        sniffer = csv.Sniffer()
        try:
            dialect: type[csv.Dialect] | csv.Dialect = sniffer.sniff(sample, delimiters=",;\t|")
        except csv.Error:
            dialect = csv.excel
        try:
            has_header = sniffer.has_header(sample)
        except csv.Error:
            has_header = True
        csv.field_size_limit(1 << 20)
        reader = csv.reader(io.StringIO(text), dialect)
        out = ConnectorOutput()
        if cleaned:
            out.warn_cleaned()
        header: list[str] | None = None
        inline: list[list[str]] = []
        jsonl = io.StringIO()
        rows = 0
        try:
            for i, row in enumerate(reader):
                if i == 0 and has_header:
                    header = [h.strip() for h in row]
                    continue
                rows += 1
                if rows > ctx.limits.csv_max_rows:
                    rows -= 1
                    out.warn("rows_capped", f"stopped after {ctx.limits.csv_max_rows} rows")
                    out.partial = True
                    break
                if len(inline) < ctx.limits.csv_inline_rows:
                    inline.append(row)
                jsonl.write(json.dumps(row, ensure_ascii=False))
                jsonl.write("\n")
                if rows % 10000 == 0:
                    ctx.check_deadline()
        except csv.Error as exc:
            raise ExtractionError("parse_error", f"malformed CSV at row {rows + 1}") from exc
        width = max([len(header or [])] + [len(r) for r in inline]) if (header or inline) else 0
        names = header or [f"column_{i + 1}" for i in range(width)]
        columns = [
            {
                "name": names[i] if i < len(names) else f"column_{i + 1}",
                "type": _infer([r[i] for r in inline if i < len(r)]),
            }
            for i in range(width)
        ]
        delim = getattr(dialect, "delimiter", ",")
        out.structured_data = {
            "dialect": {"delimiter": delim, "quotechar": getattr(dialect, "quotechar", '"')},
            "has_header": header is not None,
            "columns": columns,
            "row_count": rows,
            "rows": inline,
            "rows_inline": len(inline),
        }
        if rows > len(inline):
            out.structured_artifact = jsonl.getvalue().encode()
            out.structured_data["rows_artifact"] = "structured"
        out.metadata = {"row_count": rows, "column_count": width}
        return out
