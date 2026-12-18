"""Phase 15.1: what customers look for on a page."""

from __future__ import annotations

import json
from typing import Any

import lxml.html
import pytest

from streamscale_extraction.connectors.customer import customer_facts, language, mask, visible_text, word_count

URL = "https://shop.example/"
ENGLISH = "We are the shop for boats and this is what you need to know about our harbour and the islands in it. "


def facts(body: str, head: str = "", lang: str = "en") -> dict[str, Any]:
    doc = lxml.html.document_fromstring(
        f'<html lang="{lang}"><head>{head}</head><body><p>{ENGLISH}</p>{body}</body></html>'
    )
    jsonld = [json.loads(s.text) for s in doc.iter("script") if s.get("type") == "application/ld+json"]
    return customer_facts(doc, URL, jsonld)


@pytest.mark.parametrize(
    "body,item",
    [
        ('<a href="tel:+4930123456">Call</a>', "phone"),
        ("<nav><p>Tel: 030 / 123 45 67</p></nav>", "phone"),
        ("<p>Ring us at (555) 123-4567 today</p>", "phone"),
        ("<p>+44 20 7946 0958</p>", "phone"),
        ('<a href="mailto:info@shop.example">Write</a>', "email"),
        ("<footer>info@shop.example</footer>", "email"),
        ('<a href="/cdn-cgi/l/email-protection#ab12">[email protected]</a>', "email"),
        ("<form><input name=q><textarea></textarea></form>", "form"),
        ("<address>1 Harbour</address>", "address"),
        ("<p>Visit us: 12 Harbour Street, Hull</p>", "address"),
        ("<p>Hafenstraße 12, 20459 Hamburg</p>", "address"),
        ("<p>24 rue du Port, Brest</p>", "address"),
        ('<iframe src="https://www.google.com/maps/embed?pb=1"></iframe>', "map"),
        ('<a href="https://maps.app.goo.gl/x1">Find us</a>', "map"),
        ("<h2>Opening hours</h2>", "hours"),
        ("<h2>Öffnungszeiten</h2>", "hours"),
        ("<p>from €12</p>", "prices"),
        ("<p>ab 12,50 EUR</p>", "prices"),
        ('<script type="application/ld+json">{"@type":"LocalBusiness","telephone":"1"}</script>', "phone"),
        ('<div itemscope itemtype="https://schema.org/Product"><span itemprop="price">5</span></div>', "prices"),
    ],
)
def test_found(body: str, item: str) -> None:
    assert facts(body)["has"] == [item]


@pytest.mark.parametrize(
    "body",
    [
        '<a href="mailto:?subject=Look">Share by e-mail</a>',
        "<form><input type=search></form>",
        "<address>The editors</address>",
        "<p>Article 2024-2025, order 1234567890123</p>",
        "<script>var a = 'info@shop.example', p = '€5'</script>",
        "<p>In 1999 we had 12 boats and 300 guests</p>",
    ],
)
def test_not_guessed(body: str) -> None:
    assert facts(body)["has"] == []


@pytest.mark.parametrize(
    "link,topic",
    [
        ('<a href="/kontakt">Schreiben Sie</a>', "contact"),
        ('<a href="/p/7">Contact us</a>', "contact"),
        ('<a href="/about-us.html">Our story</a>', "about"),
        ('<a href="/x">Über uns</a>', "about"),
        ('<a href="/x">O nas</a>', "about"),
        ('<a href="https://legal.example/policy/99">Privacy Policy</a>', "privacy"),
        ('<a href="/datenschutz/">DS</a>', "privacy"),
        ('<a href="/x">Allgemeine Geschäftsbedingungen</a>', "terms"),
        ('<a href="/x">Mentions légales</a>', "legal"),
        ('<a href="/x">Impressum</a>', "legal"),
    ],
)
def test_links(link: str, topic: str) -> None:
    assert list(facts(link)["links"]) == [topic]


def test_links_that_are_something_else() -> None:
    assert (
        facts(
            '<a href="/contact-lenses">Contact lenses</a><a href="/blog/9">What nobody says about privacy online</a>'
            '<a href="#contact">Contact</a><a href="/x">über den Hafen</a><a href="http://[bad">Contact</a>'
        )["links"]
        == {}
    )


def test_link_targets_carry_no_parameters_or_credentials() -> None:
    f = facts('<a href="https://u:p@shop.example/contact?token=secret#form">Contact</a>')
    assert f["links"] == {"contact": "https://shop.example/contact"}


def test_social_profiles_not_share_buttons() -> None:
    f = facts(
        '<a href="https://www.facebook.com/harbourshop">F</a><a href="https://www.facebook.com/sharer/sharer.php?u=x">Share</a>'
        '<a href="https://twitter.com/intent/tweet?text=x">Tweet</a><a href="https://m.youtube.com/@shop">Y</a>'
        '<a href="https://instagram.com/">I</a>'
    )
    assert f["social"] == ["facebook", "youtube"]


def test_structured_data_types_and_no_values() -> None:
    data = {
        "@graph": [
            {
                "@type": ["Store", "https://schema.org/LocalBusiness"],
                "telephone": "+49 30 998877",
                "email": "boss@shop.example",
            },
            {
                "@type": "<script>",
                "openingHours": "Mo-Fr 9-17",
                "address": {"@type": "PostalAddress", "streetAddress": "Kai 1"},
            },
        ]
    }
    f = facts(f'<script type="application/ld+json">{json.dumps(data)}</script>')
    assert f["has"] == ["address", "email", "hours", "phone"]
    assert set(f["types"]) == {"Store", "LocalBusiness", "PostalAddress"}
    assert not any(v in json.dumps(f) for v in ("998877", "boss", "Kai"))


def test_language_is_that_of_the_text() -> None:
    german = (
        "Wir sind der Laden für Boote und das ist alles was Sie über den Hafen und die Inseln wissen müssen bei uns. "
    )
    chinese = "我们是 一家 船 店 " * 10
    assert language(german, "en") == ("de", True)
    assert language(ENGLISH, None) == ("en", True)
    assert language("Short text", "fr-CA") == ("fr", True)
    assert language("Short text", None) == (None, False)
    assert language("Short text", "sv") == ("sv", False)
    assert language(chinese, "en") == (None, False)  # a template's declaration
    assert language(
        "Vi är butiken för båtar och det här är allt som ni behöver veta om hamnen och öarna " * 2, "sv"
    ) == ("sv", False)


def test_words() -> None:
    assert word_count("three short words") == 3
    assert word_count("我们是一家小船店") == 4
    assert word_count("") == 0


def test_visible_text_is_complete_and_bounded() -> None:
    doc = lxml.html.document_fromstring("<body>a<nav>b<script>no</script>c</nav>d<svg><title>no</title></svg>e</body>")
    assert visible_text(doc).split() == ["a", "b", "c", "d", "e"]
    deep = lxml.html.document_fromstring("<body>" + "<div>x" * 50_000)
    assert len(visible_text(deep)) <= 200_000


def test_lead_has_no_addresses_or_numbers_and_ends_at_a_word() -> None:
    from streamscale_extraction.connectors.customer import LEAD_CHARS, lead

    s = lead("Fresh  bread\nevery day. Call +44 20 7946 0958 or write to boss@shop.example. " + "Sourdough rye " * 40)
    assert s is not None and s.startswith("Fresh bread every day. Call [telephone] or write to [e-mail].")
    assert "7946" not in s and "boss" not in s
    assert len(s) <= LEAD_CHARS and s.endswith(("Sourdough", "rye"))
    assert lead("   ") is None


@pytest.mark.parametrize(
    "text,masked",
    [
        ("Call us on 030 1234567 today", "Call us on [telephone] today"),
        ("Ring 0161 496 0000.", "Ring [telephone]."),
        ("or (030) 12 34 56-7", "or [telephone]"),
        ("US: 555 123 4567", "US: [telephone]"),
        ("Phone: +44 20 7946 0958", "[telephone]"),
        *[(t, t) for t in ["Open 9-17 since 1998, 12.03.2024, order 4711, 2 for 1.50"]],
    ],
)
def test_mask_hides_telephone_numbers_in_their_usual_forms(text: str, masked: str) -> None:
    assert mask(text) == masked
