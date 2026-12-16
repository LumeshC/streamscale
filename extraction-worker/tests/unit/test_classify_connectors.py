from __future__ import annotations

import io
import json
import time
import zipfile

import pytest

from streamscale_extraction.classify import classify
from streamscale_extraction.connectors import PLANNED, connector_for, registry
from streamscale_extraction.connectors.base import ExtractContext, Limits, json_depth_ok
from streamscale_extraction.errors import ExtractionError
from streamscale_extraction.fetch import FetchedPayload
from tests.conftest import fixture_bytes


def payload(body: bytes, ctype: str | None = None, url: str = "https://site.example/doc", link: str | None = None):
    headers = {"content-type": ctype} if ctype else {}
    return FetchedPayload(
        url=url, final_url=url, status=200, headers=headers, content_disposition=None, body=body, link_header=link
    )


def ctx(**kw: object) -> ExtractContext:
    return ExtractContext(deadline=time.monotonic() + 30, **kw)  # type: ignore[arg-type]


def make_zip(names: list[str]) -> bytes:
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as zf:
        for n in names:
            zf.writestr(n, "<x/>")
    return buf.getvalue()


# ---------------- classification ----------------


@pytest.mark.parametrize(
    "body,ctype,url,expected",
    [
        (fixture_bytes("article.html"), "text/html; charset=utf-8", "https://s.example/a", "html"),
        (fixture_bytes("article.html"), "application/octet-stream", "https://s.example/a", "html"),
        (fixture_bytes("article.html"), None, "https://s.example/a.json", "html"),  # content beats extension
        (fixture_bytes("data.json"), "application/json", "https://s.example/x", "json"),
        (fixture_bytes("data.json"), "text/plain", "https://s.example/x", "json"),
        (fixture_bytes("page1.json"), "application/json", "https://s.example/api", "rest_api"),
        (fixture_bytes("feed.xml"), "application/rss+xml", "https://s.example/feed", "xml"),
        (fixture_bytes("table.csv"), "text/csv", "https://s.example/t", "csv"),
        (fixture_bytes("table.csv"), "text/plain", "https://s.example/t", "csv"),
        (fixture_bytes("mislabeled.pdf"), "text/html", "https://s.example/page.html", "pdf"),
        (
            make_zip(["word/document.xml", "[Content_Types].xml"]),
            "application/octet-stream",
            "https://s.example/d",
            "docx",
        ),
        (make_zip(["xl/workbook.xml"]), "application/zip", "https://s.example/d", "xlsx"),
        (make_zip(["a.txt"]), None, "https://s.example/d", "zip"),
        (b"\x89PNG\r\n\x1a\n" + b"\0" * 20, "text/html", "https://s.example/i", "image"),
    ],
)
def test_classification(body: bytes, ctype: str | None, url: str, expected: str) -> None:
    link = None
    c = classify(body, ctype, url, None, link)
    assert c.source_type == expected


def test_magic_bytes_beat_header_with_warning() -> None:
    c = classify(fixture_bytes("mislabeled.pdf"), "text/html", "https://s.example/x.html")
    assert c.source_type == "pdf" and c.content_type == "application/pdf"
    assert c.warnings[0]["code"] == "content_type_mismatch"


def test_extension_alone_is_not_decisive() -> None:
    with pytest.raises(ExtractionError) as ei:
        classify(b"\x00\x01\x02 binary junk", "application/octet-stream", "https://s.example/report.pdf")
    assert ei.value.code == "unsupported_content_type"


def test_link_header_makes_rest_api() -> None:
    c = classify(
        fixture_bytes("data.json"),
        "application/json",
        "https://s.example/x",
        None,
        '<https://s.example/x?page=2>; rel="next"',
    )
    assert c.source_type == "rest_api"


def test_registry_has_one_connector_per_type_and_planned_types_fail_clearly() -> None:
    reg = registry()
    assert set(reg) == {
        "html",
        "html_rendered",
        "json",
        "rest_api",
        "xml",
        "csv",
        "pdf",
        "docx",
        "xlsx",
        "image",
        "zip",
    }
    assert PLANNED == {}
    with pytest.raises(ExtractionError) as ei:
        connector_for("nonexistent")
    assert ei.value.code == "unsupported_content_type"


# ---------------- html ----------------


def test_html_connector() -> None:
    body = fixture_bytes("article.html")
    p = payload(body, "text/html", "https://site.example/news/article.html")
    c = classify(body, "text/html", p.final_url)
    out = connector_for("html").extract(p, c, ctx(profile="generic"))
    assert out.title == "StreamScale Fixture Article"
    assert out.text is not None
    assert "StreamScale extracts readable text" in out.text and "Second item" in out.text
    for hidden in ("must not appear", "color: red", "Navigation link", "Enable JavaScript"):
        assert hidden not in out.text
    urls = {(ln.url, ln.kind) for ln in out.links}
    assert ("https://site.example/docs/intro?ref=fixture", "anchor") in urls
    assert ("https://example.org/external", "anchor") in urls
    assert ("https://site.example/article.html", "canonical") in urls
    assert ("https://site.example/article-2.html", "next") in urls
    assert not any(u.startswith(("javascript:", "mailto:")) for u, _ in urls)
    assert out.metadata["language"] == "en" and out.metadata["detected_profile"] == "news"
    assert out.metadata["opengraph"]["type"] == "article"
    assert out.structured_data is not None and out.structured_data["jsonld"][0]["@type"] == "NewsArticle"


def test_html_auto_profile_detects_news() -> None:
    body = fixture_bytes("article.html")
    out = connector_for("html").extract(
        payload(body, "text/html"), classify(body, "text/html", "https://s.example/"), ctx(profile="auto")
    )
    assert out.profile == "news" and out.structured_data is not None
    assert out.structured_data["article"]["headline"] == "Fixture Article"


def test_html_links_capped() -> None:
    body = ("<html><body>" + "".join(f'<a href="/p{i}">p</a>' for i in range(50)) + "</body></html>").encode()
    out = connector_for("html").extract(
        payload(body, "text/html"), classify(body, "text/html", "https://s.example/"), ctx(limits=Limits(max_links=10))
    )
    assert len(out.links) == 10 and out.partial


def test_html_empty_is_parse_error() -> None:
    with pytest.raises(ExtractionError) as ei:
        connector_for("html").extract(
            payload(b"   ", "text/html"), classify(b"<html></html>", "text/html", "https://s.example/"), ctx()
        )
    assert ei.value.code == "parse_error"


# ---------------- json / rest_api ----------------


def test_json_connector() -> None:
    body = fixture_bytes("data.json")
    out = connector_for("json").extract(
        payload(body, "application/json"), classify(body, "application/json", "https://s.example/"), ctx()
    )
    assert out.structured_data is not None
    assert out.structured_data["document"]["count"] == 2
    assert out.structured_data["schema_summary"]["keys"]["items"] == "array"


def test_json_large_document_goes_to_artifact() -> None:
    body = json.dumps({"rows": ["x" * 100] * 5000}).encode()
    out = connector_for("json").extract(
        payload(body, "application/json"), classify(body, "application/json", "https://s.example/"), ctx()
    )
    assert out.structured_artifact is not None and "document" not in (out.structured_data or {})


def test_json_depth_bomb_rejected() -> None:
    bomb = ("[" * 10000 + "]" * 10000).encode()
    assert not json_depth_ok(bomb.decode(), 64)
    with pytest.raises(ExtractionError) as ei:
        connector_for("json").extract(
            payload(bomb, "application/json"), classify(b"[]", "application/json", "https://s.example/"), ctx()
        )
    assert ei.value.code == "parse_error"


def test_rest_api_follows_same_origin_pages() -> None:
    pages = {
        "https://api.example/items?page=2": b'{"items": [{"id": 3}], "next": "/items?page=3"}',
        "https://api.example/items?page=3": b'{"items": [{"id": 4}]}',
    }
    fetched: list[str] = []

    def fetch_page(url: str) -> FetchedPayload:
        fetched.append(url)
        return payload(pages[url], "application/json", url)

    body = b'{"items": [{"id": 1}, {"id": 2}], "next": "/items?page=2"}'
    p = payload(body, "application/json", "https://api.example/items")
    c = classify(body, "application/json", p.final_url)
    assert c.source_type == "rest_api"
    out = connector_for("rest_api").extract(p, c, ctx(fetch_page=fetch_page))
    sd = out.structured_data
    assert sd is not None and sd["page_count"] == 3 and sd["record_count"] == 4
    assert fetched == list(pages)
    assert [ln.kind for ln in out.links] == ["api_next", "api_next"]


def test_rest_api_cross_origin_and_page_cap() -> None:
    body = b'{"items": [1], "next": "https://other.example/items?page=2"}'
    p = payload(body, "application/json", "https://api.example/items")
    out = connector_for("rest_api").extract(
        p, classify(body, "application/json", p.final_url), ctx(fetch_page=lambda u: pytest.fail("must not fetch"))
    )
    assert any(w["code"] == "api_next_cross_origin" for w in out.warnings)

    def endless(url: str) -> FetchedPayload:
        n = int(url.rsplit("=", 1)[1])
        return payload(json.dumps({"items": [n], "next": f"/items?page={n + 1}"}).encode(), "application/json", url)

    body = b'{"items": [0], "next": "/items?page=1"}'
    out = connector_for("rest_api").extract(
        payload(body, "application/json", "https://api.example/items"),
        classify(body, "application/json", "https://api.example/items"),
        ctx(fetch_page=endless, limits=Limits(api_max_pages=3)),
    )
    assert out.partial and out.structured_data is not None and out.structured_data["page_count"] == 3


# ---------------- xml ----------------


def test_xml_rss_feed() -> None:
    body = fixture_bytes("feed.xml")
    out = connector_for("xml").extract(
        payload(body, "application/rss+xml"), classify(body, "application/rss+xml", "https://s.example/"), ctx()
    )
    sd = out.structured_data
    assert sd is not None and sd["root"] == "rss" and sd["feed"]["format"] == "rss"
    assert [i["title"] for i in sd["feed"]["items"]] == ["First post", "Second post"]
    assert out.title == "Fixture Feed" and len(out.links) == 2


@pytest.mark.parametrize("root,entry", [("urlset", "url"), ("sitemapindex", "sitemap")])
def test_xml_sitemap_links(root: str, entry: str) -> None:
    ns = "http://www.sitemaps.org/schemas/sitemap/0.9"
    locs = ["https://s.example/a", " https://s.example/b?x=1&amp;y=2 ", "javascript:alert(1)", ""]
    entries = "".join(f"<{entry}><loc>{u}</loc><lastmod>2026-01-01</lastmod></{entry}>" for u in locs)
    body = f'<?xml version="1.0"?><{root} xmlns="{ns}">{entries}</{root}>'.encode()
    url = "https://s.example/sitemap.xml"
    out = connector_for("xml").extract(payload(body, "application/xml"), classify(body, "application/xml", url), ctx())
    assert [ln.url for ln in out.links] == ["https://s.example/a", "https://s.example/b?x=1&y=2"]


@pytest.mark.parametrize("name", ["billion-laughs.xml", "xxe.xml"])
def test_xml_bombs_and_xxe_rejected(name: str) -> None:
    body = fixture_bytes(name)
    with pytest.raises(ExtractionError) as ei:
        connector_for("xml").extract(
            payload(body, "application/xml"), classify(body, "application/xml", "https://s.example/"), ctx()
        )
    assert ei.value.code == "parse_error"
    assert "root:" not in ei.value.message  # no file contents leak


# ---------------- csv ----------------


def test_csv_connector_types_and_quoting() -> None:
    body = fixture_bytes("table.csv")
    out = connector_for("csv").extract(
        payload(body, "text/csv"), classify(body, "text/csv", "https://s.example/"), ctx()
    )
    sd = out.structured_data
    assert sd is not None and sd["has_header"] and sd["row_count"] == 3
    types = {col["name"]: col["type"] for col in sd["columns"]}
    assert types == {"id": "integer", "name": "string", "price": "number", "in_stock": "boolean", "released": "date"}
    assert sd["rows"][2][1] == "Thing, large"
    assert out.structured_artifact is None


def test_csv_rows_beyond_inline_go_to_artifact_and_cap() -> None:
    body = ("a,b\n" + "".join(f"{i},{i * 2}\n" for i in range(50))).encode()
    out = connector_for("csv").extract(
        payload(body, "text/csv"),
        classify(body, "text/csv", "https://s.example/"),
        ctx(limits=Limits(csv_inline_rows=10, csv_max_rows=40)),
    )
    sd = out.structured_data
    assert sd is not None and sd["rows_inline"] == 10 and sd["row_count"] == 40 and out.partial
    assert out.structured_artifact is not None and len(out.structured_artifact.splitlines()) == 40


@pytest.mark.parametrize(
    "body",
    [
        b"<!-- a --><html><body>x</body></html>",
        b" \n<!-- a -->\n <!-- b > -- c -->\t<!DOCTYPE  html><p>x</p>",
        b"<!--\n<html>\n--><body class=a>x</body>",
        b"<!----><head><title>x</title></head>",
    ],
)
def test_html_is_recognized_after_comments(body: bytes) -> None:
    assert classify(body, None, "https://example.com/").source_type == "html"


@pytest.mark.parametrize("body", [b"<!-- <html> never closed", b"<!-- <html> --> just words"])
def test_html_inside_a_comment_does_not_count(body: bytes) -> None:
    with pytest.raises(ExtractionError, match="could not classify"):
        classify(body, None, "https://example.com/")


def test_repeated_comment_marks_do_not_hang_the_classifier() -> None:
    # A single pattern for all leading comments took 4 times longer for every 2 repetitions.
    body = b"<!--" + b"--><!--" * 1000 + b"x"
    start = time.perf_counter()
    with pytest.raises(ExtractionError, match="could not classify"):
        classify(body, None, "https://example.com/")
    assert time.perf_counter() - start < 1
