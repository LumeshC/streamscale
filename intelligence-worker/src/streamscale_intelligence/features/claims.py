"""Claims of a guide text that its report does not make (P1-4).

The rules are simple on purpose: they find what can be told from the words alone, without a second model.
- numbers, in digits or words, that are not in the report;
- addresses of pages and websites that are not in the report;
- subjects a report can be about (sitemap, certificate, privacy policy, ...) that this one does not mention;
- names (of search engines, products, people) that StreamScale did not see on the website.

What they cannot find: a wrong statement made only of words the report also uses. How often that happens is
measured by the evaluation (eval/guide_eval.py), which compares answers with what is known about the websites."""

from __future__ import annotations

import json
import re
from typing import Any

# A number as people write it, not the digit of a word such as "h1" or "og:image".
_NUMBER = re.compile(r"(?<![\w.])\d+(?:[.,]\d+)*")
_NUMBER_WORDS = {
    w: float(n) for n, w in enumerate("two three four five six seven eight nine ten eleven twelve".split(), 2)
} | {"twenty": 20.0, "fifty": 50.0, "hundred": 100.0, "thousand": 1000.0}
_NUMBER_WORD = re.compile(r"\b(?:" + "|".join(_NUMBER_WORDS) + r")\b", re.I)
_PATH = re.compile(r"(?<![\w/.:<])/[a-z0-9][\w\-/.%]*", re.I)
_HOST = re.compile(r"\b(?:[a-z0-9-]+\.)+(?:com|org|net|io|de|uk|eu|test)\b", re.I)
_WORD = re.compile(r"[\w][\w'\u2019-]*")

# Subjects of reports. A text may speak of one only if the report does.
_SUBJECTS = {
    "a sitemap": r"\bsite ?maps?\b",
    "encryption": r"\bhttps?\b|\bencrypt|\bunencrypted\b",
    "a certificate": r"\bcertificates?\b",
    "robots.txt": r"\brobots\.txt\b",
    "a privacy policy": r"\bprivacy\b",
    "alt texts": r"\balt(?:ernative)?[ -](?:text|attribute|tag)s?\b",
    "broken pages": r"\bbroken (?:link|page)s?\b|\berror pages?\b|\banswers? with an error\b|\b404\b",
    "redirects": r"\bredirect",
    "main headings": r"\bh1\b|\bmain headings?\b",
    "cookies": r"\bcookies?\b",
    "malware": r"\bmalware\b|\bviruse?s?\b|\bhack(?:ed|ers?)\b",
    "backlinks": r"\bbacklinks?\b",
    "visitor numbers": r"\bbounce rates?\b|\bconversion rates?\b",
}
_SUBJECT = {name: re.compile(p, re.I) for name, p in _SUBJECTS.items()}
# Findings that are about a subject without naming it in their title.
_ABOUT = {
    "encryption": {"no_https", "http_not_redirected", "insecure_content", "hsts_missing"},
    "broken pages": {"broken_page", "redirect_loop"},
}

# Words with a capital that are no names.
_COMMON = {"i", "http", "https", "url", "urls", "seo", "html", "h1", "ok", "internet", "web", "streamscale", "english"}


def _num(s: str) -> float | None:
    s = s.replace(",", "") if re.fullmatch(r"\d{1,3}(?:,\d{3})+(?:\.\d+)?", s) else s.replace(",", ".")
    try:
        return float(s)
    except ValueError:
        return None


def allowed_numbers(data: Any) -> set[float]:
    """Every number of the input, also in seconds, kilobytes and megabytes, as people round them."""
    out: set[float] = set()
    text = json.dumps(data, ensure_ascii=False)
    for m in _NUMBER.finditer(text):
        n = _num(m.group(0))
        if n is None:
            continue
        out.add(n)
        for unit in (1000.0, 1_000_000.0, 1024.0, 1024.0 * 1024.0):
            for digits in (0, 1, 2):
                out.add(round(n / unit, digits))
    return out | {_NUMBER_WORDS[m.group(0).lower()] for m in _NUMBER_WORD.finditer(text)}


def unknown_numbers(text: str, allowed: set[float]) -> list[str]:
    bad = []
    for m in _NUMBER.finditer(text):
        n = _num(m.group(0).rstrip(".,"))
        if n is not None and n not in allowed and round(n, 2) not in allowed:
            bad.append(m.group(0))
    return bad + [m.group(0) for m in _NUMBER_WORD.finditer(text) if _NUMBER_WORDS[m.group(0).lower()] not in allowed]


def unseen_names(text: str, known: str) -> list[str]:
    """Names and words with a digit that `known` does not have. A capital at the start of a text or sentence says
    nothing, so such a word counts only if it has a digit."""
    seen = {w.lower() for w in _WORD.findall(known)}
    out: list[str] = []
    for m in _WORD.finditer(text):
        w = m.group(0).strip("'\u2019-")
        if not w or w.lower() in seen or w in out:
            continue
        before = text[: m.start()].rstrip()
        starts = not before or before[-1] in ".!?"
        if any(c.isdigit() for c in w) or (not starts and w[0].isupper() and len(w) > 1):
            out.append(w)
    return out


class Report:
    """What a report says, as its guide may repeat it. `shown` is what the model saw of the run's input."""

    def __init__(self, shown: dict[str, Any]) -> None:
        self.text = json.dumps(shown, ensure_ascii=False)
        self.lower = self.text.lower()
        self.numbers = allowed_numbers(shown)
        ids = {str(f["id"]) for f in shown.get("findings") or []}
        self.subjects = {n for n, p in _SUBJECT.items() if p.search(self.text) or ids & _ABOUT.get(n, set())}

    def outside(self, text: str) -> list[str]:
        """The claims of a text that are not in the report, in words for the repair request."""
        out: list[str] = []
        if bad := unknown_numbers(text, self.numbers):
            out.append(f"numbers that are not in the report ({', '.join(bad[:3])})")
        places = [m.group(0).rstrip("./") for m in (*_PATH.finditer(text), *_HOST.finditer(text))]
        if bad := [p for p in places if p.lower() not in self.lower]:
            out.append(f"addresses that are not in the report ({', '.join(bad[:3])})")
        if bad := [n for n, p in _SUBJECT.items() if n not in self.subjects and p.search(text)]:
            out.append(f"subjects the report does not mention ({', '.join(bad[:3])})")
        # Digits and addresses are judged above, and a quotation or colon can start a sentence too.
        words = _HOST.sub(" ", _PATH.sub(" ", re.sub(r"[:;(\"\u201c\u2018]\s*", ". ", text)))
        names = [n for n in unseen_names(words, self.text) if n[0].isupper() and n.lower() not in _COMMON]
        names = [n for n in names if re.sub(r"['\u2019]s$", "", n).lower() not in self.lower]
        if names:
            out.append(f"names that are not in the report ({', '.join(names[:3])})")
        return out
