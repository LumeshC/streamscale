from __future__ import annotations

import json
from datetime import UTC, datetime, timedelta

import pytest

from streamscale_extraction import contract
from streamscale_extraction.errors import InfraError
from streamscale_extraction.worker import Delay, Incoming, retry_delay_s
from tests.conftest import CONTRACT_DIR, Harness, Site, fixture_bytes, job_message

URL = "https://site.example/article?token=SECRET123"


def incoming(doc: dict, offset: int = 5, topic: str = "extraction.jobs") -> Incoming:
    return Incoming(topic, 0, offset, doc["source_id"], json.dumps(doc).encode())


def setup_source(h: Harness, doc: dict, **kw: object) -> None:
    h.db.add_source(doc["source_id"], max_attempts=doc["max_attempts"], **kw)  # type: ignore[arg-type]


def assert_valid(h: Harness) -> None:
    for topic, key, value, headers in h.producer.sent:
        if topic == "extraction.dlq":
            continue
        doc = json.loads(value)
        contract.validate_message(CONTRACT_DIR, doc)
        assert len(value) < 64 * 1024 and headers["schema_version"] == "1"
        assert key == doc["source_id"]


def test_success_flow(site: Site, harness: Harness, caplog: pytest.LogCaptureFixture) -> None:
    site.add(URL, fixture_bytes("article.html"), headers={"content-type": "text/html"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))

    assert harness.db.sources[doc["source_id"]]["status"] == "succeeded"
    assert harness.producer.topics() == ["extraction.completed", "extraction.processed"]
    assert_valid(harness)
    done = harness.producer.docs("extraction.completed")[0]
    assert done["source_type"] == "html" and done["result_ref"].startswith("s3://test-bucket/extraction/v1/")
    assert done["message_id"] == contract.message_id(doc["source_id"], 1, contract.TYPE_ATTEMPT_SUCCEEDED)

    # result.json belongs to the job; raw and text are content-addressed per owner (Phase 10.2).
    keys = sorted(harness.store.objects)
    cas = [k for k in keys if k.startswith("extraction/v1/objects/")]
    assert len(cas) == 2 and len([k for k in keys if k.endswith("/result.json")]) == 1
    types = sorted(v[1] for k, v in harness.store.objects.items() if k in cas)
    assert types == ["application/octet-stream", "text/plain; charset=utf-8"]
    assert all(harness.db.objects[k] == "live" for k in cas)
    result = json.loads(next(v for k, v in harness.store.objects.items() if k.endswith("result.json"))[0])
    contract.validate(CONTRACT_DIR, "result", result)
    assert result["title"] == "StreamScale Fixture Article" and result["status"] == "succeeded"
    assert "SECRET123" not in caplog.text


def test_transient_failure_schedules_retry(site: Site, harness: Harness) -> None:
    site.add(URL, status=503, headers={"retry-after": "45"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))

    src = harness.db.sources[doc["source_id"]]
    assert src["status"] == "retry_scheduled" and src["last_error_code"] == "http_503"
    assert harness.producer.topics() == ["extraction.failed", "extraction.retry"]
    assert_valid(harness)
    failed = harness.producer.docs("extraction.failed")[0]
    retry = harness.producer.docs("extraction.retry")[0]
    assert failed["will_retry"] and failed["http_status"] == 503 and failed["error"]["class"] == "transient"
    assert retry["attempt"] == 2 and retry["previous_error"] == {"code": "http_503", "class": "transient"}
    delay = datetime.fromisoformat(retry["not_before"].replace("Z", "+00:00")) - datetime.now(UTC)
    assert timedelta(seconds=40) < delay <= timedelta(seconds=46)  # Retry-After honored


def test_retry_message_is_delayed_then_processed(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    future = (datetime.now(UTC) + timedelta(minutes=5)).isoformat().replace("+00:00", "Z")
    doc = job_message(URL, attempt=2, not_before=future)
    setup_source(harness, doc, status="retry_scheduled", attempts=1)
    with pytest.raises(Delay):
        harness.worker.handle(incoming(doc, topic="extraction.retry"))
    assert harness.producer.sent == [] and harness.db.sources[doc["source_id"]]["attempts"] == 1

    doc["not_before"] = (datetime.now(UTC) - timedelta(seconds=1)).isoformat().replace("+00:00", "Z")
    harness.worker.handle(incoming(doc, topic="extraction.retry"))
    assert harness.db.sources[doc["source_id"]]["status"] == "succeeded"


def test_exhausted_transient_goes_to_dlq(site: Site, harness: Harness) -> None:
    site.add(URL, status=502)
    doc = job_message(URL, attempt=3, max_attempts=3)
    setup_source(harness, doc, status="retry_scheduled", attempts=2)
    raw = incoming(doc, offset=42, topic="extraction.retry")
    harness.worker.handle(raw)

    assert harness.db.sources[doc["source_id"]]["status"] == "failed"
    assert harness.producer.topics() == ["extraction.failed", "extraction.processed", "extraction.dlq"]
    assert_valid(harness)
    dlq = harness.producer.sent[-1]
    assert dlq[2] == raw.value  # original bytes preserved
    h = dlq[3]
    assert h["dlq.reason"] == "retries_exhausted" and h["dlq.attempts"] == "3" and h["dlq.offset"] == "42"
    assert h["dlq.source_id"] == doc["source_id"] and h["dlq.original_topic"] == "extraction.retry"
    assert harness.producer.docs("extraction.processed")[0]["final_status"] == "failed"


def test_site_report_page_is_never_a_dead_letter(site: Site, harness: Harness) -> None:
    site.add(URL, status=502)
    doc = job_message(URL, attempt=2, max_attempts=2, api_key_id=contract.SITE_REPORT_CREDENTIAL)
    setup_source(harness, doc, status="retry_scheduled", attempts=1)
    harness.worker.handle(incoming(doc, topic="extraction.retry"))
    assert harness.db.sources[doc["source_id"]]["status"] == "failed"
    assert harness.producer.topics() == ["extraction.failed", "extraction.processed"]


def test_site_report_page_names_the_sitemaps(site: Site, harness: Harness) -> None:
    robots = "User-agent: *\nAllow: /\nSitemap: https://site.example/maps/all.xml\n"
    site.add("https://site.example/robots.txt", robots)
    site.add(URL, fixture_bytes("article.html"), headers={"content-type": "text/html"})
    for credential, want in (("k", None), (contract.SITE_REPORT_CREDENTIAL, ["https://site.example/maps/all.xml"])):
        doc = job_message(URL, api_key_id=credential)
        setup_source(harness, doc)
        harness.worker.handle(incoming(doc))
        key = next(k for k in harness.store.objects if doc["source_id"] in k and k.endswith("result.json"))
        assert json.loads(harness.store.objects[key][0])["metadata"].get("sitemaps") == want


@pytest.mark.parametrize("status,code", [(404, "not_found"), (403, "access_denied")])
def test_permanent_failure_no_retry_no_dlq(site: Site, harness: Harness, status: int, code: str) -> None:
    site.add(URL, status=status)
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["last_error_code"] == code
    assert harness.producer.topics() == ["extraction.failed", "extraction.processed"]
    assert_valid(harness)


def test_robots_disallow_is_permanent(site: Site, harness: Harness) -> None:
    site.add("https://site.example/robots.txt", "User-agent: *\nDisallow: /article\n")
    site.add(URL, "never fetched")
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["last_error_code"] == "robots_disallowed"
    assert URL not in site.hits


def test_robots_counts_for_redirects(site: Site, harness: Harness) -> None:
    site.add("https://other.example/robots.txt", "User-agent: *\nDisallow: /private\n")
    site.add(URL, status=302, headers={"location": "https://other.example/private/page"})
    site.add("https://other.example/private/page", "never fetched")
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["last_error_code"] == "robots_disallowed"
    assert URL in site.hits and "https://other.example/private/page" not in site.hits


def test_mislabeled_pdf_extracted_in_sandbox(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("mislabeled.pdf"), headers={"content-type": "text/html"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["status"] == "succeeded"
    assert harness.producer.docs("extraction.completed")[0]["source_type"] == "pdf"
    assert_valid(harness)


def test_unsafe_archive_is_permanent_failure(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("zipslip.zip"), headers={"content-type": "application/zip"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    src = harness.db.sources[doc["source_id"]]
    assert src["status"] == "failed" and src["last_error_code"] == "archive_unsafe"
    assert harness.producer.topics() == ["extraction.failed", "extraction.processed"]


@pytest.mark.parametrize(
    "value,reason",
    [
        (b"not json", "malformed_message"),
        (b"[1,2]", "malformed_message"),
        (json.dumps({"schema_version": 2, "source_id": "x"}).encode(), "unsupported_schema_version"),
        (json.dumps({"schema_version": 1, "message_type": "extraction.job"}).encode(), "malformed_message"),
    ],
)
def test_malformed_messages_go_to_dlq(harness: Harness, value: bytes, reason: str) -> None:
    harness.worker.handle(Incoming("extraction.jobs", 2, 9, None, value))
    assert harness.producer.topics() == ["extraction.dlq"]
    topic, _, body, headers = harness.producer.sent[0]
    assert body == value and headers["dlq.reason"] == reason and headers["dlq.failure_class"] == "malformed"
    assert headers["dlq.partition"] == "2" and headers["dlq.offset"] == "9"


def test_redelivery_republishes_same_message_ids(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    first = [json.loads(m[2])["message_id"] for m in harness.producer.sent]
    fetches = len(site.hits)

    harness.worker.handle(incoming(doc))  # crash-after-persist redelivery
    second = [json.loads(m[2])["message_id"] for m in harness.producer.sent[2:]]
    assert first == second and len(site.hits) == fetches  # nothing fetched again
    assert len(harness.db.attempts) == 1


def test_stale_or_duplicate_messages_are_skipped(site: Site, harness: Harness) -> None:
    doc = job_message(URL, attempt=1)
    setup_source(harness, doc, status="running", attempts=1)  # another worker holds it
    harness.db.sources[doc["source_id"]]["lease_owner"] = "other-worker"
    harness.worker.handle(incoming(doc))
    assert harness.producer.sent == [] and site.hits == []


def test_infra_error_does_not_consume_attempt(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.store.fail = ConnectionError("minio down")
    with pytest.raises(InfraError):
        harness.worker.handle(incoming(doc))
    assert harness.db.sources[doc["source_id"]]["attempts"] == 1 and harness.producer.sent == []

    harness.store.fail = None  # same worker retries: re-claims its own lease, same attempt
    harness.worker.handle(incoming(doc))
    src = harness.db.sources[doc["source_id"]]
    assert src["status"] == "succeeded" and src["attempts"] == 1


def test_kafka_failure_after_persist_is_infra_then_republished(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.producer.fail = InfraError("kafka", RuntimeError("broker down"))
    with pytest.raises(InfraError):
        harness.worker.handle(incoming(doc))
    harness.producer.fail = None
    harness.worker.handle(incoming(doc))
    assert harness.producer.topics() == ["extraction.completed", "extraction.processed"]


def test_lease_lost_drops_result(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    orig = harness.db.persist_success

    def steal(*a: object, **k: object) -> str:
        harness.db.sources[doc["source_id"]]["lease_owner"] = "sweeper"
        return orig(*a, **k)  # type: ignore[arg-type]

    harness.db.persist_success = steal  # type: ignore[method-assign]
    harness.worker.handle(incoming(doc))
    assert harness.producer.sent == []


def test_retry_delay_schedule() -> None:
    for attempt, base in ((1, 30), (2, 120), (3, 480)):
        d = retry_delay_s(attempt, 30, 600, None)
        assert base * 0.8 <= d <= base * 1.2
    assert retry_delay_s(4, 30, 600, None) <= 720
    assert retry_delay_s(1, 30, 600, 9999) == 600


def test_search_text_capped_on_utf8_boundary() -> None:
    from streamscale_extraction.worker import SEARCH_TEXT_BYTES, search_text

    assert search_text("Title", "body") == "Title\nbody"
    assert "\x00" not in search_text(None, "a\x00b")
    big = search_text("T", "é" * SEARCH_TEXT_BYTES)
    assert len(big.encode()) <= SEARCH_TEXT_BYTES
    big.encode().decode()  # still valid UTF-8


def test_success_persists_search_text(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("news.html"), headers={"content-type": "text/html"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    _, fields = harness.db.results[doc["source_id"]]
    assert fields.search_text.startswith("Rivers Rise After Record Rain")
    assert "Record rainfall over the weekend" in fields.search_text


def test_followers_get_processed_events_with_stable_ids(site: Site, harness: Harness) -> None:
    """Phase 10: sources that joined this extraction finish with it; their
    extraction.processed events are published too, with stable IDs on redelivery."""
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    follower = {
        "source_id": "0a1b2c3d-0000-4000-8000-0000000000f1",
        "job_id": "0a1b2c3d-0000-4000-8000-0000000000f2",
        "status": "succeeded",
        "normalized_url": URL,
        "last_error_code": None,
        "last_error_class": None,
        "last_error_message": None,
        "job_status": "succeeded",
        "result_object_key": "extraction/v1/x/result.json",
    }
    harness.db.followers[doc["source_id"]] = [follower]
    harness.worker.handle(incoming(doc))
    processed = [json.loads(m[2]) for m in harness.producer.sent if m[0] == "extraction.processed"]
    by_source = {p["source_id"]: p for p in processed}
    assert set(by_source) == {doc["source_id"], follower["source_id"]}
    f = by_source[follower["source_id"]]
    assert (
        f["job_id"] == follower["job_id"]
        and f["final_status"] == "succeeded"
        and f["result_ref"].endswith("result.json")
    )

    first_id = f["message_id"]
    harness.producer.sent.clear()
    harness.worker.handle(incoming(doc))  # redelivery
    again = [json.loads(m[2]) for m in harness.producer.sent if json.loads(m[2])["source_id"] == follower["source_id"]]
    assert [a["message_id"] for a in again] == [first_id]


def test_success_stores_normalized_snapshot_and_hash(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("data.json"), headers={"content-type": "application/json"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    _, r = harness.db.results[doc["source_id"]]
    assert r.normalized is not None and r.normalized["v"] == "normalizer/1"
    assert r.normalized_hash is not None and r.normalized_hash.startswith("sha256:")
    assert "headers" not in r.normalized["metadata"]


def test_identical_bytes_are_stored_once(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("article.html"), headers={"content-type": "text/html"})
    d1, d2 = job_message(URL), job_message(URL)
    setup_source(harness, d1)
    setup_source(harness, d2)
    harness.worker.handle(incoming(d1))
    harness.worker.handle(incoming(d2))
    cas = [k for k in harness.store.objects if k.startswith("extraction/v1/objects/")]
    assert len(cas) == 2  # raw + text, once for both sources
    (_, r1), (_, r2) = harness.db.results[d1["source_id"]], harness.db.results[d2["source_id"]]
    assert r1.raw_object_key == r2.raw_object_key and r1.text_object_key == r2.text_object_key


def test_unchanged_content_references_the_previous_version(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("article.html"), headers={"content-type": "text/html"})
    doc = job_message(URL)
    setup_source(harness, doc)
    prev_raw, prev_text = "extraction/v1/objects/o/previous-raw", "extraction/v1/objects/o/previous-text"
    harness.db.objects.update({prev_raw: "live", prev_text: "live"})
    first = job_message(URL)
    setup_source(harness, first)
    harness.worker.handle(incoming(first))
    _, r = harness.db.results[first["source_id"]]
    harness.db.latest_versions[doc["source_id"]] = {
        "normalized_hash": r.normalized_hash,
        "raw_object_key": prev_raw,
        "text_object_key": prev_text,
        "structured_object_key": None,
    }
    stored = len(harness.store.objects)
    harness.worker.handle(incoming(doc))
    _, r2 = harness.db.results[doc["source_id"]]
    assert (r2.raw_object_key, r2.text_object_key) == (prev_raw, prev_text)
    assert len(harness.store.objects) == stored + 1  # only the job's own result.json


def test_object_being_cleaned_up_is_retried_without_charging_an_attempt(site: Site, harness: Harness) -> None:
    site.add(URL, fixture_bytes("article.html"), headers={"content-type": "text/html"})
    doc = job_message(URL)
    setup_source(harness, doc)
    harness.worker.handle(incoming(doc))
    key = next(k for k in harness.db.objects if k.startswith("extraction/v1/objects/"))
    harness.db.objects[key] = "deleting"
    again = job_message(URL)
    setup_source(harness, again)
    with pytest.raises(InfraError):
        harness.worker.handle(incoming(again))
    assert harness.db.sources[again["source_id"]]["status"] != "failed"


def test_crawl_delay_delays_without_claiming(site: Site, harness: Harness) -> None:
    site.add("https://polite.example/robots.txt", "User-agent: *\nCrawl-delay: 30\n")
    site.add("https://polite.example/a", fixture_bytes("data.json"), headers={"content-type": "application/json"})
    site.add("https://polite.example/b", fixture_bytes("data.json"), headers={"content-type": "application/json"})
    site.add("https://busy.example/c", fixture_bytes("data.json"), headers={"content-type": "application/json"})
    first, second, other = (
        job_message(u) for u in ("https://polite.example/a", "https://polite.example/b", "https://busy.example/c")
    )
    for d in (first, second, other):
        setup_source(harness, d)
    harness.worker.handle(incoming(first))
    assert harness.db.sources[first["source_id"]]["status"] == "succeeded"

    with pytest.raises(Delay) as ei:
        harness.worker.handle(incoming(second, offset=6))
    wait = ei.value.until - datetime.now(UTC)
    assert timedelta(seconds=25) < wait <= timedelta(seconds=30)
    # Not claimed: no attempt charged, nothing published for it.
    assert harness.db.sources[second["source_id"]]["attempts"] == 0
    assert harness.db.sources[second["source_id"]]["status"] == "queued"
    assert site.hits.count("https://polite.example/b") == 0

    harness.worker.handle(incoming(other, offset=7))  # another host is not held back
    assert harness.db.sources[other["source_id"]]["status"] == "succeeded"
