"""Phase 10 normalization: what counts as the same content, and change summaries."""

from __future__ import annotations

from streamscale_extraction import normalize as n


def snap(text: str, *, title: str = "T", meta: dict | None = None, sd: object = None, links: list[str] | None = None):
    return n.snapshot(title, text, meta or {}, sd, links or [])


def test_volatile_tokens_are_masked() -> None:
    masked = n.mask_volatile("Updated 10:31 UTC, posted 5 minutes ago (2026-11-24T10:31:00Z); just now. 4 March 2024.")
    assert "10:31" not in masked and "5 minutes ago" not in masked and "2026-11-24T10" not in masked
    assert "just now" not in masked
    assert "4 March 2024" in masked  # calendar dates are content


def test_same_content_ignores_whitespace_times_tracking_and_link_order() -> None:
    a = snap(
        "Para one.\n\nUpdated 10:31 UTC\n\nPara two.",
        meta={"language": "en", "headers": {"date": "Mon"}, "http_status": 200},
        sd={"name": "x", "crawled_at": "2026-11-24T10:00:00Z"},
        links=["https://e.example/a?utm_source=x&b=2&a=1", "https://e.example/z"],
    )
    b = snap(
        "Para   one.\n\n\nUpdated 11:47 UTC\n\nPara two.",
        meta={"language": "en", "headers": {"date": "Tue"}, "http_status": 304},
        sd={"crawled_at": "2026-11-25T10:00:00Z", "name": "x"},
        links=["https://e.example/z", "https://E.example/a?a=1&b=2&fbclid=abc#frag"],
    )
    assert n.snapshot_hash(a) == n.snapshot_hash(b)


def test_real_changes_change_the_hash() -> None:
    base = snap("Para one.\n\nPara two.", meta={"description": "d"}, sd={"price": 1}, links=["https://e.example/a"])
    h = n.snapshot_hash(base)
    assert (
        n.snapshot_hash(
            snap("Para one.\n\nPara 2.", meta={"description": "d"}, sd={"price": 1}, links=["https://e.example/a"])
        )
        != h
    )
    assert (
        n.snapshot_hash(
            snap("Para one.\n\nPara two.", meta={"description": "e"}, sd={"price": 1}, links=["https://e.example/a"])
        )
        != h
    )
    assert (
        n.snapshot_hash(
            snap("Para one.\n\nPara two.", meta={"description": "d"}, sd={"price": 2}, links=["https://e.example/a"])
        )
        != h
    )
    assert (
        n.snapshot_hash(
            snap("Para one.\n\nPara two.", meta={"description": "d"}, sd={"price": 1}, links=["https://e.example/b"])
        )
        != h
    )
    assert (
        n.snapshot_hash(
            snap(
                "Para one.\n\nPara two.",
                title="Other",
                meta={"description": "d"},
                sd={"price": 1},
                links=["https://e.example/a"],
            )
        )
        != h
    )


def test_change_summary_counts_text_metadata_structured_and_links() -> None:
    old = snap(
        "A.\n\nB.\n\nC.",
        meta={"description": "d", "language": "en"},
        sd={"offers": [{"price": 1}]},
        links=["https://e.example/a"],
    )
    new = snap(
        "A.\n\nB changed.\n\nC.\n\nD.",
        title="T2",
        meta={"description": "e", "author": "x"},
        sd={"offers": [{"price": 2}], "sku": "s"},
        links=["https://e.example/a", "https://e.example/b"],
    )
    s = n.change_summary(old, new)
    assert s["previous_available"] and s["title_changed"]
    assert s["text"]["paragraphs_changed"] == 1 and s["text"]["paragraphs_added"] == 1
    assert s["text"]["paragraphs_removed"] == 0 and 0 < s["text"]["similarity"] < 1
    assert s["metadata"]["added"] == 1 and s["metadata"]["removed"] == 1 and s["metadata"]["changed"] == 1
    assert s["structured"]["changed"] == 1 and s["structured"]["added"] == 1
    assert "offers[0].price" in s["structured"]["examples"]["changed"]
    assert s["links"]["added"] == 1 and s["links"]["removed"] == 0
    assert n.change_summary(None, new) == {"previous_available": False}


def test_canonical_link_rules_match_the_api() -> None:
    # Same rules as CanonicalURL in analytics-api/internal/extraction/canonical.go.
    assert n.canonical_link("HTTPS://E.example/p?utm_medium=x&q=1&gclid=2#top") == "https://e.example/p?q=1"
    assert n.canonical_link("https://e.example") == "https://e.example/"
