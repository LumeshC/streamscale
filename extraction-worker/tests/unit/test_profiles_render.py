from __future__ import annotations

import json
import time
from typing import Any

import httpx
import pytest

from streamscale_extraction import contract
from streamscale_extraction.classify import classify
from streamscale_extraction.connectors import connector_for
from streamscale_extraction.connectors.base import ExtractContext
from streamscale_extraction.errors import ExtractionError
from streamscale_extraction.fetch import FetchedPayload
from streamscale_extraction.render import RendererClient, needs_render
from streamscale_extraction.worker import Incoming
from tests.conftest import Harness, Site, fixture_bytes, job_message


def html(name: str, profile: str = "auto", url: str = "https://site.example/page"):
    body = fixture_bytes(name)
    c = classify(body, "text/html", url)
    p = FetchedPayload(url=url, final_url=url, status=200, headers={}, content_disposition=None, body=body)
    return connector_for("html").extract(p, c, ExtractContext(deadline=time.monotonic() + 30, profile=profile))


# ---------------- profiles ----------------


def test_news_profile() -> None:
    out = html("news.html")
    assert out.profile == "news"
    a = out.structured_data["article"]  # type: ignore[index]
    assert a["headline"] == "Rivers Rise After Record Rain"
    assert a["author"] == ["Grace Reporter", "Alan Editor"]
    assert a["published_at"] == "2026-11-03T08:00:00Z" and a["modified_at"] == "2026-11-03T10:30:00Z"
    assert (a["section"], a["publisher"], a["language"]) == ("Weather", "Fixture Times", "en")
    assert out.text and "Record rainfall over the weekend" in out.text
    for boilerplate in ("Subscribe now", "Celebrity cooking", "Cookie settings"):
        assert boilerplate not in out.text
    assert out.metadata["visible_text_length"] > len(out.text) * 0.5


def test_generic_profile_keeps_visible_text() -> None:
    out = html("news.html", profile="generic")
    assert out.profile == "generic" and "article" not in (out.structured_data or {})
    assert out.text and "Subscribe now" in out.text  # generic = all visible text


def test_ecommerce_jsonld() -> None:
    out = html("product.html")
    assert out.profile == "ecommerce"
    p = out.structured_data["product"]  # type: ignore[index]
    assert (p["name"], p["sku"], p["gtin"], p["mpn"], p["brand"]) == (
        "Trail Runner 2",
        "TR2-42",
        "4006381333931",
        "925872",
        "FixtureFeet",
    )
    assert p["images"] == ["https://shop.example/img/tr2-front.jpg", "https://shop.example/img/tr2-side.jpg"]
    assert p["offers"] == [
        {
            "price": "119.99",
            "currency": "EUR",
            "availability": "InStock",
            "url": "https://shop.example/tr2",
            "seller": "Fixture Shop",
        }
    ]
    assert p["aggregate_rating"] == {"value": "4.6", "count": "89"}
    assert "product_meta" not in out.metadata


def test_ecommerce_microdata_and_opengraph() -> None:
    out = html("product-microdata.html")
    assert out.profile == "ecommerce"
    p = out.structured_data["product"]  # type: ignore[index]
    assert p["name"] == "Desk Lamp" and p["sku"] == "LAMP-1"
    assert p["offers"][0]["price"] == "39.00" and p["offers"][0]["currency"] == "USD"
    assert p["offers"][0]["availability"] == "OutOfStock"


def test_requested_profile_without_data_warns() -> None:
    out = html("product.html", profile="news")
    assert out.profile == "news"
    out = html("news.html", profile="ecommerce")
    assert out.profile == "ecommerce" and any(w["code"] == "profile_no_data" for w in out.warnings)


# ---------------- render heuristic ----------------


def test_needs_render() -> None:
    spa = fixture_bytes("spa.html")
    assert needs_render(spa, "")
    assert not needs_render(fixture_bytes("article.html"), "short")  # no external script / mount point
    assert not needs_render(spa, "x" * 300)  # enough static text already
    assert not needs_render(b'<html><div id="root"></div></html>', "")  # no <script src>
    assert needs_render(b'<html><script src="/a.js"></script><noscript>Please enable JavaScript</noscript>', "")


# ---------------- renderer client ----------------


def client(handler: Any) -> RendererClient:
    return RendererClient("http://renderer.invalid:8085", 30_000, 1_000_000, transport=httpx.MockTransport(handler))


def test_renderer_client_ok() -> None:
    def ok(req: httpx.Request) -> httpx.Response:
        body = json.loads(req.content)
        assert body == {"url": "https://a.example/", "timeout_ms": 30_000, "max_html_bytes": 1_000_000}
        return httpx.Response(
            200,
            json={
                "final_url": "https://a.example/",
                "status": 200,
                "title": "T",
                "html": "<p>hi</p>",
                "redirect_chain": [],
                "render_ms": 12,
                "blocked_requests": 3,
            },
        )

    r = client(ok).render("https://a.example/")
    assert (r.html, r.render_ms, r.blocked_requests) == ("<p>hi</p>", 12, 3)


@pytest.mark.parametrize(
    "status,body,code,cls",
    [
        (504, {"error": "render_timeout"}, "render_timeout", "transient"),
        (403, {"error": "blocked_destination"}, "blocked_destination", "permanent"),
        (424, {"error": "http_404"}, "http_404", "permanent"),
        (503, {"error": "render_busy"}, "render_failed", "transient"),
        (500, {"error": "weird"}, "render_failed", "transient"),
    ],
)
def test_renderer_client_errors(status: int, body: dict[str, str], code: str, cls: str) -> None:
    with pytest.raises(ExtractionError) as ei:
        client(lambda _r: httpx.Response(status, json=body)).render("https://a.example/")
    assert (ei.value.code, ei.value.error_class) == (code, cls)


def test_renderer_client_unreachable_and_bad_json() -> None:
    def down(_r: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused")

    with pytest.raises(ExtractionError) as ei:
        client(down).render("https://a.example/")
    assert ei.value.code == "render_failed" and ei.value.retryable
    with pytest.raises(ExtractionError) as ei:
        client(lambda _r: httpx.Response(200, content=b"<html>")).render("https://a.example/")
    assert ei.value.code == "render_failed"


PHONE = {
    "ttfb_ms": 600,
    "lcp_ms": 2400,
    "cls": 0,
    "bytes": 5,
    "lcp_image": None,
    "load_ms": "soon",
    "surprise": 1,
    "incomplete": False,
    "requests": True,
    "bytes_by_type": {"image": 5},
}


def measured(_r: httpx.Request) -> httpx.Response:
    return httpx.Response(200, json={"phone": PHONE, "desktop": {"error_code": "render_timeout"}})


def test_measurement_keeps_known_values_only() -> None:
    want = {"ttfb_ms": 600, "lcp_ms": 2400, "cls": 0.0, "bytes": 5, "incomplete": False, "bytes_by_type": {"image": 5}}
    assert client(measured).measure("https://a.example/") == {
        "phone": want,
        "desktop": {"error_code": "render_timeout"},
    }
    for answer in ([], {"phone": 1}):
        with pytest.raises(ExtractionError) as ei:
            client(lambda _r, a=answer: httpx.Response(200, json=a)).measure("https://a.example/")
        assert ei.value.code == "render_failed"


@pytest.mark.parametrize(
    "credential,content_type,answer,want",
    [
        (contract.SITE_REPORT_CREDENTIAL, "text/html", measured, "succeeded"),
        (contract.SITE_REPORT_CREDENTIAL, "application/pdf", measured, "failed"),
        (
            contract.SITE_REPORT_CREDENTIAL,
            "text/html",
            lambda _r: httpx.Response(424, json={"error": "http_404"}),
            "failed",
        ),
        ("k1", "text/html", measured, "content"),  # nobody else can ask for it
    ],
)
def test_worker_measures_for_reports(site: Site, credential: str, content_type: str, answer: Any, want: str) -> None:
    body = fixture_bytes("article.html") if content_type == "text/html" else b"%PDF-1.4 nothing"
    site.add(SPA_URL, body, headers={"content-type": content_type})
    h = Harness(site)
    paths: list[str] = []

    def handler(r: httpx.Request) -> httpx.Response:
        paths.append(r.url.path)
        out: httpx.Response = answer(r)
        return out

    h.worker.renderer = client(handler)
    doc = job_message(SPA_URL, api_key_id=credential)
    doc["options"]["measure"] = True
    h.db.add_source(doc["source_id"], max_attempts=1)
    h.worker.handle(Incoming("extraction.jobs", 0, 1, doc["source_id"], json.dumps(doc).encode()))
    status = h.db.sources[doc["source_id"]]["status"]
    if want == "failed":
        assert status == "failed"
        return
    assert status == "succeeded"
    meta = json.loads(next(v for k, v in h.store.objects.items() if k.endswith("result.json"))[0])["metadata"]
    if want == "content":
        assert paths == [] and "audit" not in meta
    else:
        assert paths == ["/measure"] and meta["audit"]["browser"]["phone"]["lcp_ms"] == 2400


# ---------------- worker render paths ----------------

SPA_URL = "https://app.example/dashboard"
RENDERED = (
    "<html><head><title>StreamScale SPA Fixture</title></head><body><div id='root'><h1>Rendered Dashboard</h1>"
    "<p>This paragraph was inserted by JavaScript in the isolated renderer and is long enough.</p></div></body></html>"
)


def spa_harness(site: Site, handler: Any) -> Harness:
    site.add(SPA_URL, fixture_bytes("spa.html"), headers={"content-type": "text/html"})
    h = Harness(site)
    h.worker.renderer = client(handler)
    return h


def rendered_ok(_r: httpx.Request) -> httpx.Response:
    return httpx.Response(
        200,
        json={
            "final_url": SPA_URL,
            "status": 200,
            "title": "StreamScale SPA Fixture",
            "html": RENDERED,
            "redirect_chain": [],
            "render_ms": 40,
            "blocked_requests": 2,
        },
    )


def run_job(h: Harness, render: str) -> dict[str, Any]:
    doc = job_message(SPA_URL)
    doc["render_mode"] = render
    h.db.add_source(doc["source_id"])
    from tests.unit.test_worker import incoming

    h.worker.handle(incoming(doc))
    return doc


def stored_result(h: Harness) -> dict[str, Any]:
    raw = next(v for k, v in h.store.objects.items() if k.endswith("result.json"))[0]
    out: dict[str, Any] = json.loads(raw)
    return out


def test_auto_renders_client_side_page(site: Site) -> None:
    h = spa_harness(site, rendered_ok)
    run_job(h, "auto")
    res = stored_result(h)
    assert res["source_type"] == "html_rendered" and res["connector_name"] == "html_rendered"
    assert "Rendered Dashboard" in res["extracted_text"] and res["title"] == "StreamScale SPA Fixture"
    assert res["metadata"]["rendered"] is True and res["metadata"]["blocked_requests"] == 2
    assert res["metadata"]["static_content_hash"].startswith("sha256:")
    assert h.producer.docs("extraction.completed")[0]["source_type"] == "html_rendered"


def test_never_mode_does_not_render(site: Site) -> None:
    calls: list[int] = []

    def counting(r: httpx.Request) -> httpx.Response:
        calls.append(1)
        return rendered_ok(r)

    h = spa_harness(site, counting)
    run_job(h, "never")
    assert calls == [] and stored_result(h)["source_type"] == "html"


def test_auto_falls_back_to_static_when_render_fails(site: Site) -> None:
    h = spa_harness(site, lambda _r: httpx.Response(504, json={"error": "render_timeout"}))
    run_job(h, "auto")
    res = stored_result(h)
    assert res["source_type"] == "html" and any(w["code"] == "render_failed" for w in res["warnings"])


def test_robots_counts_where_a_script_leads(site: Site) -> None:
    site.add("https://app.example/robots.txt", "User-agent: *\nDisallow: /secret\n")

    def moved(_r: httpx.Request) -> httpx.Response:
        body = json.loads(rendered_ok(_r).content)
        return httpx.Response(200, json={**body, "final_url": "https://app.example/secret/x"})

    h = spa_harness(site, moved)
    doc = run_job(h, "always")
    src = h.db.sources[doc["source_id"]]
    assert src["status"] == "failed" and src["last_error_code"] == "robots_disallowed"
    h = spa_harness(site, moved)
    run_job(h, "auto")  # what the page itself says may be used
    assert stored_result(h)["source_type"] == "html"


def test_always_mode_render_failure_is_retried(site: Site) -> None:
    h = spa_harness(site, lambda _r: httpx.Response(504, json={"error": "render_timeout"}))
    doc = run_job(h, "always")
    src = h.db.sources[doc["source_id"]]
    assert src["status"] == "retry_scheduled" and src["last_error_code"] == "render_timeout"
