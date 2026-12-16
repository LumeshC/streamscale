"""Pages whose content PostgreSQL cannot hold (2026-12-15 review: one such page was retried
forever and blocked every job behind it)."""

from __future__ import annotations

import json

import pytest

from streamscale_extraction import contract
from streamscale_extraction.clean import clean
from streamscale_extraction.errors import InfraError, ResultRejected
from tests.conftest import CONTRACT_DIR, Harness, Site, fixture_bytes, job_message
from tests.unit.test_worker import URL, assert_valid, incoming, setup_source


def test_clean_values() -> None:
    doc = {"a\x00": ["x\x00y", float("nan"), float("-inf"), 1.5, None, True], "s": "\ud800", "ok": {"n": 1}}
    got, changed = clean(doc)
    assert changed
    assert got == {"a�": ["x�y", None, None, 1.5, None, True], "s": "�", "ok": {"n": 1}}
    json.dumps(got, allow_nan=False, ensure_ascii=False).encode()
    same = {"a": [1, "é", "😀"]}
    assert clean(same) == (same, False) and clean(same)[0] is same


def test_clean_keeps_fields_whose_names_collide() -> None:
    got, _ = clean(json.loads(r'{"a\u0000": 1, "a\ufffd": 2, "a\ud800": 3}'))
    assert sorted(got.values()) == [1, 2, 3]


@pytest.mark.parametrize(
    "body,content_type",
    [
        (b'{"name": "a\\u0000b", "k\\u0000": 1}', "application/json"),
        (b'{"v": NaN, "w": [Infinity, -Infinity, 1e999]}', "application/json"),
        (b'{"v": "\\ud800"}', "application/json"),
        (b"id,name\n1,a\x00b\n2,c\n3,d\n", "text/csv"),
    ],
)
def test_unstorable_values_are_replaced_and_reported(
    site: Site, harness: Harness, body: bytes, content_type: str
) -> None:
    site.add(URL, body, headers={"content-type": content_type})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))

    src = harness.db.sources[doc["source_id"]]
    assert src["status"] == "succeeded", src["last_error_message"]
    _, r = harness.db.results[doc["source_id"]]
    stored = json.dumps(
        [r.title, r.text_excerpt, r.structured_data, r.metadata, r.normalized, r.links, r.search_text],
        allow_nan=False,
        ensure_ascii=False,
    )
    stored.encode()
    assert "\\u0000" not in stored
    assert [w["code"] for w in r.warnings].count("content_cleaned") == 1
    result = json.loads(next(v for k, v in harness.store.objects.items() if k.endswith("result.json"))[0])
    contract.validate(CONTRACT_DIR, "result", result)
    assert any(v[0] == body for v in harness.store.objects.values())  # the raw file is untouched
    assert_valid(harness)


def test_large_structured_artifact_is_valid_json(site: Site, harness: Harness) -> None:
    body = b'{"v": NaN, "pad": "' + b"x" * 300_000 + b'"}'
    site.add(URL, body, headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    _, r = harness.db.results[doc["source_id"]]
    assert r.structured_object_key is not None

    def refuse(c: str) -> None:
        raise AssertionError(c)

    assert json.loads(harness.store.objects[r.structured_object_key][0], parse_constant=refuse)["v"] is None


@pytest.mark.parametrize("exc", [ResultRejected(RuntimeError("secret page text")), ValueError("secret page text")])
def test_rejected_result_fails_the_source_once(
    site: Site, harness: Harness, caplog: pytest.LogCaptureFixture, exc: Exception
) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)

    def reject(*_: object, **__: object) -> str:
        raise exc

    harness.db.persist_success = reject  # type: ignore[method-assign]
    harness.worker.handle(incoming(doc))  # returns: the caller commits and moves on
    src = harness.db.sources[doc["source_id"]]
    assert (src["status"], src["last_error_code"], src["last_error_class"]) == (
        "failed",
        "unstorable_content",
        "permanent",
    )
    assert harness.producer.topics() == ["extraction.failed", "extraction.processed"]
    assert_valid(harness)
    assert "secret page text" not in caplog.text + str(src["last_error_message"])


def test_outage_is_still_retried(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.db.fail_persist = InfraError("postgres", ConnectionError("down"))
    with pytest.raises(InfraError):
        harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["status"] == "running" and harness.producer.sent == []
