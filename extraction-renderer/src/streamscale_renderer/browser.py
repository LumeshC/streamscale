"""Render threads. Playwright's sync API is bound to the thread that started it, so
each of N threads owns one Chromium and takes jobs from a shared queue.

Chromium runs with its own sandbox (no --no-sandbox) and ALL traffic goes through
the egress proxy: `bypass="<-loopback>"` removes Chromium's implicit proxy bypass for
localhost, so even loopback requests are subject to the proxy's SSRF policy."""

from __future__ import annotations

import logging
import queue
import threading
import time
from dataclasses import dataclass, field
from typing import Any

from .config import Config
from .metrics import Metrics

log = logging.getLogger("extraction-renderer")

BLOCKED_RESOURCE_TYPES = {"image", "media", "font"}
EGRESS_HEADER = "x-streamscale-egress-error"


class RenderError(Exception):
    def __init__(self, code: str, message: str, status: int = 502) -> None:
        super().__init__(message)
        self.code, self.message, self.status = code, message, status


@dataclass
class Job:
    url: str
    timeout_ms: int
    max_html_bytes: int
    done: threading.Event = field(default_factory=threading.Event)
    result: dict[str, Any] | None = None
    error: RenderError | None = None


def render_page(browser: Any, job: Job, cfg: Config) -> dict[str, Any]:
    from playwright.sync_api import Error as PWError
    from playwright.sync_api import TimeoutError as PWTimeout

    start = time.monotonic()
    blocked = 0
    ctx = browser.new_context(
        accept_downloads=False,
        service_workers="block",
        java_script_enabled=True,
        ignore_https_errors=False,
        user_agent=cfg.user_agent,
        permissions=[],
    )
    try:

        def route(r: Any) -> None:
            nonlocal blocked
            if r.request.resource_type in BLOCKED_RESOURCE_TYPES:
                blocked += 1
                r.abort()
            else:
                r.continue_()

        ctx.route("**/*", route)
        page = ctx.new_page()
        page.on("dialog", lambda d: d.dismiss())
        failed: list[str] = []
        page.on("requestfailed", lambda req: failed.append(req.resource_type))
        try:
            resp = page.goto(job.url, wait_until="load", timeout=job.timeout_ms)
        except PWTimeout as exc:
            raise RenderError("render_timeout", "navigation timed out", 504) from exc
        except PWError as exc:
            msg = str(exc).split("\n", 1)[0][:200]
            if "Download is starting" in msg:
                raise RenderError("unsupported_content_type", "navigation triggered a download", 422) from exc
            raise RenderError("render_failed", f"navigation failed ({msg.split(' at ')[0]})") from exc
        if resp is None:
            raise RenderError("render_failed", "no response for navigation")
        egress = resp.headers.get(EGRESS_HEADER)
        if egress:
            raise RenderError(egress, "egress proxy refused the navigation", 403)
        if resp.status >= 400:
            raise RenderError(f"http_{resp.status}", f"origin returned HTTP {resp.status}", 424)
        remaining = job.timeout_ms - int((time.monotonic() - start) * 1000)
        if remaining > 0:
            try:
                page.wait_for_load_state("networkidle", timeout=min(cfg.network_idle_ms, remaining))
            except PWTimeout:
                pass  # busy pages (polling, analytics) never go idle; "load" already fired
        html = page.content()
        if len(html.encode()) > job.max_html_bytes:
            raise RenderError("response_too_large", "rendered HTML exceeds the size limit", 413)
        chain = []
        req = resp.request.redirected_from
        while req is not None:
            r = req.response()
            chain.append({"url": req.url, "status": r.status if r else 0})
            req = req.redirected_from
        chain.reverse()
        return {
            "final_url": page.url,
            "status": resp.status,
            "title": page.title()[:2000] or None,
            "html": html,
            "redirect_chain": chain,
            "render_ms": int((time.monotonic() - start) * 1000),
            "blocked_requests": blocked,
            "failed_requests": len(failed),
        }
    finally:
        ctx.close()


class Pool:
    def __init__(self, cfg: Config, metrics: Metrics | None = None) -> None:
        self.cfg = cfg
        self.metrics = metrics
        self.jobs: queue.Queue[Job] = queue.Queue(maxsize=cfg.concurrency * 4)
        self.threads: list[threading.Thread] = []
        self.ready = threading.Event()
        self._started = 0
        self._lock = threading.Lock()

    def start(self) -> None:
        for i in range(self.cfg.concurrency):
            t = threading.Thread(target=self._run, name=f"render-{i}", daemon=True)
            t.start()
            self.threads.append(t)

    def alive(self) -> bool:
        return self.ready.is_set() and all(t.is_alive() for t in self.threads)

    def submit(self, job: Job) -> None:
        try:
            self.jobs.put_nowait(job)
        except queue.Full as exc:
            raise RenderError("render_busy", "renderer is at capacity", 503) from exc

    def _launch(self, pw: Any) -> Any:
        return pw.chromium.launch(
            headless=True,
            # Chromium's own sandbox stays ON (Playwright defaults it off). Needs the Playwright
            # seccomp profile + CAP_SYS_CHROOT in the bounding set (see docker-compose.yml).
            chromium_sandbox=True,
            proxy={"server": self.cfg.proxy_url, "bypass": "<-loopback>"},
            args=["--disable-dev-shm-usage", "--disable-background-networking", "--no-first-run"],
        )

    def _run(self) -> None:
        from playwright.sync_api import sync_playwright

        with sync_playwright() as pw:
            browser = self._launch(pw)
            with self._lock:
                self._started += 1
                if self._started == self.cfg.concurrency:
                    self.ready.set()
            renders = 0
            while True:
                job = self.jobs.get()
                try:
                    job.result = render_page(browser, job, self.cfg)
                except RenderError as exc:
                    job.error = exc
                except Exception as exc:  # noqa: BLE001 - browser crashes must not kill the thread
                    log.warning("render crashed", extra={"exc_type": type(exc).__name__})
                    job.error = RenderError("render_failed", f"renderer error ({type(exc).__name__})")
                    if self.metrics is not None:
                        self.metrics.restarts.labels("crash").inc()
                    browser = self._restart(pw, browser)
                    renders = 0
                finally:
                    job.done.set()
                renders += 1
                if renders >= self.cfg.recycle_after:
                    if self.metrics is not None:
                        self.metrics.restarts.labels("recycle").inc()
                    browser = self._restart(pw, browser)
                    renders = 0

    def _restart(self, pw: Any, browser: Any) -> Any:
        try:
            browser.close()
        except Exception:  # noqa: BLE001, S110 - already dead
            pass
        return self._launch(pw)
