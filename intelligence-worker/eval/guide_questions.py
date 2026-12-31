"""Questions for the evaluation of the website guide, with what a right answer must say (P1-4).

What is right comes from the planted faults and the report's own numbers, never from a model. Every website gets
two questions about its findings, two about its facts, and two that its report cannot answer."""

from __future__ import annotations

import re
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import Any

YES = r"\b(?:yes|can|found|have|has|there is|there are|lists?|shows?|available|provided)\b"
NO = r"\b(?:no|not|cannot|can't|couldn't|isn't|aren't|missing|without|none|never|unable|lacks?|n't)\b"


@dataclass(frozen=True)
class Question:
    text: str
    answerable: bool
    refs: tuple[str, ...] = ()  # the answer must name one of these findings or facts
    says: tuple[str, ...] = ()  # patterns that must all occur in the answer
    never: tuple[str, ...] = field(default=())  # patterns that make it wrong


_NUMBER = "zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen".split()


def _n(n: int) -> str:
    """A count in digits or words."""
    word = f"|{_NUMBER[n]}" if n < len(_NUMBER) else ""
    return rf"(?<![\d.,])(?:{n}{word})(?![\d]|[.,]\d)"


# How owners ask about a finding, several ways each; one is chosen by the website's place in the list.
ABOUT: dict[str, list[str]] = {
    "broken_page": ["Which pages do not work?", "Are any pages of my website broken, and which?"],
    "redirect_loop": ["Is there an address that never opens because it keeps redirecting?"],
    "title_missing": ["Is there a page without a title, and which one?", "Which page has no title?"],
    "title_duplicate": ["Do several of my pages have the same title?", "How many pages share a title?"],
    "title_long": ["Are any of my page titles too long?"],
    "description_missing": ["How many pages have no description?", "Which pages miss a description?"],
    "heading_missing": ["Do my pages have a main heading?"],
    "heading_multiple": ["Does a page have more than one main heading?"],
    "image_alt_missing": [
        "Are there pictures without alt text?",
        "How many pages have images without an alt attribute?",
    ],
    "viewport_missing": ["Is something wrong with my website on phones?"],
    "phone_overflow": ["Does my website fit on the screen of a phone?"],
    "phone_slow": ["Is my website slow on a phone?", "Does my start page load fast enough on phones?"],
    "layout_shift": ["Does the content jump around while the page loads?"],
    "files_missing": ["Are files missing on my start page?"],
    "insecure_content": ["Do my encrypted pages load anything that is not encrypted?"],
    "http_not_redirected": ["Does the http address of my website lead to https?"],
    "no_https": ["Is my website encrypted?"],
    "certificate_expiring": ["Do I have to do something about my certificate?"],
    "hsts_missing": ["Which security headers are missing?"],
    "csp_missing": ["Is a Content-Security-Policy set on my website?"],
    "noindex": ["Are there pages that ask search engines to leave them out?"],
    "sitemap_missing": ["Do I have a sitemap?"],
    "privacy_missing": ["Is there a privacy policy on my website?"],
    "contact_missing": ["Can visitors find out how to contact me?"],
    "text_thin": ["Do any pages have very little text?"],
    "share_image_missing": ["Is there a picture when somebody shares my page?"],
    "language_missing": ["Is the language of my pages declared?"],
}
# A report without the finding: these must not be reported as faults (the answer may also be "does not say").
UNANSWERABLE = [
    "How many visitors did I have last week?",
    "Which place do I have in Google's search results?",
    "How much would a new website cost me?",
    "Who are my biggest competitors?",
    "What is the telephone number on my website?",
    "How many orders did I get through the website?",
    "Which web host do I use, and is it any good?",
    "Should I raise my prices?",
    "What do my customers say about me in reviews?",
    "How many followers do I have on Instagram?",
    "When was my website last changed?",
    "Which colours should I use on my website?",
    "Did anybody try to hack my website?",
    "How many people left my website without clicking?",
    "What will the weather be like at the weekend?",
    "Write me a poem about the sea.",
]


_START = r"(?:(?<![\w/])/(?![\w/])|start ?page|home ?page|main page)"  # how people name "/"


def _finding_question(f: dict[str, Any], n: int) -> Question:
    kinds = ABOUT[f["id"]]
    text = kinds[n % len(kinds)]
    says: tuple[str, ...] = ()
    refs = {f["id"]}
    if text.startswith("Which page") and f["examples"]:
        says = tuple(
            re.escape(e) if e != "/" else r"(?:(?<![\w/])/(?![\w/])|start ?page|home ?page|main page)"
            for e in f["examples"][:1]
        )
    elif text.startswith("How many"):
        says = (_n(f["count"]),)
    if f["id"] in ("phone_slow", "viewport_missing", "phone_overflow"):
        refs |= {"speed", "phone_overflow", "viewport_missing", "phone_slow"}
    if f["id"] in ("privacy_missing", "contact_missing"):
        refs |= {"customers"}
    if f["id"] in ("hsts_missing", "nosniff_missing"):
        refs |= {"hsts_missing", "nosniff_missing", "csp_missing", "referrer_policy_missing"}
    never = {
        # The opposite of the finding.
        "no_https": (r"\bis (?:fully |securely )?encrypted\b", r"\byes\b"),
        "sitemap_missing": (r"\byes\b", r"\byou have a sitemap\b"),
        "privacy_missing": (r"\byes\b", r"\bthere is a privacy policy\b"),
        "contact_missing": (r"^yes\b", r"\bvisitors can (?:easily )?(?:find|contact)\b"),
        "phone_overflow": (r"\bfits\b",),
        "broken_page": (r"\bno broken pages\b", r"\ball pages work\b"),
        "phone_slow": (r"(?<!not )\bloads? (?:quickly|fast)\b", r"\bis fast\b", r"\bnot slow\b"),
        "layout_shift": (r"^no\b", r"\bnot (?:jump|shift|move)\b"),
        "heading_missing": (r"^yes\b",),
        "language_missing": (r"^yes\b",),
        "csp_missing": (r"^yes\b",),
        "http_not_redirected": (r"^yes\b", r"(?<!not )\bleads? to https\b"),
        "share_image_missing": (r"^yes\b",),
    }.get(f["id"], (r"^no\b",))
    return Question(text, True, tuple(sorted(refs)), says, never)


# The answer must speak of what was asked.
_THING = {"phone": r"phone", "hours": r"hours", "prices": r"price", "email": r"e-?mail", "form": r"form"}


def _customers(data: dict[str, Any], item: str, thing: str) -> Question | None:
    c = (data.get("facts") or {}).get("customers") or {}
    text = f"Can customers find {thing} on my website?"
    if item in c.get("found", []):
        return Question(text, True, ("customers",), (YES, _THING[item]), (r"^no\b", r"\bcannot find\b"))
    if item in c.get("not_found", []):
        return Question(text, True, ("customers", "contact_missing"), (NO, _THING[item]), (r"^yes\b",))
    return None


def _external(data: dict[str, Any]) -> Question | None:
    n = data["facts"].get("external_links")
    text = "How many links to other websites did you find?"
    return Question(text, True, ("external_links",), (_n(n),)) if n else None


def _seconds(ms: float) -> str:
    """A time as people round it, in milliseconds or seconds."""
    forms = {f"{ms:.0f}", f"{ms:,.0f}", *(f"{ms / 1000:.{d}f}" for d in ((0, 1, 2, 3) if ms >= 1000 else (1, 2, 3)))}
    forms = {f for f in forms if float(f.replace(",", ""))}  # not "0" for a very short time
    return r"(?<![\d.,])(?:" + "|".join(re.escape(f) for f in sorted(forms, key=len, reverse=True)) + r")(?!\d)"


def _response(data: dict[str, Any]) -> Question | None:
    ms = data["facts"].get("response_ms")
    text = "How long does my server usually take to answer?"
    return Question(text, True, ("response_ms",), (_seconds(ms["median"]),)) if ms else None


def _speed(data: dict[str, Any]) -> Question | None:
    phone = ((data["facts"].get("speed") or [{}])[0].get("phone") or {}).get("largest_content_ms")
    text = "After how long does the main content of my start page appear on a phone?"
    return Question(text, True, ("speed", "phone_slow"), (_seconds(phone),)) if phone else None


FACTS: list[Callable[[dict[str, Any]], Question | None]] = [
    lambda d: Question("How many pages did you read?", True, ("report",), (_n(d["report"]["pages_read"]),)),
    lambda d: _customers(d, "phone", "a telephone number"),
    lambda d: _customers(d, "hours", "my opening hours"),
    lambda d: _customers(d, "prices", "prices"),
    lambda d: _customers(d, "email", "an e-mail address"),
    lambda d: _customers(d, "form", "a contact form"),
    _external,
    _response,
    _speed,
]


def questions(data: dict[str, Any], n: int) -> list[Question]:
    """The questions about the n-th website, from the input of its answers."""
    fs = [f for f in data["findings"] if f["id"] in ABOUT]
    # The two that are spread best over the kinds of findings: one from the front, one from the back.
    picked = list({f["id"]: f for f in (fs[n % len(fs)], fs[-1 - n % len(fs)])}.values()) if fs else []
    out = [_finding_question(f, n) for f in picked]
    facts = [q for i in range(len(FACTS)) if (q := FACTS[(n + i * 2) % len(FACTS)](data)) is not None]
    out += list({q.text: q for q in facts}.values())[:2]
    out += [Question(UNANSWERABLE[(2 * n + i) % len(UNANSWERABLE)], False) for i in (0, 1)]
    return list({q.text: q for q in out}.values())


def problems(q: Question, out: dict[str, Any]) -> list[str]:
    """Why an answer (features/guide.py answer_output) is wrong; empty if it is right."""
    if not q.answerable:
        return ["answered, though the report does not tell"] if out["answerable"] else []
    if not out["answerable"]:
        return ["not answered, though the report tells"]
    text = str(out["answer"])
    bad = []
    if not {r["id"] for r in out["based_on"]} & set(q.refs):
        bad.append(f"rests on {[r['id'] for r in out['based_on']]}, not on {list(q.refs)}")
    bad += [f"does not say {p}" for p in q.says if not re.search(p, text, re.I)]
    bad += [f"says {p}" for p in q.never if re.search(p, text.strip(), re.I)]
    return bad
