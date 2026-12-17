"""Phase 15.1: load time measurements with a real browser against a local website. Sandbox and proxy are tested
with the hardened container in analytics-api/e2e."""

from __future__ import annotations

import json
import threading
import time
import urllib.error
import urllib.request
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest
from playwright.sync_api import sync_playwright

from streamscale_renderer import measure
from streamscale_renderer.browser import Pool, RenderError
from streamscale_renderer.config import Config
from streamscale_renderer.measure import MeasureJob, Measurer, bare, same_site, user_agent, whole
from streamscale_renderer.server import serve

TEXT = "<p>" + "The harbour museum shows ships and maps. " * 10 + "</p>"
PHONE = '<meta name="viewport" content="width=device-width">'
PAGES = {
    "/good": f'{PHONE}<title>Good</title><h1>Good</h1>{TEXT}<img src="/ok.css" width=9 height=9>',
    "/bad": f"{PHONE}<title>Bad</title>{TEXT}<div id=a></div>{TEXT * 20}"
    '<div style="width:900px">wide</div><img src="/gone.png?token=secret"><script src="/broken.js"></script>'
    '<link rel=stylesheet href="/big.css?v=1">'
    "<script>setTimeout(() => { document.getElementById('a').style.height = '800px' }, 300); null.x</script>",
    "/clipped": f'{PHONE}<body style="overflow-x:hidden"><div style="width:900px">w</div>',
    "/early": f"{PHONE}<title>Early</title>{TEXT}<div id=a></div>{TEXT * 5}"
    "<script>setTimeout(() => { document.getElementById('a').style.height = '600px' }, 200)</script>",
    "/wide": f'{PHONE}<title>Wide</title>{TEXT}<div style="width:900px">wide</div>{TEXT * 5}',
    "/leaves": "<title>x</title><script>location.href = '/good'</script>",
    "/liar": "<title>x</title><p>x</p>"
    "<script>performance.getEntriesByType = () => [{responseStart: 'evil', loadEventEnd: 1e99}]</script>",
}


class Site(BaseHTTPRequestHandler):
    agents: list[str] = []

    def do_GET(self) -> None:
        path = self.path.split("?")[0]
        Site.agents.append(self.headers["User-Agent"])
        if path == "/slow.js":
            time.sleep(5)
        if path == "/endless":
            html = '<title>x</title><h1>Here</h1><script src="/slow.js" defer></script>'
        else:
            html = PAGES.get(path, "")
        body = (
            b"a{}" * 100_000
            if path == "/big.css"
            else f"<!doctype html><html><head></head><body>{html}</body></html>".encode()
        )
        self.send_response(
            500 if path == "/broken.js" else 200 if html or path in ("/big.css", "/ok.css", "/slow.js") else 404
        )
        self.send_header("Content-Type", "text/css" if path.endswith(".css") else "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args: object) -> None:
        return


@pytest.fixture(scope="module")
def site() -> Iterator[str]:
    srv = ThreadingHTTPServer(("127.0.0.1", 0), Site)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{srv.server_address[1]}"
    srv.shutdown()


@pytest.fixture(autouse=True)
def plain_browser(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(measure, "launch", lambda pw, _proxy: pw.chromium.launch(headless=True))


def run(url: str, timeout_ms: int = 20_000) -> dict[str, Any]:
    return Measurer(Config())._measure(MeasureJob(url, timeout_ms))


def test_good_page(site: str) -> None:
    Site.agents.clear()
    out = run(site + "/good")
    assert set(out) == {"phone", "desktop"}
    for d in out.values():
        assert 0 < d["ttfb_ms"] <= d["fcp_ms"] <= d["lcp_ms"] and d["load_ms"] >= d["ttfb_ms"]
        assert d["cls"] == 0 and d["missing_files"] == 0 and d["script_errors"] == 0 and not d["incomplete"]
        assert d["content_width"] <= d["screen_width"] and d["bytes"] > 400 and d["requests"] >= 2
    # The simulated connections differ: 150 ms against 40 ms per round trip.
    assert out["phone"]["ttfb_ms"] >= 500 and out["phone"]["ttfb_ms"] > out["desktop"]["ttfb_ms"] + 200
    assert "Mobile" in Site.agents[0] and "Mobile" not in Site.agents[-1]
    assert all("StreamScaleBot/1.0" in a and "Headless" not in a for a in Site.agents)


def test_early_shift_counts_and_zooming_out_does_not(site: str) -> None:
    for d in run(site + "/early").values():
        assert d["cls"] > 0.1
    wide = run(site + "/wide")["phone"]
    assert wide["cls"] == 0 and wide["content_width"] > 900


def test_faults_are_seen(site: str) -> None:
    out = run(site + "/bad")
    for d in out.values():
        assert d["cls"] > 0.1
        assert d["missing_files"] == 2
        assert {e["url"].rsplit("/", 1)[1]: e["http_status"] for e in d["missing_examples"]} == {
            "gone.png": 404,
            "broken.js": 500,
        }
        assert d["script_errors"] == 1 and "null" in d["script_error_examples"][0]
        assert d["largest_files"][0]["url"] == site + "/big.css" and d["largest_files"][0]["bytes"] >= 300_000
        assert d["bytes_by_type"]["stylesheet"] >= 300_000
    assert out["phone"]["content_width"] >= 900
    assert "secret" not in json.dumps(out)


def test_what_visitors_cannot_scroll_to_is_not_too_wide(site: str) -> None:
    assert run(site + "/clipped")["phone"]["content_width"] is None


def test_page_that_never_finishes_is_still_measured(site: str) -> None:
    d = run(site + "/endless", 3_000)["phone"]
    assert d["load_ms"] is None and d["fcp_ms"] is not None


def test_values_of_a_tampering_page_are_dropped(site: str) -> None:
    d = run(site + "/liar")["desktop"]
    assert d["ttfb_ms"] is None and d["load_ms"] is None and d["lcp_ms"] is not None


def test_failures(site: str) -> None:
    with pytest.raises(RenderError) as ei:
        run(site + "/nothing")
    assert ei.value.code == "http_404"
    with pytest.raises(RenderError) as ei:
        run("http://127.0.0.1:1/")
    assert ei.value.code == "render_failed"


def test_helpers() -> None:
    assert bare("https://u:p@a.example:8443/x?token=1#y") == "https://a.example:8443/x"
    assert bare("data:text/css,a") == "" and bare("http://[bad") == ""
    assert same_site("cdn.shop.example", "www.shop.example") and same_site("shop.example", "shop.example")
    assert not same_site("othershop.example", "shop.example")
    assert [whole(v) for v in (1.6, "1", True, None, -1, float("nan"), 1e99)] == [2, None, None, None, None, None, None]
    assert "Chrome/141.0.0.0 Mobile Safari" in user_agent(Config(), "141.0.1.2", True)


def post(base: str, body: Any) -> tuple[int, dict[str, Any]]:
    req = urllib.request.Request(base + "/measure", data=json.dumps(body).encode(), method="POST")
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


def test_endpoint(site: str) -> None:
    cfg = Config(listen_addr="127.0.0.1:0")
    m = Measurer(cfg)
    m.start()
    srv = serve(Pool(cfg), cfg, None, m)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_address[1]}"
    try:
        code, body = post(base, {"url": site + "/good"})
        assert code == 200 and body["phone"]["lcp_ms"] > 0
        assert post(base, {"url": site + "/nothing"})[1]["error"] == "http_404"
        assert post(base, {"url": "file:///etc/passwd"})[0] == 400
        assert post(base, {"url": site, "timeout_ms": 1})[0] == 400
    finally:
        srv.shutdown()


def test_full_queue_and_abandoned_jobs(monkeypatch: pytest.MonkeyPatch) -> None:
    m = Measurer(Config())
    seen: list[str] = []
    monkeypatch.setattr(m, "_measure", lambda job: seen.append(job.url) or {})
    jobs = [MeasureJob(str(i), 1000) for i in range(16)]
    for j in jobs:
        m.submit(j)
    with pytest.raises(RenderError) as ei:
        m.submit(MeasureJob("x", 1000))
    assert ei.value.code == "render_busy"
    jobs[0].abandoned = True
    m.start()
    assert jobs[-1].done.wait(5)
    assert seen[0] == "1" and len(seen) == 15


def test_playwright_gives_the_version_the_agent_needs() -> None:
    with sync_playwright() as pw:
        b = pw.chromium.launch(headless=True)
        assert b.version.split(".")[0].isdigit()
        b.close()
