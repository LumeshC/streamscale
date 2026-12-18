"""Phase 13.2: facts about a page for a website report."""

from __future__ import annotations

import json

import httpx
import lxml.html
import pytest

from streamscale_extraction import contract
from streamscale_extraction.connectors.audit import has_noindex, page_facts
from tests.conftest import Harness, Site, job_message
from tests.unit.test_worker import incoming, setup_source

URL = "https://site.example/article"


def facts(html: str, url: str = URL) -> dict[str, object]:
    return page_facts(lxml.html.document_fromstring(html), url, url)


def test_bare_page() -> None:
    f = facts("<html><body><p>text</p></body></html>")
    assert f["title"] is None and f["description"] is None and f["h1"] == 0 and "heading" not in f
    assert not (f["lang"] or f["viewport"] or f["noindex"]) and f["images"] == 0 and f["insecure_content"] == 0


def test_complete_page() -> None:
    f = facts(
        '<html lang="en"><head><title> A\n title </title><meta name="Description" content="About">'
        '<meta name="viewport" content="width=device-width"><meta name="referrer" content="no-referrer">'
        '<meta http-equiv="Content-Security-Policy" content="default-src \'self\'"></head>'
        '<body><nav><h1>One</h1></nav><h1>Two</h1><img src="a" alt=""><img src="b"><img src="c" role="presentation">'
        "<svg><title>icon</title></svg></body></html>"
    )
    assert f["title"] == "A title" and f["description"] == "About" and f["h1"] == 2 and f["heading"] == "One"
    assert f["lang"] and f["viewport"] and f["meta_csp"] and f["meta_referrer"]
    assert f["images"] == 2 and f["images_without_alt"] == 1


@pytest.mark.parametrize(
    "value,want",
    [
        ("noindex", True),
        ("NoIndex, follow", True),
        ("none", True),
        ("googlebot: noindex", True),
        ("max-snippet: 10, noindex", True),
        ("index, follow", False),
        ("max-image-preview: none, index", False),
        ("", False),
        (None, False),
    ],
)
def test_noindex(value: str | None, want: bool) -> None:
    assert has_noindex(value) is want


def test_insecure_content_only_counts_what_the_page_loads() -> None:
    html = (
        '<html><head><link rel="stylesheet" href="http://cdn.example/a.css"><link rel="canonical" href="http://site.example/">'
        '</head><body><a href="http://other.example/">a link is fine</a>'
        '<script src="http://u:p@cdn.example/x.js?key=1"></script>'
        '<img src="/ok.png" srcset="http://cdn.example/1.png 1x, https://cdn.example/2.png 2x">'
        '<img src="//cdn.example/3.png">'
        '<form action="http://site.example/login"></form><img src="http://[bad"></body></html>'
    )
    f = facts(html)
    assert f["insecure_content"] == 4
    examples = f["insecure_examples"]
    assert isinstance(examples, list) and len(examples) == 3
    assert not any("key=1" in e or "u:p" in e for e in examples)
    assert facts(html, "http://site.example/article")["insecure_content"] == 0


def test_worker_records_facts_only_for_reports(site: Site, harness: Harness) -> None:
    class Tls:
        def getpeercert(self) -> dict[str, str]:
            return {"notAfter": "Jan  5 09:34:43 2027 GMT"}

    class Stream:
        def get_extra_info(self, name: str) -> object:
            return Tls() if name == "ssl_object" else None

    html = "<html><head><title>T</title></head><body><p>" + "words and more " * 30 + "</p></body></html>"
    site.routes[URL] = lambda _r: httpx.Response(302, headers={"location": "/final"})
    site.routes["https://site.example/final"] = lambda _r: httpx.Response(
        200,
        text=html,
        headers={
            "content-type": "text/html",
            "x-robots-tag": "noindex",
            "strict-transport-security": "max-age=1" + "0" * 400,
            "set-cookie": "session=secret",
        },
        extensions={"network_stream": Stream()},
    )
    for credential in ("k1", contract.SITE_REPORT_CREDENTIAL):
        doc = job_message(URL, api_key_id=credential)
        setup_source(harness, doc)
        harness.worker.handle(incoming(doc))
        key = next(k for k in harness.store.objects if doc["source_id"] in k and k.endswith("result.json"))
        raw = harness.store.objects[key][0].decode()
        assert "secret" not in raw
        meta = json.loads(raw)["metadata"]
        if credential == "k1":
            assert "audit" not in meta
            continue
        a = meta["audit"]
        assert a["title"] == "T" and a["noindex"] is True and a["redirects"] == 1 and a["bytes"] == len(html)
        assert a["tls_expires_at"] == 1799141683 and set(a["headers"]) == {"x-robots-tag", "strict-transport-security"}
        assert len(a["headers"]["strict-transport-security"]) == 200


def test_worker_records_what_customers_look_for(site: Site, harness: Harness) -> None:
    html = (
        '<html lang="en"><head><meta property="og:title" content="Boats">'
        '<meta name="twitter:image" content="/b.png"></head>'
        "<body><nav><a href='/contact'>Contact</a> Phone: 030 1234567</nav><p>"
        + "We have the boats and this is all you need to know. " * 5
        + "</p></body></html>"
    )
    site.add(URL, html.encode(), headers={"content-type": "text/html"})
    doc = job_message(URL, api_key_id=contract.SITE_REPORT_CREDENTIAL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    result = json.loads(next(v for k, v in harness.store.objects.items() if k.endswith("result.json"))[0])
    a = result["metadata"]["audit"]
    assert a["customer"]["has"] == ["phone"] and a["customer"]["links"] == {"contact": "https://site.example/contact"}
    assert a["customer"]["words_known"] and a["words"] == 60 and "1234567" not in json.dumps(a)
    assert a["share"] == {"title": "Boats", "description": None, "image": True}
    assert a["lead"].startswith("We have the boats") and len(a["lead"]) <= 300


def test_heading_skips_empty_ones_and_hides_numbers() -> None:
    f = facts("<html><body><h1> </h1><h1>Bakery, Tel: 030 / 123 45 67</h1></body></html>")
    assert f["heading"] == "Bakery, [telephone]"
