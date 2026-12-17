"""HTTP fetch layer. Every request goes through the egress proxy (no direct
route exists in Compose); redirects are followed manually and every hop is
re-validated; decoded bytes are capped (defeats gzip bombs)."""

from __future__ import annotations

import hashlib
import logging
import re
import ssl
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from email.utils import parsedate_to_datetime

import httpx

from .errors import ExtractionError, code_for_http_status
from .urlpolicy import check_url, resolve_redirect

# httpx/httpcore log full request URLs (with query strings, which may carry
# tokens) at INFO/DEBUG. Silence them here, independent of logging setup.
for _name in ("httpx", "httpcore"):
    logging.getLogger(_name).setLevel(logging.WARNING)

EGRESS_ERROR_HEADER = "x-streamscale-egress-error"
_KEPT_HEADERS = ("content-type", "content-length", "last-modified", "etag", "content-language")
# Only for website reports (Phase 13.2), which say whether a page sends them. Never cookies.
_AUDIT_HEADERS = (
    "strict-transport-security",
    "content-security-policy",
    "x-content-type-options",
    "referrer-policy",
    "x-robots-tag",
)
_PROXY_CODES = {
    403: "blocked_destination",
    429: "egress_rate_limited",
    502: "upstream_connect_failed",
    503: "upstream_connect_failed",
    504: "upstream_timeout",
}


@dataclass
class FetchedPayload:
    url: str
    final_url: str
    status: int
    headers: dict[str, str]  # allowlisted, lower-case names
    content_disposition: str | None
    body: bytes
    redirect_chain: list[dict[str, object]] = field(default_factory=list)
    fetch_ms: int = 0
    link_header: str | None = None
    audit_headers: dict[str, str] = field(default_factory=dict)  # shortened; only for website reports
    tls_expires_at: int | None = None  # the server certificate's end, Unix seconds (https only)

    @property
    def declared_content_type(self) -> str | None:
        return self.headers.get("content-type")

    @property
    def content_hash(self) -> str:
        return "sha256:" + hashlib.sha256(self.body).hexdigest()


@dataclass(frozen=True)
class FetchLimits:
    total_timeout_s: float = 30
    connect_timeout_s: float = 5
    read_timeout_s: float = 15
    max_redirects: int = 5
    max_bytes: int = 26_214_400
    allowed_ports: tuple[int, ...] = (80, 443)
    max_url_length: int = 2048


def _certificate_end(resp: httpx.Response) -> int | None:
    stream = resp.extensions.get("network_stream")
    tls = stream.get_extra_info("ssl_object") if stream is not None else None
    cert = tls.getpeercert() if tls is not None else None
    if not cert or "notAfter" not in cert:
        return None
    return int(ssl.cert_time_to_seconds(cert["notAfter"]))


def parse_retry_after(value: str | None, cap_s: float) -> float | None:
    if not value:
        return None
    value = value.strip()
    if value.isdigit():
        return min(float(value), cap_s)
    try:
        when = parsedate_to_datetime(value)
    except (TypeError, ValueError):
        return None
    return max(0.0, min(when.timestamp() - time.time(), cap_s))


class Fetcher:
    """One instance per worker; a fresh httpx.Client per fetch (no cookie reuse)."""

    def __init__(
        self, proxy_url: str, user_agent: str, limits: FetchLimits, transport: httpx.BaseTransport | None = None
    ) -> None:
        self.proxy_url = proxy_url
        self.user_agent = user_agent
        self.limits = limits
        self._transport = transport  # tests inject a mock transport

    def _client(self) -> httpx.Client:
        timeout = httpx.Timeout(self.limits.read_timeout_s, connect=self.limits.connect_timeout_s)
        headers = {"User-Agent": self.user_agent, "Accept": "*/*", "Accept-Encoding": "gzip, deflate"}
        if self._transport is not None:
            return httpx.Client(
                transport=self._transport, timeout=timeout, headers=headers, follow_redirects=False, trust_env=False
            )
        return httpx.Client(
            proxy=self.proxy_url, timeout=timeout, headers=headers, follow_redirects=False, trust_env=False, http2=False
        )

    def fetch(
        self,
        url: str,
        *,
        max_bytes: int | None = None,
        timeout_s: float | None = None,
        on_redirect: Callable[[str], None] | None = None,
    ) -> FetchedPayload:
        """on_redirect is called with each address a redirect leads to, before it is requested; it may raise."""
        lim = self.limits
        cap = max_bytes or lim.max_bytes
        deadline = time.monotonic() + (timeout_s or lim.total_timeout_s)
        start = time.monotonic()
        current = check_url(url, lim.allowed_ports, lim.max_url_length)
        chain: list[dict[str, object]] = []
        seen = {current}
        while True:
            if chain and on_redirect is not None:
                on_redirect(current)
            # A client per hop: on_redirect may need the website's only allowed connection itself.
            with self._client() as client:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise ExtractionError("fetch_timeout", "fetch exceeded its total time budget")
                try:
                    with client.stream(
                        "GET",
                        current,
                        timeout=httpx.Timeout(
                            min(lim.read_timeout_s, remaining), connect=min(lim.connect_timeout_s, remaining)
                        ),
                    ) as resp:
                        egress = resp.headers.get(EGRESS_ERROR_HEADER)
                        if egress:
                            raise ExtractionError(
                                egress if egress in _known_egress else "upstream_connect_failed",
                                f"egress proxy refused the request ({egress})",
                                retry_after_s=parse_retry_after(resp.headers.get("retry-after"), 600),
                            )
                        if resp.status_code in (301, 302, 303, 307, 308):
                            loc = resp.headers.get("location")
                            if not loc:
                                raise ExtractionError("http_" + str(resp.status_code), "redirect without Location")
                            chain.append({"url": current, "status": resp.status_code})
                            if len(chain) > lim.max_redirects:
                                raise ExtractionError("too_many_redirects", f"more than {lim.max_redirects} redirects")
                            nxt = check_url(resolve_redirect(current, loc), lim.allowed_ports, lim.max_url_length)
                            if nxt in seen:
                                raise ExtractionError("redirect_loop", "redirect loop detected")
                            seen.add(nxt)
                            current = nxt
                            continue
                        if resp.status_code >= 400:
                            code = code_for_http_status(resp.status_code)
                            raise ExtractionError(
                                code,
                                f"origin returned HTTP {resp.status_code}",
                                http_status=resp.status_code,
                                retry_after_s=parse_retry_after(resp.headers.get("retry-after"), 600),
                            )
                        declared = resp.headers.get("content-length")
                        if declared and declared.isdigit() and int(declared) > cap:
                            raise ExtractionError(
                                "response_too_large",
                                f"Content-Length exceeds the {cap}-byte limit",
                                http_status=resp.status_code,
                            )
                        body = bytearray()
                        for chunk in resp.iter_bytes():
                            body += chunk
                            if len(body) > cap:
                                raise ExtractionError(
                                    "response_too_large",
                                    f"decoded body exceeds the {cap}-byte limit",
                                    http_status=resp.status_code,
                                )
                            if time.monotonic() > deadline:
                                raise ExtractionError("fetch_timeout", "body download exceeded the time budget")
                        headers = {k: resp.headers[k] for k in _KEPT_HEADERS if k in resp.headers}
                        return FetchedPayload(
                            url=url,
                            final_url=current,
                            status=resp.status_code,
                            headers=headers,
                            content_disposition=resp.headers.get("content-disposition"),
                            body=bytes(body),
                            redirect_chain=chain,
                            fetch_ms=int((time.monotonic() - start) * 1000),
                            link_header=resp.headers.get("link"),
                            audit_headers={k: resp.headers[k][:200] for k in _AUDIT_HEADERS if k in resp.headers},
                            tls_expires_at=_certificate_end(resp),
                        )
                except ExtractionError:
                    raise
                except httpx.ProxyError as exc:
                    raise _proxy_error(exc) from exc
                except httpx.TimeoutException as exc:
                    raise ExtractionError("fetch_timeout", f"timeout talking to origin ({type(exc).__name__})") from exc
                except httpx.DecodingError as exc:
                    raise ExtractionError("parse_error", "response body could not be decoded") from exc
                except httpx.TransportError as exc:
                    if tls := _tls_error(exc):
                        raise tls from exc
                    raise ExtractionError(
                        "upstream_connect_failed", f"connection failed ({type(exc).__name__})"
                    ) from exc


# Why no secure connection was possible. Not repeated: a certificate does not heal within minutes.
TLS_CODES = {
    "certificate_expired": "the server's certificate has expired",
    "certificate_wrong_host": "the server's certificate is for another host",
    "certificate_unknown": "the issuer of the server's certificate is not trusted",
    "tls_failed": "no secure connection was possible",
}


def _tls_error(exc: BaseException) -> ExtractionError | None:
    cause: BaseException | None = exc
    for _ in range(10):
        if cause is None:
            return None
        if isinstance(cause, ssl.SSLCertVerificationError):
            # X509_V_ERR_CERT_HAS_EXPIRED, X509_V_ERR_HOSTNAME_MISMATCH
            code = {10: "certificate_expired", 62: "certificate_wrong_host"}.get(
                cause.verify_code, "certificate_unknown"
            )
            return ExtractionError(code, TLS_CODES[code])
        if isinstance(cause, ssl.SSLError) and not isinstance(cause, ssl.SSLEOFError | ssl.SSLZeroReturnError):
            return ExtractionError("tls_failed", TLS_CODES["tls_failed"])
        cause = cause.__cause__ or cause.__context__
    return None


_known_egress = {
    "blocked_destination",
    "dns_not_found",
    "egress_rate_limited",
    "upstream_connect_failed",
    "upstream_timeout",
    "response_too_large",
}
_STATUS_RE = re.compile(r"\b([1-5]\d\d)\b")


def _proxy_error(exc: httpx.ProxyError) -> ExtractionError:
    """CONNECT refused by the egress proxy: httpcore reports the proxy's status line, whose
    reason phrase is the egress code (Phase 10.3, e.g. "502 dns_not_found")."""
    text = str(exc)
    m = _STATUS_RE.search(text)
    status = int(m.group(1)) if m else 502
    named = next((c for c in _known_egress if re.search(rf"\b{c}\b", text)), None)
    code = named or _PROXY_CODES.get(status, "upstream_connect_failed")
    return ExtractionError(code, f"egress proxy refused the tunnel (HTTP {status})")
