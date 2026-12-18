"""What customers look for on a page of a website report (Phase 15.1). Only whether something is there:
telephone numbers, e-mail addresses and postal addresses are never returned."""

from __future__ import annotations

import re
from collections.abc import Iterator
from typing import Any
from urllib.parse import unquote, urljoin, urlsplit

MAX_CHARS = 200_000  # of visible text looked at
MAX_LINKS = 3000
_MAX_NODES = 5000  # of structured data

# Links by topic: the words of a short link text or of the last part of the path. Alternatives are separated
# by commas; all words of one must occur.
_TOPICS = {
    "contact": "contact, contacts, contactus, kontakt, kontaktformular, contactez, contacto, contactanos, contáctanos, "
    "contatti, contattaci, contato, contactos, contacteer",
    "about": "about, aboutus, über uns, ueber uns, unternehmen, propos, nosotros, quienes, quiénes, chi siamo, sobre, "
    "over ons, o nas, o firmie",
    "privacy": "privacy, datenschutz, datenschutzerklärung, datenschutzerklaerung, datenschutzhinweise, "
    "confidentialité, confidentialite, rgpd, gdpr, dsgvo, privacidad, privacidade, riservatezza, privacybeleid, "
    "privacyverklaring, prywatności, prywatnosci",
    "terms": "terms, agb, nutzungsbedingungen, geschäftsbedingungen, cgv, cgu, términos, terminos, condiciones, "
    "termini, condizioni, termos, voorwaarden, regulamin",
    "legal": "impressum, imprint, legal, légales, legales, legali, colofon",
}
_TOPIC_WORDS = {t: [frozenset(a.split()) for a in w.split(",")] for t, w in _TOPICS.items()}
_OTHER_MEANING = {"lens", "lenses"}  # an optician's contact lenses
_WORD = re.compile(r"[^\W\d_]+")
_SPACE = re.compile(r"\s+")

# The most common words of the languages whose words are known here. They tell the language of a text: the
# declared one is often that of the template.
_COMMON = {
    "en": "the and of to in is for you your we our with on are this",
    "de": "der die das und in den von zu mit ist für sie wir auf ein",
    "fr": "le la les et des de du en un une pour vous nous est sur",
    "es": "el la los las y de en que un una para con por su es",
    "it": "il la di e che per un una con del della sono le gli nostro",
    "pt": "o a os as e de do da em que um uma para com não",
    "nl": "de het een en van in is voor op met zijn wij je dat ons",
    "pl": "i w na z do się jest nie to że oraz dla od przez nas",
}
_COMMON_WORDS = {lang: frozenset(w.split()) for lang, w in _COMMON.items()}
_MIN_WORDS = 20  # fewer do not tell a language

_EMAIL = re.compile(r"[\w.+-]{1,64}@[\w-]{1,63}(?:\.[\w-]{2,63}){1,4}")
_PHONE = re.compile(
    r"(?:\b(?:tel|telefon|telefono|teléfono|telefone|telefoon|téléphone|phone|call us|fon|hotline|mobile?)\b|[☎📞])"
    r"\W{0,5}\+?\(?\d[\d\s()/.-]{6,18}\d"
    r"|(?<![\w+])(?:\+|00)[1-9]\d{0,2}[\s()./-]{0,3}\d[\d\s()/.-]{5,16}\d"
    r"|(?<!\d)(?:\(\d{3}\)\s?|\d{3}-)\d{3}-\d{4}(?!\d)",
    re.I,
)
_HOURS = re.compile(
    r"\b(?:opening (?:hours|times)|(?:business|store|office|our) hours|hours of operation|öffnungszeiten|sprechzeiten|"
    r"(?:heures|horaires) d.ouverture|nos horaires|horarios?\b|orari\b|orario di apertura|horário|openingstijden|"
    r"openingsuren|godziny otwarcia)",
    re.I,
)
_PRICE = re.compile(r"[€£$₹¥]\s?\d|\d\s?(?:[€£]|zł\b|(?:EUR|USD|GBP|CHF|PLN)\b)")
_STREET = re.compile(
    r"\b\d{1,5}[a-z]?\s+(?:[A-Z][\w.'-]{0,30}\s+){1,3}(?:Street|St|Road|Rd|Avenue|Ave|Lane|Ln|Drive|Dr|Boulevard|Blvd|Square|Way)\b"
    r"|\b[A-ZÄÖÜ][\w-]{0,40}(?:straße|strasse|str\.|weg|platz|gasse|allee|straat|laan|plein)\s+\d{1,4}\b"
    r"|\b\d{1,4}(?:\s?bis)?,?\s+(?:rue|avenue|boulevard|place|chemin|quai)\s+\w"
    r"|\b(?:Calle|Avenida|Plaza|Paseo|Via|Viale|Piazza|Corso|Rua|Travessa|ul\.|al\.)\s+[^\d\n]{2,40}\d{1,4}\b"
)
_MAPS = re.compile(
    r"^https?://(?:maps\.google\.[a-z.]+/|(?:www\.)?google\.[a-z.]+/maps|maps\.app\.goo\.gl/|goo\.gl/maps|"
    r"(?:www\.)?openstreetmap\.org/|maps\.apple\.com/|(?:www\.)?bing\.com/maps)",
    re.I,
)
_SOCIAL = {
    "facebook.com": "facebook",
    "instagram.com": "instagram",
    "linkedin.com": "linkedin",
    "youtube.com": "youtube",
    "x.com": "x",
    "twitter.com": "x",
    "tiktok.com": "tiktok",
    "pinterest.com": "pinterest",
    "wa.me": "whatsapp",
    "whatsapp.com": "whatsapp",
}
# Links that share the page itself are not a profile.
_SHARING = re.compile(r"/(?:sharer|share|intent|sharearticle|pin/create)\b", re.I)
_TYPE = re.compile(r"^[A-Za-z]{1,60}$")
_STRUCTURED = {
    "telephone": "phone",
    "email": "email",
    "address": "address",
    "streetaddress": "address",
    "openinghours": "hours",
    "openinghoursspecification": "hours",
    "price": "prices",
    "lowprice": "prices",
    "pricerange": "prices",
    "hasmap": "map",
}
_HIDDEN = {"script", "style", "noscript", "template", "svg"}
# Chinese, Japanese and Korean are written without spaces or with other word lengths.
_CJK = re.compile(r"[぀-ヿ㐀-䶿一-鿿가-힯]")


LEAD_CHARS = 300


# For masking, more than _PHONE: a run of digit groups that looks like a number to call. Masking a date or an
# order number by mistake costs little; a telephone number that stays costs privacy.
_DIGIT_RUN = re.compile(r"(?<![\w.,])(?:\+|\(?0)?\d[\d\s()/.-]{5,20}\d(?![\w])")


def _digit_run(m: re.Match[str]) -> str:
    run = m.group(0)
    digits = sum(c.isdigit() for c in run)
    local = run.lstrip("(").startswith(("+", "0"))
    # 7 digits from a "+" or "0" on (030 1234567), 9 otherwise (555 123 4567); a date has 8 and no leading 0 run.
    if digits > 15 or digits < (7 if local else 9) or re.fullmatch(r"\d{1,2}[./-]\d{1,2}[./-]\d{2,4}", run):
        return run
    return "[telephone]"


def mask(text: str) -> str:
    """Text without e-mail addresses and telephone numbers: a report keeps only whether they are there."""
    return _DIGIT_RUN.sub(_digit_run, _PHONE.sub("[telephone]", _EMAIL.sub("[e-mail]", text)))


def lead(text: str) -> str | None:
    """The first words of a page's text (Phase 15.3: material for suggested titles and descriptions)."""
    s = mask(" ".join(text.split()))
    if len(s) > LEAD_CHARS:
        cut = s.rfind(" ", 0, LEAD_CHARS)
        s = s[: cut if cut > LEAD_CHARS // 2 else LEAD_CHARS]
    return s or None


def word_count(text: str) -> int:
    """Words of a text; in Chinese, Japanese and Korean two characters count as one."""
    rest, signs = _CJK.subn(" ", text)
    return len(rest.split()) + signs // 2


def visible_text(doc: Any) -> str:
    """The text of the whole page, navigation and footer included."""
    parts: list[str] = []
    size = 0

    def walk(el: Any) -> None:
        nonlocal size
        stack = [(el, False)]
        while stack and size < MAX_CHARS:
            node, done = stack.pop()
            if done:
                text = node.tail
            elif isinstance(node.tag, str) and node.tag not in _HIDDEN:
                text = node.text
                stack.append((node, True))
                stack.extend((c, False) for c in reversed(node))
            else:
                text = node.tail
            if text:
                parts.append(text)
                size += len(text)

    body = doc.find("body")
    walk(body if body is not None else doc)
    return _SPACE.sub(" ", " ".join(parts))[:MAX_CHARS]


def language(text: str, declared: str | None) -> tuple[str | None, bool]:
    """The language of a page, and whether its words are known here."""
    d = (declared or "").strip().lower().replace("_", "-").split("-")[0]
    d = d if re.fullmatch(r"[a-z]{2,3}", d) else ""
    words = [w.lower() for w in _WORD.findall(text[:20_000])]
    if len(words) < _MIN_WORDS:
        return d or None, d in _COMMON_WORDS
    hits = {lang: sum(w in common for w in words) for lang, common in _COMMON_WORDS.items()}
    best = max(hits, key=lambda k: (hits[k], k == d))
    if hits[best] * 100 >= len(words) * 8:
        return best, True
    return (d or None) if d not in _COMMON_WORDS else None, False


def _topics(text: str, path: str) -> Iterator[str]:
    last = unquote(path.rstrip("/").rsplit("/", 1)[-1])
    for s in (text, last):
        words = [w.lower() for w in _WORD.findall(s[:200]) if w.lower() not in ("html", "htm", "php", "aspx")]
        if not 0 < len(words) <= 4:
            continue
        have = set(words)
        for topic, alternatives in _TOPIC_WORDS.items():
            if any(a <= have for a in alternatives) and not have & _OTHER_MEANING:
                yield topic


def _structured(blocks: list[Any], has: set[str], types: dict[str, None]) -> None:
    stack, seen = list(blocks), 0
    while stack and seen < _MAX_NODES:
        node = stack.pop()
        seen += 1
        if isinstance(node, list):
            stack.extend(node)
        elif isinstance(node, dict):
            t = node.get("@type")
            for name in t if isinstance(t, list) else [t]:
                if isinstance(name, str) and _TYPE.match(name.rsplit("/", 1)[-1]):
                    types[name.rsplit("/", 1)[-1]] = None
            for k, v in node.items():
                if v and (item := _STRUCTURED.get(str(k).lower())):
                    has.add(item)
                if isinstance(v, dict | list):
                    stack.append(v)


def customer_facts(doc: Any, base: str, jsonld: list[Any]) -> dict[str, Any]:
    """What a customer finds on a page: has (items on the page itself), links (pages by topic), social, types."""
    has: set[str] = set()
    types: dict[str, None] = {}
    links: dict[str, str] = {}
    social: dict[str, None] = {}
    _structured(jsonld, has, types)
    for el in doc.iter():
        if not isinstance(el.tag, str):
            continue
        prop = (el.get("itemprop") or "").lower()
        if prop in _STRUCTURED:
            has.add(_STRUCTURED[prop])
        for t in (el.get("itemtype") or "").split():
            if _TYPE.match(t.rsplit("/", 1)[-1]):
                types[t.rsplit("/", 1)[-1]] = None
        if el.get("data-cfemail"):  # hidden from harvesters by Cloudflare, shown to visitors
            has.add("email")
        if el.tag == "form" and next(el.iter("textarea"), None) is not None:
            has.add("form")
        elif el.tag == "iframe" and _MAPS.match(urljoin_safe(base, el.get("src"))):
            has.add("map")
        elif el.tag == "address" and re.search(r"\d", el.text_content()):
            has.add("address")
    for n, a in enumerate(doc.iter("a")):
        if n >= MAX_LINKS:
            break
        href = (a.get("href") or "").strip()
        if href[:4].lower() == "tel:":
            has.add("phone")
        elif href[:7].lower() == "mailto:":
            if "@" in href.split("?", 1)[0]:  # without an address it shares the page
                has.add("email")
        elif "/cdn-cgi/l/email-protection" in href:
            has.add("email")
        else:
            url = urljoin_safe(base, href)
            if not url.startswith(("http://", "https://")) or href.startswith("#"):
                continue
            u = urlsplit(url)
            if _MAPS.match(url):
                has.add("map")
                continue
            host = (u.hostname or "").removeprefix("www.").removeprefix("m.")
            name = next((v for k, v in _SOCIAL.items() if host == k or host.endswith("." + k)), None)
            if name:
                if u.path.strip("/") and not _SHARING.search(u.path):
                    social[name] = None
                continue
            for topic in _topics(_SPACE.sub(" ", a.text_content()).strip(), u.path):
                links.setdefault(topic, f"{u.scheme}://{u.netloc.rpartition('@')[2]}{u.path}"[:2048])
    text = visible_text(doc)
    for item, pattern in (
        ("email", _EMAIL),
        ("phone", _PHONE),
        ("hours", _HOURS),
        ("prices", _PRICE),
        ("address", _STREET),
    ):
        if item not in has and pattern.search(text):
            has.add(item)
    lang, known = language(text, doc.get("lang") or doc.get("xml:lang"))
    return {
        "has": sorted(has),
        "links": links,
        "social": sorted(social),
        "types": list(types)[:10],
        "language": lang,
        "words_known": known,
    }


def urljoin_safe(base: str, href: str | None) -> str:
    """The absolute address, or "" if it is not one."""
    try:
        url = urljoin(base, (href or "").strip())
        urlsplit(url).hostname  # noqa: B018 - raises for a malformed host
    except ValueError:
        return ""
    return url if len(url) <= 2048 else ""
