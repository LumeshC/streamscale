from __future__ import annotations

import ipaddress
import logging
import ssl
import time
import uuid

import httpx
import pytest

from streamscale_extraction import contract
from streamscale_extraction.errors import ExtractionError, class_of, code_for_http_status, known_codes
from streamscale_extraction.fetch import _proxy_error, _tls_error, parse_retry_after
from streamscale_extraction.log import redact_url, sanitize
from streamscale_extraction.robots import MemoryCache, RedisCache, Robots
from streamscale_extraction.urlpolicy import check_url, is_blocked_ip
from tests.conftest import Site, gzip_bomb

PORTS = (80, 443)


@pytest.mark.parametrize(
    "addr",
    [
        "127.0.0.1",
        "10.1.2.3",
        "172.16.0.1",
        "192.168.1.1",
        "169.254.169.254",
        "100.64.0.1",
        "0.0.0.0",
        "::1",
        "::ffff:127.0.0.1",
        "64:ff9b::7f00:1",
        "fd00:ec2::254",
        "fe80::1",
        "2002:7f00:1::1",
        "ff02::1",
    ],
)
def test_blocked_ips_match_go_netguard(addr: str) -> None:
    assert is_blocked_ip(ipaddress.ip_address(addr))


@pytest.mark.parametrize("addr", ["8.8.8.8", "2606:4700:4700::1111", "64:ff9b::808:808", "::ffff:8.8.8.8"])
def test_public_ips_allowed(addr: str) -> None:
    assert not is_blocked_ip(ipaddress.ip_address(addr))


@pytest.mark.parametrize(
    "url,code",
    [
        ("http://127.0.0.1/", "blocked_destination"),
        ("http://[::1]/", "blocked_destination"),
        ("http://169.254.169.254/latest/meta-data/", "blocked_destination"),
        ("ftp://example.com/", "invalid_url"),
        ("https://user:pw@example.com/", "invalid_url"),
        ("https://example.com:22/", "invalid_url"),
        ("http://0x7f000001/", "invalid_url"),
        ("http://2130706433/", "invalid_url"),
        ("http://localhost/", "invalid_url"),
        ("http://postgres:5432/", "invalid_url"),
        ("http://metadata.google.internal/", "invalid_url"),
    ],
)
def test_check_url_rejects(url: str, code: str) -> None:
    with pytest.raises(ExtractionError) as ei:
        check_url(url, PORTS)
    assert ei.value.code == code
    assert "pw" not in ei.value.message


def test_check_url_strips_fragment() -> None:
    assert check_url("https://Example.com/a?b=1#frag", PORTS) == "https://example.com/a?b=1"


def test_error_catalog_parity_with_go() -> None:
    codes = known_codes()
    assert codes["blocked_destination"] == "permanent"
    assert codes["worker_lost"] == "transient"
    assert class_of("http_404") == "permanent"
    assert class_of("http_429") == "transient"
    assert class_of("http_503") == "transient"
    assert class_of("http_418") == "permanent"
    assert class_of("unknown_code") == "permanent"
    assert code_for_http_status(403) == "access_denied"
    assert code_for_http_status(410) == "not_found"


def test_message_id_matches_go() -> None:
    # Same constant as TestMessageIDCrossLanguageParity in pkg/extraction/contract.
    assert contract.message_id("0a1b2c3d-0000-4000-8000-000000000002", 1, "extraction.job") == (
        "703a36c7-dfa2-515f-8a8e-da89eb21f9f7"
    )
    assert uuid.UUID(contract.message_id("x", 2, "y")).version == 5


def test_redaction() -> None:
    assert redact_url("https://u:secret@example.com/a?token=abc#f") == "https://example.com/a?<redacted>"
    assert redact_url("not a url") == "<unparseable-url>"
    msg = sanitize("failed to GET https://example.com/x?api_key=SECRET123 after retry" + "x" * 2000)
    assert "SECRET123" not in msg and len(msg) == 1024


# ---------------- fetch ----------------


def test_fetch_follows_and_records_redirects(site: Site) -> None:
    site.add("https://a.example/start", status=301, headers={"location": "/next"})
    site.add("https://a.example/next", status=302, headers={"location": "https://b.example/final?x=1"})
    site.add(
        "https://b.example/final?x=1", "<html>ok</html>", headers={"content-type": "text/html", "set-cookie": "a=b"}
    )
    p = site.fetcher().fetch("https://a.example/start")
    assert p.final_url == "https://b.example/final?x=1"
    assert [h["status"] for h in p.redirect_chain] == [301, 302]
    assert p.body == b"<html>ok</html>"
    assert "set-cookie" not in p.headers and p.headers["content-type"] == "text/html"
    assert p.content_hash.startswith("sha256:") and len(p.content_hash) == 71


@pytest.mark.parametrize(
    "location,code",
    [
        ("http://127.0.0.1/admin", "blocked_destination"),
        ("http://169.254.169.254/latest/meta-data/", "blocked_destination"),
        ("http://user:pw@example.com/", "invalid_url"),
        ("ftp://example.com/file", "invalid_url"),
        ("https://example.com:22/", "invalid_url"),
        ("http://postgres/", "invalid_url"),
    ],
)
def test_redirect_hops_are_revalidated(site: Site, location: str, code: str) -> None:
    site.add("https://a.example/r", status=302, headers={"location": location})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("https://a.example/r")
    assert ei.value.code == code
    assert len(site.hits) == 1  # the blocked hop was never requested


def _connect_error(cause: BaseException) -> httpx.ConnectError:
    """As httpx reports it: the cause is two steps away."""
    low, err = OSError("httpcore"), httpx.ConnectError("failed")
    low.__cause__, err.__cause__ = cause, low
    return err


@pytest.mark.parametrize(
    "verify_code,code", [(10, "certificate_expired"), (62, "certificate_wrong_host"), (20, "certificate_unknown")]
)
def test_broken_certificates_are_named(verify_code: int, code: str) -> None:
    cause = ssl.SSLCertVerificationError(1, "certificate verify failed")
    cause.verify_code = verify_code
    err = _tls_error(_connect_error(cause))
    assert err is not None and err.code == code and not err.retryable


def test_failed_handshake_is_named() -> None:
    err = _tls_error(_connect_error(ssl.SSLError(1, "wrong version number")))
    assert err is not None and err.code == "tls_failed" and not err.retryable


def test_other_connection_errors_are_not_about_the_certificate() -> None:
    for e in (ConnectionResetError(), ssl.SSLEOFError(8, "closed"), TimeoutError()):
        assert _tls_error(_connect_error(e)) is None


def test_robots_names_a_broken_certificate() -> None:
    class Broken:
        def fetch(self, url: str, **_: object) -> None:
            raise ExtractionError("certificate_expired", "expired")

    with pytest.raises(ExtractionError) as ei:
        Robots(Broken(), MemoryCache()).check("https://a.example/")  # type: ignore[arg-type]
    assert ei.value.code == "certificate_expired" and not ei.value.retryable


def test_redirects_can_be_refused_before_they_are_requested(site: Site) -> None:
    site.add("https://a.example/start", status=302, headers={"location": "/secret"})
    site.add("https://a.example/secret", body=b"x")
    asked: list[str] = []

    def refuse(url: str) -> None:
        asked.append(url)
        raise ExtractionError("robots_disallowed", "no")

    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("https://a.example/start", on_redirect=refuse)
    assert ei.value.code == "robots_disallowed" and asked == ["https://a.example/secret"]
    assert "https://a.example/secret" not in site.hits


def test_redirect_loop_and_limit(site: Site) -> None:
    site.add("https://a.example/1", status=302, headers={"location": "/2"})
    site.add("https://a.example/2", status=302, headers={"location": "/1"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("https://a.example/1")
    assert ei.value.code == "redirect_loop"
    for i in range(10):
        site.add(f"https://c.example/{i}", status=302, headers={"location": f"/{i + 1}"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher(max_redirects=5).fetch("https://c.example/0")
    assert ei.value.code == "too_many_redirects"


def test_size_caps_including_gzip_bomb(site: Site) -> None:
    site.add("https://a.example/big", b"x" * 2000, headers={"content-length": "2000"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher(max_bytes=1000).fetch("https://a.example/big")
    assert ei.value.code == "response_too_large"

    bomb = gzip_bomb(5_000_000)
    assert len(bomb) < 10_000
    site.add("https://a.example/bomb", bomb, headers={"content-encoding": "gzip", "content-type": "text/plain"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher(max_bytes=100_000).fetch("https://a.example/bomb")
    assert ei.value.code == "response_too_large"


@pytest.mark.parametrize(
    "status,code,cls",
    [
        (404, "not_found", "permanent"),
        (410, "not_found", "permanent"),
        (401, "access_denied", "permanent"),
        (403, "access_denied", "permanent"),
        (400, "http_400", "permanent"),
        (429, "http_429", "transient"),
        (500, "http_500", "transient"),
        (503, "http_503", "transient"),
    ],
)
def test_http_status_mapping(site: Site, status: int, code: str, cls: str) -> None:
    site.add("https://a.example/s", status=status, headers={"retry-after": "7"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("https://a.example/s")
    assert (ei.value.code, ei.value.error_class, ei.value.http_status) == (code, cls, status)
    assert ei.value.retry_after_s == 7


def test_egress_errors_mapped(site: Site) -> None:
    site.add("http://a.example/x", status=403, headers={"x-streamscale-egress-error": "blocked_destination"})
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("http://a.example/x")
    assert ei.value.code == "blocked_destination" and ei.value.error_class == "permanent"
    site.add(
        "http://b.example/x",
        status=429,
        headers={"x-streamscale-egress-error": "egress_rate_limited", "retry-after": "3"},
    )
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("http://b.example/x")
    assert ei.value.code == "egress_rate_limited" and ei.value.retryable and ei.value.retry_after_s == 3
    # CONNECT refusals surface as httpx.ProxyError with the proxy's status line.
    assert _proxy_error(httpx.ProxyError("403 Forbidden")).code == "blocked_destination"
    assert _proxy_error(httpx.ProxyError("504 Gateway Timeout")).code == "upstream_timeout"
    assert _proxy_error(httpx.ProxyError("weird")).code == "upstream_connect_failed"
    # Phase 10.3: the proxy's reason phrase names the code; an unknown host is permanent.
    e = _proxy_error(httpx.ProxyError("502 dns_not_found"))
    assert e.code == "dns_not_found" and e.error_class == "permanent" and not e.retryable
    assert _proxy_error(httpx.ProxyError("429 egress_rate_limited")).retryable


def test_transport_errors_are_transient(site: Site) -> None:
    def boom(_: httpx.Request) -> httpx.Response:
        raise httpx.ConnectTimeout("slow")

    site.routes["https://a.example/t"] = boom
    with pytest.raises(ExtractionError) as ei:
        site.fetcher().fetch("https://a.example/t")
    assert ei.value.code == "fetch_timeout" and ei.value.retryable


def test_parse_retry_after() -> None:
    assert parse_retry_after("120", 60) == 60
    assert parse_retry_after(None, 60) is None
    assert parse_retry_after("garbage", 60) is None


def test_no_query_strings_in_logs(site: Site, caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)
    site.add("https://a.example/p?token=SECRET", "ok")
    site.fetcher().fetch("https://a.example/p?token=SECRET")
    assert "SECRET" not in caplog.text


# ---------------- robots ----------------


def test_robots_disallow_and_cache(site: Site) -> None:
    site.add("https://r.example/robots.txt", "User-agent: StreamScaleBot\nDisallow: /private/\n")
    robots = Robots(site.fetcher(), MemoryCache())
    robots.check("https://r.example/public/page")
    with pytest.raises(ExtractionError) as ei:
        robots.check("https://r.example/private/page")
    assert ei.value.code == "robots_disallowed" and ei.value.error_class == "permanent"
    assert site.hits.count("https://r.example/robots.txt") == 1  # cached


def test_robots_missing_allows_and_5xx_is_transient(site: Site) -> None:
    Robots(site.fetcher(), MemoryCache()).check("https://none.example/page")  # 404 robots → allowed
    site.add("https://down.example/robots.txt", status=503)
    with pytest.raises(ExtractionError) as ei:
        Robots(site.fetcher(), MemoryCache()).check("https://down.example/page")
    assert ei.value.code == "robots_unavailable" and ei.value.retryable


def test_robots_refused_by_our_own_limit_keeps_its_code() -> None:
    class Busy:
        def fetch(self, url: str, **_: object) -> None:
            raise ExtractionError("egress_rate_limited", "x", retry_after_s=2.0)

    cache = MemoryCache()
    with pytest.raises(ExtractionError) as ei:
        Robots(Busy(), cache).check("https://busy.example/page")  # type: ignore[arg-type]
    assert ei.value.code == "egress_rate_limited" and ei.value.retryable and ei.value.retry_after_s == 2.0


def test_robots_unknown_host_is_permanent() -> None:
    class NoHost:
        def fetch(self, url: str, **_: object) -> None:
            raise ExtractionError("dns_not_found", "no such host")

    with pytest.raises(ExtractionError) as ei:
        Robots(NoHost(), MemoryCache()).check("https://gone.example/page")  # type: ignore[arg-type]
    assert ei.value.code == "dns_not_found" and not ei.value.retryable


def test_robots_can_be_disabled(site: Site) -> None:
    site.add("https://r.example/robots.txt", "User-agent: *\nDisallow: /\n")
    Robots(site.fetcher(), MemoryCache(), enabled=False).check("https://r.example/x")
    assert site.hits == []


# ---------------- Phase 10.3: Crawl-delay ----------------


def test_crawl_delay_is_parsed_and_capped() -> None:
    assert Robots.crawl_delay_of("User-agent: *\nCrawl-delay: 5\n") == 5
    assert Robots.crawl_delay_of("User-agent: StreamScaleBot\nCrawl-delay: 2\nUser-agent: *\nCrawl-delay: 30\n") == 2
    assert Robots.crawl_delay_of("User-agent: OtherBot\nCrawl-delay: 9\n") == 0
    assert Robots.crawl_delay_of("User-agent: *\nCrawl-delay: 3600\n") == 60
    assert Robots.crawl_delay_of("User-agent: *\nDisallow:\n") == 0


def test_crawl_wait_reserves_the_host(site: Site) -> None:
    site.add("https://slow.example/robots.txt", "User-agent: *\nCrawl-delay: 5\n")
    robots = Robots(site.fetcher(), MemoryCache())
    assert robots.crawl_wait("https://slow.example/a") == 0  # rules not cached yet: never delayed
    robots.check("https://slow.example/a")  # first fetch of robots.txt starts the window
    wait = robots.crawl_wait("https://slow.example/b")
    assert 4 < wait <= 5
    assert robots.crawl_wait("https://other.example/x") == 0  # other hosts are independent
    assert Robots(site.fetcher(), MemoryCache(), enabled=False).crawl_wait("https://slow.example/c") == 0


def test_memory_reserve_takes_free_slots_only() -> None:
    c = MemoryCache()
    assert c.reserve("k", 50) == 0
    assert 0 < c.reserve("k", 50) <= 50
    time.sleep(0.06)
    assert c.reserve("k", 50) == 0


class FakeRedis:
    def __init__(self, fail: bool = False) -> None:
        self.d: dict[str, float] = {}
        self.fail = fail

    def set(self, key: str, value: str, nx: bool = False, px: int | None = None, ex: int | None = None) -> bool:
        if self.fail:
            raise ConnectionError("down")
        now = time.monotonic()
        if nx and self.d.get(key, 0) > now:
            return False
        self.d[key] = now + (px or 0) / 1000 + (ex or 0)
        return True

    def pttl(self, key: str) -> int:
        left = self.d.get(key, 0) - time.monotonic()
        return int(left * 1000) if left > 0 else -2

    def get(self, key: str) -> None:
        return None


def test_redis_reserve_is_shared_and_falls_back() -> None:
    r = FakeRedis()
    a, b = RedisCache(r, MemoryCache()), RedisCache(r, MemoryCache())  # two workers, one Redis
    assert a.reserve("ss:ext:crawl:https:h", 2000) == 0
    assert 0 < b.reserve("ss:ext:crawl:https:h", 2000) <= 2000
    down = RedisCache(FakeRedis(fail=True), MemoryCache())
    assert down.reserve("k", 1000) == 0 and down.reserve("k", 1000) > 0  # in-process fallback
