"""db.py against real PostgreSQL with the processor's migrations (claim/lease
semantics, guarded persistence, redelivery state). Run: make worker-test-integration."""

from __future__ import annotations

import uuid
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta
from pathlib import Path

import psycopg
import pytest

from streamscale_extraction.db import DB, AttemptFields, ResultFields
from streamscale_extraction.errors import LeaseLost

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
