"""Python mirror of pkg/netguard URL rules, applied to every redirect hop.
The authoritative IP check happens at dial time in egress-proxy."""

from __future__ import annotations

import ipaddress
import re
from urllib.parse import urljoin, urlsplit, urlunsplit

from .errors import ExtractionError

_BLOCKED_V4 = [
    ipaddress.ip_network(n)
    for n in (
        "0.0.0.0/8",
        "10.0.0.0/8",
        "100.64.0.0/10",
        "127.0.0.0/8",
        "169.254.0.0/16",
        "172.16.0.0/12",
        "192.0.0.0/24",
        "192.0.2.0/24",
        "192.88.99.0/24",
        "192.168.0.0/16",
        "198.18.0.0/15",
        "198.51.100.0/24",
        "203.0.113.0/24",
        "224.0.0.0/4",
        "240.0.0.0/4",
        "255.255.255.255/32",
    )
]
_BLOCKED_V6 = [
    ipaddress.ip_network(n)
    for n in (
        "::/96",  # ::, ::1 and IPv4-compatible addresses
        "64:ff9b:1::/48",
        "100::/64",
        "2001::/23",
        "2001:db8::/32",
        "2002::/16",
        "fc00::/7",
        "fe80::/10",
        "fec0::/10",
        "ff00::/8",
    )
]
_NAT64 = ipaddress.ip_network("64:ff9b::/96")
_INTERNAL_SUFFIXES = (".localhost", ".local", ".internal", ".home.arpa", ".localdomain")


def is_blocked_ip(addr: ipaddress.IPv4Address | ipaddress.IPv6Address) -> bool:
    if isinstance(addr, ipaddress.IPv6Address):
        if addr.ipv4_mapped is not None:
            return is_blocked_ip(addr.ipv4_mapped)
        if addr in _NAT64:
            return is_blocked_ip(ipaddress.IPv4Address(addr.packed[-4:]))
        return any(addr in n for n in _BLOCKED_V6)
    return any(addr in n for n in _BLOCKED_V4)


def _numeric_label(label: str) -> bool:
    return label.startswith("0x") or (label.isdigit() and label != "")


def _reject(reason: str) -> ExtractionError:
    code = "blocked_destination" if reason == "blocked_destination" else "invalid_url"
    return ExtractionError(code, f"redirect target rejected: {reason}")


def check_url(raw: str, allowed_ports: tuple[int, ...], max_len: int = 2048) -> str:
    """Validate an absolute URL (redirect hop) and return it without fragment."""
    if len(raw) > max_len:
        raise _reject("too_long")
    try:
        p = urlsplit(raw.strip())
        port = p.port
    except ValueError as exc:
        raise _reject("unparseable") from exc
    scheme = p.scheme.lower()
    if scheme not in ("http", "https"):
        raise _reject("scheme_not_allowed")
    if p.username is not None or p.password is not None or "@" in p.netloc:
        raise _reject("credentials_in_url")
    host = (p.hostname or "").rstrip(".")
    if not host:
        raise _reject("missing_host")
    if port is None:
        port = 443 if scheme == "https" else 80
    if port not in allowed_ports:
        raise _reject("port_not_allowed")
    try:
        ip = ipaddress.ip_address(host)
    except ValueError:
        ip = None
    if ip is not None:
        if is_blocked_ip(ip):
            raise _reject("blocked_destination")
    else:
        try:
            ascii_host = host.encode("idna").decode("ascii").lower()
        except UnicodeError as exc:
            raise _reject("invalid_hostname") from exc
        labels = ascii_host.split(".")
        if _numeric_label(labels[-1]):
            raise _reject("non_canonical_numeric_host")
        if ascii_host == "localhost" or len(labels) < 2 or ascii_host.endswith(_INTERNAL_SUFFIXES):
            raise _reject("internal_hostname")
        if not re.fullmatch(r"[a-z0-9.-]+", ascii_host):
            raise _reject("invalid_hostname")
    return urlunsplit((scheme, p.netloc.lower(), p.path or "/", p.query, ""))


def resolve_redirect(current: str, location: str) -> str:
    return urljoin(current, location.strip())


def same_origin(a: str, b: str) -> bool:
    pa, pb = urlsplit(a), urlsplit(b)
    return (pa.scheme, pa.hostname, pa.port) == (pb.scheme, pb.hostname, pb.port)
