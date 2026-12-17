"""Load time measurements for website reports (Phase 15.1): one page is opened like by a visitor, first on a phone,
then on a desktop computer, with an empty cache and a simulated connection. One page at a time: two would compete for
the processor and spoil both results.

The browser runs with its sandbox, like those of browser.py, and reaches the internet only through the egress proxy's
entrance for measurements (the same address checks, the limits of one browser)."""

from __future__ import annotations

import logging
import math
import queue
import threading
import time
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import urlsplit

from .browser import EGRESS_HEADER, RenderError, launch
from .config import Config

log = logging.getLogger("extraction-renderer")

MAX_REQUESTS = 1000  # looked at per page
MAX_EXAMPLES = 5
QUIET_MS = 5_000  # waited for late requests after loading
SETTLE_MS = 1_000  # then for what scripts still change
TYPES = {"document", "script", "stylesheet", "image", "font", "media"}
# The browser delays whole requests, not round trips. These factors (Lighthouse's) make both comparable.
LATENCY_FACTOR, THROUGHPUT_FACTOR = 3.75, 0.9


@dataclass(frozen=True)
class Device:
    width: int
    height: int
    scale: float
    mobile: bool
    round_trip_ms: int
    down_kbit: int
    up_kbit: int


DEVICES = {
    "phone": Device(412, 823, 1.75, True, 150, 1638, 750),
    "desktop": Device(1350, 940, 1, False, 40, 10240, 10240),
}

# Runs before the page's own scripts. KEY is random, so that a page does not overwrite it by accident.
# hadRecentInput of layout shifts is ignored: nobody touches the page, and the browser also sets it for 500 ms after
# the phone's screen size is applied, which would hide early shifts.
OBSERVE = """(() => {
  const m = { fcp: null, lcp: null, image: null, cls: 0 };
  let sum = 0, first = 0, last = 0;
  const on = (type, f) => {
    try { new PerformanceObserver((l) => l.getEntries().forEach(f)).observe({ type, buffered: true }); } catch {}
  };
  on("paint", (e) => { if (e.name === "first-contentful-paint") m.fcp = e.startTime; });
  on("largest-contentful-paint", (e) => { m.lcp = e.startTime; m.image = e.url || null; });
  on("layout-shift", (e) => {
    if (e.startTime - last > 1000 || e.startTime - first > 5000) { sum = 0; first = e.startTime; }
    last = e.startTime;
    sum += e.value;
    m.cls = Math.max(m.cls, sum);
  });
  Object.defineProperty(window, "KEY", { value: () => {
    const n = performance.getEntriesByType("navigation")[0] || {};
    const root = document.documentElement;
    const clipped = [root, document.body].some((e) => e && /hidden|clip/.test(getComputedStyle(e).overflowX));
    return { ...m, ttfb: n.responseStart, load: n.loadEventEnd, width: clipped ? null : root.scrollWidth };
  } });
})()"""


@dataclass
class MeasureJob:
    url: str
    timeout_ms: int  # per device
    done: threading.Event = field(default_factory=threading.Event)
    abandoned: bool = False  # nobody waits for it any more
    result: dict[str, Any] | None = None
    error: RenderError | None = None


def bare(url: str) -> str:
    """An address without credentials and parameters: they may hold secrets."""
    try:
        u = urlsplit(url)
        host = f"{u.hostname}:{u.port}" if u.port else u.hostname
    except ValueError:
        return ""
    return f"{u.scheme}://{host}{u.path}"[:300] if u.scheme in ("http", "https") and host else ""


def whole(v: Any) -> int | None:
    """A number from the page; pages can tamper with what they report about themselves."""
    if isinstance(v, bool) or not isinstance(v, int | float) or not math.isfinite(v) or not 0 <= v < 10_000_000:
        return None
    n: int = round(v)
    return n


def same_site(host: str, page_host: str) -> bool:
    a, b = host.removeprefix("www."), page_host.removeprefix("www.")
    return a == b or a.endswith("." + b)


def user_agent(cfg: Config, version: str, mobile: bool) -> str:
    """A browser's, so that the website answers as it does to visitors, with the bot's name."""
    system = "Linux; Android 10; K" if mobile else "X11; Linux x86_64"
    major = version.split(".", 1)[0]
    return (
        f"Mozilla/5.0 ({system}) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/{major}.0.0.0"
        f"{' Mobile' if mobile else ''} Safari/537.36 {cfg.user_agent}"
    )


def measure_device(browser: Any, url: str, device: Device, timeout_ms: int, cfg: Config) -> dict[str, Any]:
    from playwright.sync_api import Error as PWError
    from playwright.sync_api import TimeoutError as PWTimeout

    start = time.monotonic()

    def remaining() -> float:
        return max(1.0, timeout_ms - (time.monotonic() - start) * 1000)

    ctx = browser.new_context(
        accept_downloads=False,
        service_workers="block",
        ignore_https_errors=False,
        user_agent=user_agent(cfg, browser.version, device.mobile),
        viewport={"width": device.width, "height": device.height},
        screen={"width": device.width, "height": device.height},
        device_scale_factor=device.scale,
        is_mobile=device.mobile,
        has_touch=device.mobile,
        permissions=[],
    )
    try:
        page = ctx.new_page()
        key = f"__ss{time.monotonic_ns():x}"
        page.add_init_script(OBSERVE.replace("KEY", key))
        page.on("dialog", lambda d: d.dismiss())
        finished: list[Any] = []
        responses: list[Any] = []
        refused: list[Any] = []
        errors: list[str] = []

        def response(r: Any) -> None:
            if r.status < 400 or len(responses) >= MAX_REQUESTS:
                return
            code = r.headers.get(EGRESS_HEADER)
            if code is None:
                responses.append(r)
            elif code in ("egress_rate_limited", "proxy_overloaded"):  # others are refused for visitors too
                refused.append(r)

        def request_failed(r: Any) -> None:
            if "ERR_TUNNEL_CONNECTION_FAILED" in (r.failure or ""):  # the egress proxy said no
                refused.append(r)

        page.on("requestfinished", lambda r: finished.append(r) if len(finished) < MAX_REQUESTS else None)
        page.on("requestfailed", request_failed)
        page.on("response", response)
        page.on("pageerror", lambda e: errors.append(str(e)))
        cdp = ctx.new_cdp_session(page)
        cdp.send("Network.enable")
        cdp.send(
            "Network.emulateNetworkConditions",
            {
                "offline": False,
                "latency": device.round_trip_ms * LATENCY_FACTOR,
                "downloadThroughput": device.down_kbit * 1000 / 8 * THROUGHPUT_FACTOR,
                "uploadThroughput": device.up_kbit * 1000 / 8 * THROUGHPUT_FACTOR,
            },
        )
        try:
            resp = page.goto(url, wait_until="commit", timeout=timeout_ms)
        except PWTimeout as exc:
            raise RenderError("render_timeout", "the page did not answer in time", 504) from exc
        except PWError as exc:
            msg = str(exc).split("\n", 1)[0][:200]
            if "Download is starting" in msg:
                raise RenderError("unsupported_content_type", "navigation triggered a download", 422) from exc
            raise RenderError("render_failed", f"navigation failed ({msg.split(' at ')[0]})") from exc
        if resp is None:
            raise RenderError("render_failed", "no response for navigation")
        if egress := resp.headers.get(EGRESS_HEADER):
            raise RenderError(egress, "egress proxy refused the navigation", 403)
        if resp.status >= 400:
            raise RenderError(f"http_{resp.status}", f"origin returned HTTP {resp.status}", 424)
        # A page that is still loading when the time is up is a result, not a failure.
        loaded = True
        try:
            page.wait_for_load_state("load", timeout=remaining())
        except PWTimeout:
            loaded = False
        if loaded:
            try:
                page.wait_for_load_state("networkidle", timeout=min(QUIET_MS, remaining()))
            except PWTimeout:
                pass
            page.wait_for_timeout(min(SETTLE_MS, remaining()))
        try:
            m = page.evaluate(f"() => window['{key}']()")
        except PWError as exc:  # the page went elsewhere by itself
            raise RenderError("render_failed", "the page left while it was measured") from exc
        if not isinstance(m, dict):
            raise RenderError("render_failed", "the page could not be measured")

        by_type: dict[str, int] = {}
        files: list[dict[str, Any]] = []
        total = 0
        for r in finished:
            try:
                s = r.sizes()
            except PWError:
                continue
            size = max(0, s["responseBodySize"]) + max(0, s["responseHeadersSize"])
            kind = r.resource_type if r.resource_type in TYPES else "other"
            total += size
            by_type[kind] = by_type.get(kind, 0) + size
            if address := bare(r.url):
                files.append({"url": address, "type": kind, "bytes": size})
        files.sort(key=lambda f: -f["bytes"])
        page_host = urlsplit(page.url).hostname or ""
        missing = {
            bare(r.url): r.status
            for r in responses
            if (r.status in (404, 410) or r.status >= 500) and same_site(urlsplit(r.url).hostname or "", page_host)
        }
        missing.pop("", None)
        cls = m.get("cls")
        return {
            "ttfb_ms": whole(m.get("ttfb")),
            "fcp_ms": whole(m.get("fcp")),
            "lcp_ms": whole(m.get("lcp")),
            "lcp_image": bare(m["image"]) or None if isinstance(m.get("image"), str) else None,
            "cls": round(float(cls), 3) if isinstance(cls, int | float) and 0 <= cls < 1000 else None,
            "load_ms": whole(m.get("load")) if loaded else None,
            "bytes": total,
            "requests": len(finished),
            "bytes_by_type": by_type,
            "largest_files": files[:MAX_EXAMPLES],
            "missing_files": len(missing),
            "missing_examples": [{"url": u, "http_status": s} for u, s in list(missing.items())[:MAX_EXAMPLES]],
            "script_errors": len(errors),
            "script_error_examples": [e[:200] for e in list(dict.fromkeys(errors))[:3]],
            "content_width": whole(m.get("width")),
            "screen_width": device.width,
            # Files that StreamScale's own proxy refused: the page may look slower or lighter than it is.
            "incomplete": bool(refused),
        }
    finally:
        ctx.close()


class Measurer:
    """One thread. The browser exists only while a page is measured."""

    def __init__(self, cfg: Config) -> None:
        self.cfg = cfg
        self.jobs: queue.Queue[MeasureJob] = queue.Queue(maxsize=16)
        self.thread = threading.Thread(target=self._run, name="measure", daemon=True)

    def start(self) -> None:
        self.thread.start()

    def alive(self) -> bool:
        return self.thread.is_alive()

    def submit(self, job: MeasureJob) -> None:
        try:
            self.jobs.put_nowait(job)
        except queue.Full as exc:
            raise RenderError("render_busy", "too many measurements are waiting", 503) from exc

    def _run(self) -> None:
        while True:
            job = self.jobs.get()
            if job.abandoned:
                continue
            try:
                job.result = self._measure(job)
            except RenderError as exc:
                job.error = exc
            except Exception as exc:  # noqa: BLE001 - browser crashes must not kill the thread
                log.warning("measurement crashed", extra={"exc_type": type(exc).__name__})
                job.error = RenderError("render_failed", f"renderer error ({type(exc).__name__})")
            finally:
                job.done.set()

    def _measure(self, job: MeasureJob) -> dict[str, Any]:
        from playwright.sync_api import sync_playwright

        out: dict[str, Any] = {}
        first: RenderError | None = None
        with sync_playwright() as pw:
            for name, device in DEVICES.items():
                browser = launch(pw, self.cfg.visit_proxy_url)
                try:
                    out[name] = measure_device(browser, job.url, device, job.timeout_ms, self.cfg)
                except RenderError as exc:
                    first = first or exc
                    out[name] = {"error_code": exc.code}
                finally:
                    browser.close()
        if first is not None and all("error_code" in d for d in out.values()):
            raise first
        return out
