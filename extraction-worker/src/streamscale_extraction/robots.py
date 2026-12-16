"""robots.txt compliance (spec J7). Cached in Redis (TTL 1 h) with an
in-process fallback; 4xx = allowed, 5xx/timeout = transient error.

Phase 10.3: Crawl-delay (for StreamScaleBot or *, whole seconds, capped at 60 s) is honoured
per scheme+host. Before a source is claimed the worker reserves the host's next slot
atomically (Redis SET NX PX, shared by all workers); a message for a host that is not due
yet is delayed, not fetched."""

from __future__ import annotations

import logging
import time
import urllib.robotparser
from collections import OrderedDict
from typing import Protocol
from urllib.parse import urlsplit

from . import metrics
from .errors import ExtractionError
from .fetch import Fetcher

log = logging.getLogger("extraction-worker.robots")

BOT_NAME = "StreamScaleBot"
CACHE_TTL_S = 3600
MAX_ROBOTS_BYTES = 512 * 1024
_ALLOW_ALL = "\x00allow-all"
MAX_CRAWL_DELAY_S = 60
MAX_SITEMAPS = 20


class Cache(Protocol):
    def get(self, key: str) -> str | None: ...
    def set(self, key: str, value: str, ttl_s: int) -> None: ...
    def reserve(self, key: str, ttl_ms: int) -> int:
        """Take the key for ttl_ms if free: 0. Otherwise the milliseconds until it is free."""
        ...


class MemoryCache:
    def __init__(self, max_items: int = 2048) -> None:
        self._d: OrderedDict[str, tuple[float, str]] = OrderedDict()
        self.max_items = max_items

    def get(self, key: str) -> str | None:
        item = self._d.get(key)
        if item is None or item[0] < time.monotonic():
            self._d.pop(key, None)
            return None
        self._d.move_to_end(key)
        return item[1]

    def set(self, key: str, value: str, ttl_s: int) -> None:
        self._set_until(key, value, time.monotonic() + ttl_s)

    def _set_until(self, key: str, value: str, until: float) -> None:
        self._d[key] = (until, value)
        self._d.move_to_end(key)
        while len(self._d) > self.max_items:
            self._d.popitem(last=False)

    def reserve(self, key: str, ttl_ms: int) -> int:
        now = time.monotonic()
        item = self._d.get(key)
        if item is not None and item[0] > now:
            return max(1, int((item[0] - now) * 1000))
        self._set_until(key, "1", now + ttl_ms / 1000)
        return 0


def _redis_timed(command: str, t0: float, ok: bool) -> None:
    m = metrics.active()
    if m is not None:
        m.redis.labels(command).observe(time.monotonic() - t0)
        if not ok:
            m.redis_errors.labels(command).inc()


class RedisCache:
    """Best-effort: Redis errors fall through to the in-process cache."""

    def __init__(self, client: object, fallback: MemoryCache) -> None:
        self.client = client
        self.fallback = fallback

    def get(self, key: str) -> str | None:
        t0 = time.monotonic()
        try:
            v = self.client.get(key)  # type: ignore[attr-defined]
        except Exception:  # noqa: BLE001 - optional dependency
            _redis_timed("get", t0, False)
            return self.fallback.get(key)
        _redis_timed("get", t0, True)
        return v.decode() if isinstance(v, bytes) else v

    def set(self, key: str, value: str, ttl_s: int) -> None:
        self.fallback.set(key, value, ttl_s)
        t0 = time.monotonic()
        try:
            self.client.set(key, value, ex=ttl_s)  # type: ignore[attr-defined]
            _redis_timed("set", t0, True)
        except Exception as exc:  # noqa: BLE001 - optional dependency
            _redis_timed("set", t0, False)
            log.debug("robots cache write to redis failed", extra={"err": type(exc).__name__})

    def reserve(self, key: str, ttl_ms: int) -> int:
        """Shared across workers; falls back to this worker's own reservations without Redis."""
        t0 = time.monotonic()
        try:
            for _ in range(2):
                if self.client.set(key, "1", nx=True, px=ttl_ms):  # type: ignore[attr-defined]
                    _redis_timed("setnx", t0, True)
                    return 0
                left = int(self.client.pttl(key))  # type: ignore[attr-defined]
                if left > 0:
                    _redis_timed("setnx", t0, True)
                    return left
                # expired between SET and PTTL: try again
            return 0
        except Exception as exc:  # noqa: BLE001 - optional dependency
            _redis_timed("setnx", t0, False)
            log.debug("crawl-delay reservation in redis failed", extra={"err": type(exc).__name__})
            return self.fallback.reserve(key, ttl_ms)


class Robots:
    def __init__(self, fetcher: Fetcher, cache: Cache, enabled: bool = True) -> None:
        self.fetcher = fetcher
        self.cache = cache
        self.enabled = enabled

    @staticmethod
    def _host(url: str) -> tuple[str, str]:
        p = urlsplit(url)
        return p.scheme, p.netloc.lower()

    @staticmethod
    def crawl_delay_of(rules: str) -> float:
        """Crawl-delay for StreamScaleBot (or *), in seconds, capped; 0 when none."""
        if rules == _ALLOW_ALL or not rules.strip():
            return 0.0
        rp = urllib.robotparser.RobotFileParser()
        rp.parse(rules.splitlines())
        d = rp.crawl_delay(BOT_NAME)
        try:
            v = float(d) if d is not None else 0.0
        except (TypeError, ValueError):
            return 0.0
        return min(max(v, 0.0), float(MAX_CRAWL_DELAY_S))

    def crawl_wait(self, url: str) -> float:
        """Seconds until url's host may be fetched again (0 = now; the slot is then taken).
        Uses cached robots.txt only: a host whose rules are not cached yet has its slot taken
        right after they are fetched (in check)."""
        if not self.enabled:
            return 0.0
        scheme, host = self._host(url)
        rules = self.cache.get(f"ss:ext:robots:{scheme}:{host}")
        if rules is None:
            return 0.0
        delay = self.crawl_delay_of(rules)
        if delay <= 0:
            return 0.0
        left_ms = self.cache.reserve(f"ss:ext:crawl:{scheme}:{host}", int(delay * 1000))
        return left_ms / 1000

    def _rules(self, url: str) -> str:
        scheme, host = self._host(url)
        key = f"ss:ext:robots:{scheme}:{host}"
        cached = self.cache.get(key)
        if cached is not None:
            return cached
        robots_url = f"{scheme}://{host}/robots.txt"
        try:
            payload = self.fetcher.fetch(robots_url, max_bytes=MAX_ROBOTS_BYTES, timeout_s=5)
            body = payload.body.decode("utf-8", errors="replace")
        except ExtractionError as exc:
            if exc.code == "dns_not_found":
                raise  # the host does not exist: the page cannot be fetched either (permanent)
            if exc.code == "egress_rate_limited":
                raise  # our own limit, not the website's answer: it was not even asked
            if exc.http_status is not None and 400 <= exc.http_status < 500 and exc.http_status != 429:
                body = _ALLOW_ALL  # no robots.txt (or not readable by anyone): crawling allowed
            elif exc.code in (
                "response_too_large",
                "too_many_redirects",
                "redirect_loop",
                "blocked_destination",
                "invalid_url",
            ):
                # An unusable robots.txt does not block the page; the page URL itself is
                # still validated and fetched through the egress proxy.
                log.info("robots.txt unusable; treating as allow-all", extra={"code": exc.code})
                body = _ALLOW_ALL
            else:
                raise ExtractionError("robots_unavailable", f"robots.txt could not be fetched ({exc.code})") from exc
        self.cache.set(key, body, CACHE_TTL_S)
        delay = self.crawl_delay_of(body)
        if delay > 0:  # first fetch for this host: start its crawl-delay window now
            self.cache.reserve(f"ss:ext:crawl:{scheme}:{host}", int(delay * 1000))
        return body

    def sitemaps(self, url: str) -> list[str]:
        """The "Sitemap:" addresses in the robots.txt of url's host, as far as it is cached (check
        has just read it). They are not validated here."""
        if not self.enabled:
            return []
        scheme, host = self._host(url)
        rules = self.cache.get(f"ss:ext:robots:{scheme}:{host}")
        if rules is None or rules == _ALLOW_ALL:
            return []
        rp = urllib.robotparser.RobotFileParser()
        rp.parse(rules.splitlines())
        return [s for s in (rp.site_maps() or []) if len(s) <= 2048][:MAX_SITEMAPS]

    def check(self, url: str) -> None:
        """Raise robots_disallowed if the URL may not be fetched by StreamScaleBot."""
        if not self.enabled:
            return
        rules = self._rules(url)
        if rules == _ALLOW_ALL or not rules.strip():
            return
        rp = urllib.robotparser.RobotFileParser()
        rp.parse(rules.splitlines())
        if not rp.can_fetch(BOT_NAME, url):
            raise ExtractionError("robots_disallowed", "robots.txt disallows this URL for StreamScaleBot")
