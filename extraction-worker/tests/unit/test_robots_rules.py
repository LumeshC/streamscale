"""robots.txt after RFC 9309, with the examples of its section 5 and Google's documentation."""

import time

import pytest

from streamscale_extraction.robots_rules import Rules


def allows(text: str, path: str, robot: str = "StreamScaleBot") -> bool:
    return Rules(text, robot).allows("https://a.example" + path)


@pytest.mark.parametrize(
    "rules,path,want",
    [
        # The most specific rule decides, not the first one.
        ("Disallow: /wp-admin/\nAllow: /wp-admin/admin-ajax.php", "/wp-admin/admin-ajax.php", True),
        ("Disallow: /wp-admin/\nAllow: /wp-admin/admin-ajax.php", "/wp-admin/users.php", False),
        ("Allow: /\nDisallow: /private", "/private/a", False),
        ("Allow: /page\nDisallow: /page", "/page", True),
        # Wildcards.
        ("Disallow: /*?", "/list?page=2", False),
        ("Disallow: /*?", "/list", True),
        ("Disallow: /*.pdf$", "/a/b.pdf", False),
        ("Disallow: /*.pdf$", "/a/b.pdf?x=1", True),
        ("Disallow: *.gif", "/a/b.gif.html", False),
        ("Disallow: /a*b*c$", "/a-b-c-b-c", False),
        ("Disallow: /a*bc$", "/abc/b", True),
        ("Disallow: /ab*b$", "/ab", True),
        ("Disallow: /fish$", "/fish/", True),
        ("Disallow: /$", "/", False),
        ("Disallow: /$", "/a", True),
        # Spellings of the same path.
        ("Disallow: /%7Ejoe/", "/~joe/x", False),
        ("Disallow: /caf\u00e9", "/caf%c3%a9", False),
        ("Disallow: /a%2fb", "/a/b", True),
        # Nothing to obey.
        ("Disallow:", "/x", True),
        ("", "/x", True),
        ("Disallow: /", "/robots.txt", True),
        ("Noindex: /x\nwhatever", "/x", True),
    ],
)
def test_rules(rules: str, path: str, want: bool) -> None:
    assert allows("User-agent: *\n" + rules, path) is want


def test_groups() -> None:
    text = """\ufeffDisallow: /nobody
User-Agent: otherbot
User-agent: streamscalebot/1.0

Disallow: /ours   # a comment
Sitemap: https://a.example/one.xml
User-agent: *
Disallow: /
Crawl-delay: 9

User-agent: StreamScaleBot
Crawl-delay: 2.5
Disallow: /too
sitemap: https://a.example/two.xml
"""
    r = Rules(text, "StreamScaleBot")
    got = {p: r.allows("https://a.example" + p) for p in ("/", "/nobody", "/ours", "/too")}
    assert got == {"/": True, "/nobody": True, "/ours": False, "/too": False}
    assert r.crawl_delay == 2.5
    assert r.sitemaps == ["https://a.example/one.xml", "https://a.example/two.xml"]
    other = Rules(text, "SomeBot")
    assert not other.allows("https://a.example/x") and other.crawl_delay == 9
    assert allows("User-agent: StreamScale\nDisallow: /", "/")  # another robot, although the name begins alike


@pytest.mark.parametrize("value", ["nan", "inf", "-1", "1e9", "", "soon"])
def test_useless_crawl_delay(value: str) -> None:
    assert Rules(f"User-agent: *\nCrawl-delay: {value}", "x").crawl_delay == 0


def test_a_hostile_file_takes_no_time() -> None:
    text = "User-agent: *\n" + ("Disallow: /" + "*a" * 200 + "b$\n") * 1200
    start = time.monotonic()
    assert allows(text, "/" + "a" * 2000)
    assert time.monotonic() - start < 3
