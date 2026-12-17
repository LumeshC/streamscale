"""Reads robots.txt as RFC 9309 describes it. Python's urllib.robotparser knows no wildcards, takes the first
matching rule instead of the most specific one, and ends a group at an empty line."""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from urllib.parse import quote, urlsplit

_TOKEN = re.compile(r"[A-Za-z_-]+")
_ESCAPE = re.compile(r"%([0-9A-Fa-f]{2})")
_UNRESERVED = frozenset("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")


def _normal(path: str) -> str:
    """One spelling for equal paths: "%7e" is "~", and "ä" is "%C3%A4"."""

    def unescape(m: re.Match[str]) -> str:
        c = chr(int(m.group(1), 16))
        return c if c in _UNRESERVED else "%" + m.group(1).upper()

    return _ESCAPE.sub(unescape, quote(path, safe="%/:?#[]@!$&'()*+,;=~"))


def _matches(pattern: str, path: str) -> bool:
    """ "*" is any text, "$" at the end is the end. Without regular expressions: the website writes the pattern."""
    whole = pattern.endswith("$")
    parts = (pattern[:-1] if whole else pattern).split("*")
    if not path.startswith(parts[0]):
        return False
    pos = len(parts[0])
    if len(parts) == 1:
        return not whole or pos == len(path)
    last = parts.pop() if whole else ""
    for part in parts[1:]:
        found = path.find(part, pos)
        if found < 0:
            return False
        pos = found + len(part)
    return path.endswith(last) and len(path) - len(last) >= pos


@dataclass
class _Group:
    agents: set[str] = field(default_factory=set)
    rules: list[tuple[str, bool]] = field(default_factory=list)  # pattern, allowed
    delay: float | None = None


class Rules:
    """The rules of one robots.txt for one robot."""

    def __init__(self, text: str, robot: str) -> None:
        self.sitemaps: list[str] = []
        groups: list[_Group] = []
        naming = False  # the last line named a robot
        for line in text.removeprefix("\ufeff").splitlines():
            key, sep, value = line.partition("#")[0].partition(":")
            key, value = key.strip().lower(), value.strip()
            if not sep:
                continue
            if key == "sitemap":
                if value:
                    self.sitemaps.append(value)
                continue
            if key == "user-agent":
                if not naming:
                    groups.append(_Group())
                m = _TOKEN.match(value)
                if value.startswith("*"):
                    groups[-1].agents.add("*")
                elif m:
                    groups[-1].agents.add(m.group().lower())
                naming = True
                continue
            if key not in ("allow", "disallow", "crawl-delay"):
                continue
            naming = False
            if not groups:
                continue  # belongs to no robot
            if key == "crawl-delay":
                if re.fullmatch(r"\d{1,9}(\.\d{1,9})?", value):
                    groups[-1].delay = float(value)
            elif value:
                groups[-1].rules.append((_normal(value), key == "allow"))
        mine = [g for g in groups if robot.lower() in g.agents] or [g for g in groups if "*" in g.agents]
        self._rules = [r for g in mine for r in g.rules]
        self.crawl_delay = next((g.delay for g in mine if g.delay is not None), 0.0)

    def allows(self, url: str) -> bool:
        """The longest matching rule decides; of two equal ones the one that allows."""
        parts = urlsplit(url)
        path = _normal((parts.path or "/") + (f"?{parts.query}" if parts.query else ""))
        if path == "/robots.txt":
            return True
        best = (-1, True)
        for pattern, allowed in self._rules:
            if (len(pattern), allowed) > best and _matches(pattern, path):
                best = (len(pattern), allowed)
        return best[1]
