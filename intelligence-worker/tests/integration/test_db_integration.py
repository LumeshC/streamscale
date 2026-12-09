"""db.py against real PostgreSQL + pgvector with the processor's migrations: idempotent
enqueue, SKIP LOCKED claiming, lease guards, expired-lease recovery, usage tracking and
cascading deletes. Run: make intelligence-test-integration."""

from __future__ import annotations

import threading
import uuid
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta
from pathlib import Path

import psycopg
import pytest

from streamscale_intelligence.db import DB, EnqueueTarget, NewRun
from streamscale_intelligence.errors import AIError, LeaseLost, Usage

pytestmark = pytest.mark.integration

MIGRATIONS = Path(__file__).resolve().parents[3] / "stream-processor" / "internal" / "store" / "migrations"
IMAGE = "streamscale-postgres:16-pgvector"


@pytest.fixture(scope="module")
def dsn() -> Iterator[str]:
    from testcontainers.postgres import PostgresContainer

    with PostgresContainer(
        IMAGE, username="streamscale", password="streamscale", dbname="streamscale", driver=None
    ) as pg:
        url = pg.get_connection_url()
        with psycopg.connect(url, autocommit=True) as conn:
            for f in sorted(MIGRATIONS.glob("*.sql")):
                conn.execute(f.read_text())  # type: ignore[call-overload]
        yield url


def seed(dsn: str, text: str = "Ada Lovelace wrote notes.", job_status: str = "succeeded") -> EnqueueTarget:
    job, src = str(uuid.uuid4()), str(uuid.uuid4())
    with psycopg.connect(dsn, autocommit=True) as c:
        c.execute(
            """INSERT INTO extraction_jobs (job_id, owner, api_key_id, request_hash, status, profile, render_mode,
                        source_count, ai_options) VALUES (%s, 'user:u1', 'k', 'h', %s, 'auto', 'auto', 1, %s)""",
            (job, job_status, '{"version":1,"features":["summary","keywords"]}'),
        )
        c.execute(
            """INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url, status,
                        max_attempts) VALUES (%s, %s, 0, 'https://e.example/', 'https://e.example/', 'succeeded', 3)""",
            (src, job),
        )
        c.execute(
            """INSERT INTO extraction_results (source_id, job_id, attempt, schema_version, status, source_type,
                        content_type, profile, title, text_length, content_hash, bytes_fetched, raw_object_key,
                        result_object_key, connector_name, connector_version, extracted_at, search_text)
               VALUES (%s, %s, 1, 'extraction-result/1', 'succeeded', 'html', 'text/html', 'auto', 'T', %s,
                       %s, 10, 'raw', 'res', 'html', '1', now(), %s)""",
            (src, job, len(text), "sha256:" + "a" * 64, "T\n" + text),
        )
    return EnqueueTarget(
        job, src, "user:u1", {"version": 1, "features": ["summary"]}, job_status, "succeeded", "sha256:" + "a" * 64
    )


def new_run(feature: str = "summary", cfg: str = "sha256:c1") -> NewRun:
    return NewRun(feature, cfg, "ollama", "llama3.2:3b", f"{feature}/v1", {})


def count(dsn: str, sql: str, *args: object) -> int:
    with psycopg.connect(dsn) as c:
        row = c.execute(sql, args).fetchone()  # type: ignore[call-overload]
        return int(row[0]) if row else 0


def test_enqueue_is_idempotent_and_explicit_requests_requeue_failures(dsn: str) -> None:
    db = DB(dsn)
    t = seed(dsn)
    assert db.enqueue(t, [new_run(), new_run("keywords")], 3, reset_failed=False) == 2
    assert db.enqueue(t, [new_run(), new_run("keywords")], 3, reset_failed=False) == 0  # duplicate trigger
    assert db.enqueue(t, [new_run()], 3, reset_failed=True) == 0  # nothing failed yet
    assert count(dsn, "SELECT count(*) FROM ai_runs WHERE source_id = %s", t.source_id) == 2

    run = db.claim("w1", 60)
    assert run is not None and run.attempts == 1
    db.fail(run, "w1", AIError("invalid_model_output", "bad"), None, 5)
    assert db.enqueue(t, [new_run(run.feature, run.config_hash)], 3, reset_failed=False) == 0
    assert db.enqueue(t, [new_run(run.feature, run.config_hash)], 3, reset_failed=True) == 1
    assert (
        count(dsn, "SELECT count(*) FROM ai_runs WHERE run_id = %s AND status = 'queued' AND attempts = 0", run.run_id)
        == 1
    )
    # a new configuration (another model or prompt) is a new run
    assert db.enqueue(t, [new_run("summary", "sha256:c2")], 3, reset_failed=False) == 1
    db.close()


def test_concurrent_claims_never_share_a_run(dsn: str) -> None:
    t = seed(dsn)
    DB(dsn).enqueue(
        t, [new_run(f, "sha256:k") for f in ("summary", "entities", "topics", "classification")], 3, reset_failed=False
    )
    claimed: list[str] = []
    lock = threading.Lock()

    def worker(i: int) -> None:
        db = DB(dsn)
        while (r := db.claim(f"w{i}", 60)) is not None:
            if r.source_id != t.source_id:
                continue
            with lock:
                claimed.append(r.run_id)
        db.close()

    threads = [threading.Thread(target=worker, args=(i,)) for i in range(4)]
    for th in threads:
        th.start()
    for th in threads:
        th.join()
    assert len(claimed) == len(set(claimed)) == 4


def test_lease_guard_retry_and_expired_lease_recovery(dsn: str) -> None:
    db = DB(dsn)
    t = seed(dsn)
    db.enqueue(t, [new_run("summary", "sha256:lease")], 2, reset_failed=False)
    run = db.claim("w1", 60)
    while run is not None and run.config_hash != "sha256:lease":
        run = db.claim("w1", 60)
    assert run is not None

    with pytest.raises(LeaseLost):  # another worker id cannot write the outcome
        db.succeed(run, "intruder", {"summary": "x"}, Usage(), 1)

    # transient failure: back to queued in the future, usage recorded
    later = datetime.now(UTC) + timedelta(hours=1)
    assert db.fail(run, "w1", AIError("provider_timeout", "slow", usage=Usage(1, 50, 0)), later, 10) is None
    assert (
        count(
            dsn,
            "SELECT count(*) FROM ai_runs WHERE run_id = %s AND status = 'queued' AND next_attempt_at > now() "
            "AND input_tokens = 50 AND lease_owner IS NULL",
            run.run_id,
        )
        == 1
    )
    with psycopg.connect(dsn, autocommit=True) as c:
        c.execute("UPDATE ai_runs SET next_attempt_at = now() WHERE run_id = %s", (run.run_id,))
    run2 = None
    while (r := db.claim("w2", 1)) is not None:
        if r.run_id == run.run_id:
            run2 = r
            break
    assert run2 is not None and run2.attempts == 2

    # the worker dies: lease expires at max attempts -> failed as worker_lost
    with psycopg.connect(dsn, autocommit=True) as c:
        c.execute("UPDATE ai_runs SET lease_expires_at = now() - interval '1 second' WHERE run_id = %s", (run.run_id,))
    terms = [x for x in db.reclaim_expired() if x.run_id == run.run_id]
    assert len(terms) == 1 and terms[0].status == "failed" and terms[0].error_code == "worker_lost"
    assert terms[0].input_tokens == 50
    db.close()


def test_success_records_output_and_daily_usage(dsn: str) -> None:
    db = DB(dsn)
    t = seed(dsn)
    db.enqueue(t, [new_run("summary", "sha256:usage")], 3, reset_failed=False)
    before = db.tokens_today()
    run = db.claim("w1", 60)
    while run is not None and run.config_hash != "sha256:usage":
        run = db.claim("w1", 60)
    assert run is not None
    term = db.succeed(run, "w1", {"summary": "Ada wrote notes."}, Usage(2, 300, 40), 1234)
    assert term is not None and term.status == "succeeded" and term.input_tokens == 300
    assert db.tokens_today() == before + 340
    assert (
        count(
            dsn,
            "SELECT count(*) FROM ai_runs WHERE run_id = %s AND output->>'summary' = 'Ada wrote notes.' "
            "AND duration_ms = 1234 AND model_calls = 2 AND lease_owner IS NULL",
            run.run_id,
        )
        == 1
    )
    db.close()


def test_source_text_and_cascading_delete(dsn: str) -> None:
    db = DB(dsn)
    t = seed(dsn, text="Line one.\nLine two.")
    st = db.source_text(t.source_id)
    assert st is not None and st.document.title == "T" and st.document.text == "Line one.\nLine two."
    assert db.enqueue_target(t.job_id, t.source_id) is not None
    db.enqueue(t, [new_run("summary", "sha256:del")], 3, reset_failed=False)
    with psycopg.connect(dsn, autocommit=True) as c:
        c.execute(
            """INSERT INTO ai_chunks (chunk_id, job_id, source_id, owner, chunk_index, char_start, char_end, text,
                       content_hash, embedding_model, embedding_version, embedding)
               VALUES (%s, %s, %s, 'user:u1', 0, 0, 9, 'Line one.', 'h', 'nomic-embed-text', 'v1', %s)""",
            (f"{t.source_id}:h:0", t.job_id, t.source_id, "[" + ",".join(["0.1"] * 768) + "]"),
        )
        c.execute("DELETE FROM extraction_jobs WHERE job_id = %s", (t.job_id,))
    assert count(dsn, "SELECT count(*) FROM ai_runs WHERE job_id = %s", t.job_id) == 0
    assert count(dsn, "SELECT count(*) FROM ai_chunks WHERE job_id = %s", t.job_id) == 0
    db.close()


def test_chunks_lease_guard_replacement_and_cosine_ranking(dsn: str) -> None:
    import re as _re

    from streamscale_intelligence.features.embeddings import EMBED_VERSION, HashingEmbeddingModel
    from streamscale_intelligence.providers.base import Chunk

    fixtures = Path(__file__).resolve().parents[3] / "testdata" / "extraction"
    emb = HashingEmbeddingModel()
    db = DB(dsn)
    owner_sources: dict[str, str] = {}
    for name in ("topic-baking.html", "topic-astronomy.html", "topic-sailing.html"):
        text = _re.sub(r"\s+", " ", _re.sub(r"<[^>]+>", " ", (fixtures / name).read_text())).strip()
        t = seed(dsn, text=text)
        db.enqueue(t, [NewRun("embeddings", "sha256:emb", "fake", emb.model, EMBED_VERSION, {})], 3, reset_failed=False)
        run = db.claim("w1", 60)
        while run is not None and run.source_id != t.source_id:
            run = db.claim("w1", 60)
        assert run is not None
        chunk = Chunk(0, 0, len(text), text, emb.embed([text], "document").vectors[0])
        with pytest.raises(LeaseLost):
            db.save_chunks(run, "intruder", [chunk])
        db.save_chunks(run, "w1", [chunk])
        db.save_chunks(run, "w1", [chunk])  # idempotent
        owner_sources[name] = t.source_id
        db.succeed(run, "w1", {"chunks": 1}, Usage(), 1)
    assert (
        count(dsn, "SELECT count(*) FROM ai_chunks WHERE source_id = ANY(%s::uuid[])", list(owner_sources.values()))
        == 3
    )

    q = emb.embed(["bake bread dough with flour and yeast"], "query").vectors[0]
    lit = "[" + ",".join(f"{x:.7g}" for x in q) + "]"
    with psycopg.connect(dsn) as c:
        rows = c.execute(
            """SELECT source_id::text FROM ai_chunks
                WHERE source_id = ANY(%s::uuid[]) AND embedding_model = %s AND embedding_version = %s
                ORDER BY embedding <=> %s::vector""",
            (list(owner_sources.values()), emb.model, EMBED_VERSION, lit),
        ).fetchall()
    assert rows[0][0] == owner_sources["topic-baking.html"]

    # New content for the baking source: its old chunks are replaced, not mixed.
    src = owner_sources["topic-baking.html"]
    with psycopg.connect(dsn, autocommit=True) as c:
        c.execute("UPDATE extraction_results SET content_hash = %s WHERE source_id = %s", ("sha256:" + "b" * 64, src))
        job = c.execute("SELECT job_id::text FROM extraction_sources WHERE source_id = %s", (src,)).fetchone()
    assert job is not None
    t2 = EnqueueTarget(job[0], src, "user:u1", None, "succeeded", "succeeded", "sha256:" + "b" * 64)
    db.enqueue(t2, [NewRun("embeddings", "sha256:emb", "fake", emb.model, EMBED_VERSION, {})], 3, reset_failed=False)
    run = db.claim("w1", 60)
    while run is not None and run.content_hash != "sha256:" + "b" * 64:
        run = db.claim("w1", 60)
    assert run is not None
    db.save_chunks(run, "w1", [Chunk(0, 0, 4, "new!", emb.embed(["new!"], "document").vectors[0])])
    assert count(dsn, "SELECT count(*) FROM ai_chunks WHERE source_id = %s", src) == 1
    assert count(dsn, "SELECT count(*) FROM ai_chunks WHERE source_id = %s AND text = 'new!'", src) == 1
    db.close()


def test_queued_runs_remember_their_trace(dsn: str) -> None:
    from opentelemetry import trace
    from opentelemetry.sdk.trace import TracerProvider

    from streamscale_intelligence import tracing

    trace.set_tracer_provider(TracerProvider())
    db = DB(dsn)
    t = seed(dsn)
    parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
    with tracing.tracer().start_as_current_span("trigger", context=tracing.extract_headers({"traceparent": parent})):
        assert db.enqueue(t, [new_run("summary", "sha256:trace")], 3, reset_failed=False) == 1
    claimed = db.claim("w1", 60)
    while claimed is not None and claimed.config_hash != "sha256:trace":
        claimed = db.claim("w1", 60)
    assert claimed is not None and claimed.trace_parent is not None
    assert claimed.trace_parent.split("-")[1] == "4bf92f3577b34da6a3ce929d0e0e4736"
