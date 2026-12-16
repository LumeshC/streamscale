"""db.py against real PostgreSQL with the processor's migrations (claim/lease
semantics, guarded persistence, redelivery state). Run: make worker-test-integration."""

from __future__ import annotations

import uuid
from collections.abc import Iterator
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from pathlib import Path

import psycopg
import pytest

from streamscale_extraction.db import DB, AttemptFields, ResultFields
from streamscale_extraction.errors import InfraError, LeaseLost, ResultRejected

pytestmark = pytest.mark.integration

MIGRATIONS = Path(__file__).resolve().parents[3] / "stream-processor" / "internal" / "store" / "migrations"


@pytest.fixture(scope="module")
def dsn() -> Iterator[str]:
    from testcontainers.postgres import PostgresContainer

    with PostgresContainer(
        "streamscale-postgres:16-pgvector",
        username="streamscale",
        password="streamscale",
        dbname="streamscale",
        driver=None,
    ) as pg:
        url = pg.get_connection_url()
        with psycopg.connect(url, autocommit=True) as conn:
            for f in sorted(MIGRATIONS.glob("*.sql")):
                conn.execute(f.read_text())  # type: ignore[call-overload]
        yield url


def new_source(dsn: str, max_attempts: int = 3) -> tuple[str, str]:
    job, src = str(uuid.uuid4()), str(uuid.uuid4())
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute(
            """INSERT INTO extraction_jobs (job_id, owner, api_key_id, request_hash, status, profile, render_mode,
                        source_count) VALUES (%s, 'key:k', 'k', 'h', 'queued', 'auto', 'auto', 1)""",
            (job,),
        )
        conn.execute(
            """INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url,
                        status, max_attempts)
               VALUES (%s, %s, 0, 'https://e.example/', 'https://e.example/', 'queued', %s)""",
            (src, job, max_attempts),
        )
    return job, src


def attempt(outcome: str, code: str | None = None, cls: str | None = None) -> AttemptFields:
    now = datetime.now(UTC)
    return AttemptFields(
        "w1",
        outcome,
        code,
        cls,
        "boom" if code else None,
        503 if code else 200,
        10,
        5,
        1,
        "extraction.jobs",
        0,
        1,
        now,
        now,
    )


def result(source_type: str = "json") -> ResultFields:
    return ResultFields(
        status="succeeded",
        source_type=source_type,
        content_type="application/json",
        profile="generic",
        title=None,
        text_excerpt=None,
        text_length=0,
        structured_data={"a": 1},
        metadata={"http_status": 200},
        warnings=[],
        content_hash="sha256:" + "a" * 64,
        bytes_fetched=10,
        raw_object_key="k/raw",
        result_object_key="k/result.json",
        text_object_key=None,
        structured_object_key=None,
        connector_name="json",
        connector_version="1.0.0",
        extracted_at=datetime.now(UTC),
        final_url="https://e.example/",
        links=[("https://e.example/b", "b", None, "anchor")],
        search_text="Quarterly Floods\nRivers rose after record rainfall across the valley",
    )


def row(dsn: str, sql: str, *args: object) -> tuple[object, ...]:
    with psycopg.connect(dsn) as conn:
        r = conn.execute(sql, args).fetchone()  # type: ignore[call-overload]
        assert r is not None
        return tuple(r)


def test_claim_success_and_job_status(dsn: str) -> None:
    job, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    assert row(dsn, "SELECT status FROM extraction_jobs WHERE job_id = %s", job) == ("running",)
    assert db.persist_success(src, 1, "w1", result(), attempt("succeeded")) == "succeeded"
    assert row(dsn, "SELECT status, attempts, lease_owner FROM extraction_sources WHERE source_id = %s", src) == (
        "succeeded",
        1,
        None,
    )
    assert row(dsn, "SELECT succeeded_count, completed_at IS NOT NULL FROM extraction_jobs WHERE job_id = %s", job) == (
        1,
        True,
    )
    assert row(dsn, "SELECT count(*) FROM extracted_links WHERE source_id = %s", src) == (1,)

    # Redelivery of the same message: not claimable; state says succeeded at attempt 1.
    c = db.claim(src, 1, "w2", 60)
    assert (c.claimed, c.status, c.attempts) == (False, "succeeded", 1)
    st = db.load_outcome(src, 1)
    assert st is not None and st["result_attempt"] == 1 and st["job_status"] == "succeeded"


def test_reclaim_own_lease_does_not_consume_attempt(dsn: str) -> None:
    _, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    assert db.claim(src, 1, "w1", 60).claimed  # same worker after an infra error
    assert row(dsn, "SELECT attempts FROM extraction_sources WHERE source_id = %s", src) == (1,)
    other = db.claim(src, 1, "w2", 60)  # another worker while the lease is live
    assert not other.claimed and other.status == "running"


def test_retry_then_exhausted(dsn: str) -> None:
    job, src = new_source(dsn, max_attempts=2)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    nxt = datetime.now(UTC) + timedelta(seconds=30)
    db.persist_failure(
        src,
        1,
        "w1",
        attempt("failed", "http_503", "transient"),
        retry_at=nxt,
        source_type=None,
        content_type=None,
        final_url=None,
    )
    assert row(dsn, "SELECT status, last_error_code FROM extraction_sources WHERE source_id = %s", src) == (
        "retry_scheduled",
        "http_503",
    )
    assert not db.claim(src, 3, "w1", 60).claimed  # wrong attempt number: stale
    assert db.claim(src, 2, "w1", 60).claimed
    status = db.persist_failure(
        src,
        2,
        "w1",
        attempt("failed", "http_503", "transient"),
        retry_at=None,
        source_type="html",
        content_type="text/html",
        final_url="https://e.example/",
    )
    assert status == "failed"
    assert row(dsn, "SELECT status, source_type FROM extraction_sources WHERE source_id = %s", src) == (
        "failed",
        "html",
    )
    assert row(dsn, "SELECT count(*) FROM extraction_attempts WHERE source_id = %s", src) == (2,)
    assert row(dsn, "SELECT status, failed_count FROM extraction_jobs WHERE job_id = %s", job) == ("failed", 1)


def test_lease_lost_rolls_back(dsn: str) -> None:
    _, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    with psycopg.connect(dsn, autocommit=True) as conn:  # the sweeper takes over
        conn.execute(
            "UPDATE extraction_sources SET status = 'retry_scheduled', lease_owner = NULL WHERE source_id = %s", (src,)
        )
    with pytest.raises(LeaseLost):
        db.persist_success(src, 1, "w1", result(), attempt("succeeded"))
    assert row(dsn, "SELECT count(*) FROM extraction_results WHERE source_id = %s", src) == (0,)
    assert row(dsn, "SELECT count(*) FROM extraction_attempts WHERE source_id = %s", src) == (0,)


def test_expired_lease_can_be_reclaimed_by_next_attempt_only(dsn: str) -> None:
    _, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 1).claimed
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute(
            "UPDATE extraction_sources SET lease_expires_at = now() - interval '1 second' WHERE source_id = %s", (src,)
        )
    assert not db.claim(src, 1, "w2", 60).claimed  # same attempt number again: stale
    assert db.claim(src, 2, "w2", 60).claimed
    assert row(dsn, "SELECT attempts, lease_owner FROM extraction_sources WHERE source_id = %s", src) == (2, "w2")


def test_persisted_result_is_full_text_searchable(dsn: str) -> None:
    _, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    db.persist_success(src, 1, "w1", result(), attempt("succeeded"))
    hit = row(
        dsn,
        """SELECT count(*) FROM extraction_results
                      WHERE source_id = %s AND search_tsv @@ websearch_to_tsquery('simple', 'rainfall valley')""",
        src,
    )
    miss = row(
        dsn,
        """SELECT count(*) FROM extraction_results
                       WHERE source_id = %s AND search_tsv @@ websearch_to_tsquery('simple', 'desert')""",
        src,
    )
    assert hit == (1,) and miss == (0,)


# ---- Phase 10: versions, change detection, joined sources ----

from streamscale_extraction import normalize  # noqa: E402

DOC_KEY = "d" * 64


def doc_source(dsn: str, key: str, status: str = "queued", joined: str | None = None) -> tuple[str, str]:
    job, src = str(uuid.uuid4()), str(uuid.uuid4())
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute(
            """INSERT INTO extraction_jobs (job_id, owner, api_key_id, request_hash, status, profile, render_mode,
                        source_count) VALUES (%s, 'user:v', 'k', 'h', 'queued', 'auto', 'auto', 1)""",
            (job,),
        )
        conn.execute(
            """INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url, status,
                        max_attempts, document_key, canonical_url, config_version, joined_source_id)
               VALUES (%s, %s, 0, 'https://v.example/', 'https://v.example/', %s, 3, %s, 'https://v.example/',
                       'extraction-config/1', %s)""",
            (src, job, status, key, joined),
        )
    return job, src


def versioned(text: str, raw: str = "a") -> ResultFields:
    snap = normalize.snapshot("Birds", text, {"description": "d"}, None, [])
    return replace(
        result(),
        normalized=snap,
        normalized_hash=normalize.snapshot_hash(snap),
        content_hash="sha256:" + raw * 64,
        search_text="Birds\n" + text,
    )


def test_versions_unchanged_and_changed_content(dsn: str) -> None:
    db = DB(dsn)
    key = uuid.uuid4().hex * 2
    _, s1 = doc_source(dsn, key)
    assert db.claim(s1, 1, "w1", 60).claimed
    db.persist_success(s1, 1, "w1", versioned("Count at 10:31.\n\nTerns arrived."), attempt("succeeded"))
    doc_id, v, kind = row(
        dsn, "SELECT document_id::text, version, change_kind FROM extraction_sources WHERE source_id = %s", s1
    )
    assert (v, kind) == (1, "first")

    # Same content apart from a clock time and the raw bytes: no new version, one more check.
    _, s2 = doc_source(dsn, key)
    assert db.claim(s2, 1, "w1", 60).claimed
    db.persist_success(s2, 1, "w1", versioned("Count at 11:47.\n\nTerns arrived.", raw="b"), attempt("succeeded"))
    assert row(dsn, "SELECT version, change_kind FROM extraction_sources WHERE source_id = %s", s2) == (1, "unchanged")
    assert row(dsn, "SELECT latest_version FROM extraction_documents WHERE document_id = %s", doc_id) == (1,)
    assert row(dsn, "SELECT checks FROM extraction_versions WHERE document_id = %s AND version = 1", doc_id) == (2,)

    # Changed text: version 2 with a change summary against version 1.
    _, s3 = doc_source(dsn, key)
    assert db.claim(s3, 1, "w1", 60).claimed
    db.persist_success(
        s3, 1, "w1", versioned("Count at 09:05.\n\nTerns arrived in May.\n\nOspreys seen."), attempt("succeeded")
    )
    assert row(dsn, "SELECT version, change_kind FROM extraction_sources WHERE source_id = %s", s3) == (2, "changed")
    (summary,) = row(
        dsn, "SELECT change_summary FROM extraction_versions WHERE document_id = %s AND version = 2", doc_id
    )
    assert isinstance(summary, dict) and summary["previous_available"] is True
    assert summary["text"]["paragraphs_added"] == 1 and summary["text"]["paragraphs_changed"] == 1
    # Version 1 is still there: history is never overwritten.
    assert row(dsn, "SELECT count(*) FROM extraction_versions WHERE document_id = %s", doc_id) == (2,)


def test_followers_complete_with_the_leader(dsn: str) -> None:
    db = DB(dsn)
    key = uuid.uuid4().hex * 2
    _, leader = doc_source(dsn, key)
    fjob, follower = doc_source(dsn, key, status="waiting", joined=leader)
    assert db.claim(leader, 1, "w1", 60).claimed
    db.persist_success(leader, 1, "w1", versioned("Shared page."), attempt("succeeded"))
    assert row(
        dsn,
        "SELECT status, change_kind, reused_from_source_id::text, version FROM extraction_sources WHERE source_id = %s",
        follower,
    ) == ("succeeded", "reused", leader, 1)
    assert row(
        dsn, "SELECT count(*) FROM extraction_results WHERE source_id = %s AND normalized_hash IS NOT NULL", follower
    ) == (1,)
    assert row(dsn, "SELECT status, succeeded_count FROM extraction_jobs WHERE job_id = %s", fjob) == ("succeeded", 1)
    assert [f["source_id"] for f in db.completed_followers(leader)] == [follower]

    # A permanently failed leader fails its followers with an explanatory error.
    _, leader2 = doc_source(dsn, uuid.uuid4().hex * 2)
    _, follower2 = doc_source(dsn, "x" * 64, status="waiting", joined=leader2)
    assert db.claim(leader2, 1, "w1", 60).claimed
    db.persist_failure(
        leader2,
        1,
        "w1",
        attempt("failed", "not_found", "permanent"),
        retry_at=None,
        source_type=None,
        content_type=None,
        final_url=None,
    )
    status, code, msg = row(
        dsn,
        "SELECT status, last_error_code, last_error_message FROM extraction_sources WHERE source_id = %s",
        follower2,
    )
    assert (status, code) == ("failed", "not_found") and "joined failed" in str(msg)


# ---- Phase 10.2: content-addressed object registry ----


def test_object_registry_states(dsn: str) -> None:
    from streamscale_extraction.errors import InfraError

    db = DB(dsn)
    key = f"extraction/v1/objects/o/{uuid.uuid4().hex}"
    assert db.reserve_object(key, "user:o", "ab" * 32, "raw", 10) is True  # new: upload
    assert db.reserve_object(key, "user:o", "ab" * 32, "raw", 10) is True  # upload never finished: upload again
    assert db.touch_object(key) is False  # pending is not reusable
    db.object_live(key)
    assert db.reserve_object(key, "user:o", "ab" * 32, "raw", 10) is False  # stored: no upload
    assert db.touch_object(key) is True
    assert db.touch_object("extraction/v1/objects/o/missing") is False
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute(
            "UPDATE extraction_objects SET state = 'deleting', last_referenced_at = now() - interval '2 hours' "
            "WHERE object_key = %s",
            (key,),
        )
    # Being cleaned up: the worker retries later (no attempt charged), never references it.
    with pytest.raises(InfraError):
        db.reserve_object(key, "user:o", "ab" * 32, "raw", 10)
    with pytest.raises(InfraError):
        db.touch_object(key)


def test_latest_version_objects(dsn: str) -> None:
    db = DB(dsn)
    key = uuid.uuid4().hex * 2
    _, s1 = doc_source(dsn, key)
    assert db.latest_version_objects(s1) is None  # no version yet
    assert db.claim(s1, 1, "w1", 60).claimed
    fields = versioned("Terns arrived.")
    db.persist_success(s1, 1, "w1", fields, attempt("succeeded"))
    _, s2 = doc_source(dsn, key)
    prev = db.latest_version_objects(s2)
    assert prev is not None
    assert prev["normalized_hash"] == fields.normalized_hash
    assert prev["raw_object_key"] == fields.raw_object_key
    assert prev["text_object_key"] == fields.text_object_key
    # Once raw-file retention cleared the reference there is nothing to reuse.
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute(
            "UPDATE extraction_results SET raw_object_key = NULL, raw_expired_at = now() WHERE source_id = %s", (s1,)
        )
    assert db.latest_version_objects(s2) is None
    # Another owner's document is never offered.
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute("UPDATE extraction_results SET raw_object_key = 'k' WHERE source_id = %s", (s1,))
    job3, s3 = new_source(dsn)
    with psycopg.connect(dsn, autocommit=True) as conn:
        conn.execute("UPDATE extraction_sources SET document_key = %s WHERE source_id = %s", (key, s3))
    assert db.latest_version_objects(s3) is None


def test_raw_key_may_be_null_after_migration(dsn: str) -> None:
    assert row(
        dsn,
        "SELECT is_nullable FROM information_schema.columns "
        "WHERE table_name = 'extraction_results' AND column_name = 'raw_object_key'",
    ) == ("YES",)


@pytest.mark.parametrize(
    "bad",
    [
        {"structured_data": {"a": "x\x00y"}},
        {"structured_data": {"a": float("nan")}},
        {"title": "a\x00b"},
        {"title": "\ud800"},
        {"search_text": "x" * 300_000},
    ],
)
def test_refused_data_is_not_an_outage(dsn: str, bad: dict[str, object]) -> None:
    """Retrying cannot store these, so they must not look like a database failure
    (2026-12-15 review). The source can still be failed on the same connection."""
    _, src = new_source(dsn)
    db = DB(dsn)
    assert db.claim(src, 1, "w1", 60).claimed
    with pytest.raises(ResultRejected):
        db.persist_success(src, 1, "w1", replace(result(), **bad), attempt("succeeded"))  # type: ignore[arg-type]
    db.persist_failure(
        src,
        1,
        "w1",
        attempt("failed", "unstorable_content", "permanent"),
        retry_at=None,
        source_type="json",
        content_type=None,
        final_url=None,
    )
    assert row(dsn, "SELECT status, last_error_code FROM extraction_sources WHERE source_id = %s", src) == (
        "failed",
        "unstorable_content",
    )


def test_unreachable_database_is_an_outage() -> None:
    with pytest.raises(InfraError):
        DB("postgresql://nobody@127.0.0.1:1/none").claim(str(uuid.uuid4()), 1, "w1", 60)
