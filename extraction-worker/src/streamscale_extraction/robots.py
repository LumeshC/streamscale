"""robots.txt compliance (spec J7). Cached in Redis (TTL 1 h) with an
in-process fallback; 4xx = allowed, 5xx/timeout = transient error."""

from __future__ import annotations

import logging
import time
import urllib.robotparser
from collections import OrderedDict
from typing import Protocol
from urllib.parse import urlsplit

from .errors import ExtractionError
from .fetch import Fetcher

log = logging.getLogger("extraction-worker.robots")

BOT_NAME = "StreamScaleBot"
CACHE_TTL_S = 3600
MAX_ROBOTS_BYTES = 512 * 1024
_ALLOW_ALL = "\x00allow-all"


class Cache(Protocol):
    def get(self, key: str) -> str | None: ...
    def set(self, key: str, value: str, ttl_s: int) -> None: ...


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
        self._d[key] = (time.monotonic() + ttl_s, value)
        self._d.move_to_end(key)
        while len(self._d) > self.max_items:
            self._d.popitem(last=False)


class RedisCache:
    """Best-effort: Redis errors fall through to the in-process cache."""

    def __init__(self, client: object, fallback: MemoryCache) -> None:
        self.client = client
        self.fallback = fallback

    def get(self, key: str) -> str | None:
        try:
            v = self.client.get(key)  # type: ignore[attr-defined]
        except Exception:  # noqa: BLE001 - optional dependency
            return self.fallback.get(key)
        return v.decode() if isinstance(v, bytes) else v

    def set(self, key: str, value: str, ttl_s: int) -> None:
        self.fallback.set(key, value, ttl_s)
        try:
            self.client.set(key, value, ex=ttl_s)  # type: ignore[attr-defined]
        except Exception as exc:  # noqa: BLE001 - optional dependency
            log.debug("robots cache write to redis failed", extra={"err": type(exc).__name__})


class Robots:
    def __init__(self, fetcher: Fetcher, cache: Cache, enabled: bool = True) -> None:
        self.fetcher = fetcher
        self.cache = cache
        self.enabled = enabled

    def _rules(self, url: str) -> str:
        p = urlsplit(url)
        host = p.netloc.lower()
        key = f"ss:ext:robots:{p.scheme}:{host}"
        cached = self.cache.get(key)
        if cached is not None:
            return cached
        robots_url = f"{p.scheme}://{host}/robots.txt"
        try:
            payload = self.fetcher.fetch(robots_url, max_bytes=MAX_ROBOTS_BYTES, timeout_s=5)
            body = payload.body.decode("utf-8", errors="replace")
        except ExtractionError as exc:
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
        return body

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
