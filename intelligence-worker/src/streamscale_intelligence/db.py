"""PostgreSQL access. ai_runs is both the idempotency record and the work queue:
enqueue is INSERT … ON CONFLICT, executors claim with FOR UPDATE SKIP LOCKED and a lease,
and every outcome is written in one transaction guarded by (lease_owner, attempts)."""

from __future__ import annotations

import threading
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime
from typing import Any, TypeVar

import psycopg
from psycopg import sql
from psycopg.rows import dict_row
from psycopg.types.json import Jsonb

from . import tracing
from .errors import AIError, InfraError, LeaseLost, Usage
from .providers.base import Chunk, Document

T = TypeVar("T")


@dataclass(frozen=True)
class EnqueueTarget:
    """What the job and source look like when a trigger arrives."""

    job_id: str
    source_id: str
    owner: str
    options: dict[str, Any] | None
    job_status: str
    source_status: str
    content_hash: str | None  # None: no stored result


@dataclass(frozen=True)
class NewRun:
    feature: str
    config_hash: str
    provider: str
    model: str
    prompt_version: str
    options: dict[str, Any]


@dataclass(frozen=True)
class ClaimedRun:
    run_id: str
    job_id: str
    source_id: str
    owner: str
    feature: str
    config_hash: str
    content_hash: str
    attempts: int
    max_attempts: int
    provider: str
    model: str
    prompt_version: str
    options: dict[str, Any]
    trace_parent: str | None = None  # W3C traceparent of the trace that queued the run (Phase 11.3)


@dataclass(frozen=True)
class SourceText:
    document: Document
    content_hash: str
    job_status: str
    source_status: str


@dataclass(frozen=True)
class Terminal:
    """A run that reached a terminal state (for intelligence.events)."""

    run_id: str
    job_id: str
    source_id: str
    feature: str
    status: str
    attempts: int
    provider: str
    model: str
    input_tokens: int
    output_tokens: int
    error_code: str | None
    error_class: str | None
    error_message: str | None


@dataclass(frozen=True)
class GuideRun:
    """A claimed site_guide_runs row (Phase 15.3): guidance on a website report."""

    run_id: str
    report_id: str
    owner: str
    kind: str
    question: str | None
    input: dict[str, Any]
    attempts: int
    max_attempts: int
    provider: str
    model: str
    trace_parent: str | None = None
    # P1-2: seconds since the question was asked, by the database's clock at the claim.
    waited_s: float = 0.0


_GUIDE_CLAIM = """UPDATE site_guide_runs SET status = 'running', attempts = attempts + 1, lease_owner = %s,
                   lease_expires_at = now() + make_interval(secs => %s), provider = %s, model = %s,
                   prompt_version = %s, updated_at = now()
             WHERE run_id = (SELECT run_id FROM site_guide_runs
                              WHERE status = 'queued' AND next_attempt_at <= now()
                              ORDER BY next_attempt_at, created_at
                              LIMIT 1 FOR UPDATE SKIP LOCKED)
         RETURNING run_id::text, report_id::text, owner, kind, question, input, attempts, max_attempts, provider, model,
                   trace_parent, EXTRACT(EPOCH FROM now() - created_at)::float8 AS waited_s"""

_GUIDE_FINISH = sql.SQL(
    """UPDATE site_guide_runs SET {sets}, lease_owner = NULL, lease_expires_at = NULL, updated_at = now(),
              model_calls = model_calls + %s, input_tokens = input_tokens + %s,
              output_tokens = output_tokens + %s, duration_ms = %s
        WHERE run_id = %s AND status = 'running' AND lease_owner = %s AND attempts = %s
    RETURNING run_id"""
)

_ENQUEUE_SQL = """INSERT INTO ai_runs (run_id, job_id, source_id, owner, feature, config_hash, content_hash,
                                    max_attempts, provider, model, prompt_version, options, trace_parent)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (source_id, feature, config_hash, content_hash) DO """
# Triggered by extraction.processed: an existing run (in any state) is left alone.
_ENQUEUE = _ENQUEUE_SQL + "NOTHING RETURNING run_id"
# Explicit request (POST …/ai): runs of the same configuration that failed are queued again.
_ENQUEUE_RESET = (
    _ENQUEUE_SQL
    + """UPDATE
       SET status = 'queued', attempts = 0, next_attempt_at = now(), updated_at = now(), error_code = NULL,
           trace_parent = EXCLUDED.trace_parent,
           error_class = NULL, error_message = NULL, max_attempts = EXCLUDED.max_attempts, completed_at = NULL
     WHERE ai_runs.status = 'failed'
 RETURNING run_id"""
)

_CLAIM = """UPDATE ai_runs SET status = 'running', attempts = attempts + 1, lease_owner = %s,
                   lease_expires_at = now() + make_interval(secs => %s), started_at = now(), updated_at = now()
             WHERE run_id = (SELECT run_id FROM ai_runs
                              WHERE status = 'queued' AND next_attempt_at <= now()
                              ORDER BY next_attempt_at, created_at
                              LIMIT 1 FOR UPDATE SKIP LOCKED)
         RETURNING run_id::text, job_id::text, source_id::text, owner, feature, config_hash, content_hash, attempts,
                   max_attempts, provider, model, prompt_version, options, trace_parent"""

# {sets} is one of the fixed fragments passed by succeed/fail/skip (never user input).
_FINISH = sql.SQL(
    """UPDATE ai_runs SET {sets}, lease_owner = NULL, lease_expires_at = NULL, updated_at = now(),
              model_calls = model_calls + %s, input_tokens = input_tokens + %s,
              output_tokens = output_tokens + %s, duration_ms = %s
        WHERE run_id = %s AND status = 'running' AND lease_owner = %s AND attempts = %s
    RETURNING run_id::text, job_id::text, source_id::text, feature, status, attempts, provider, model,
              input_tokens, output_tokens, error_code, error_class, error_message"""
)


class DB:
    """One connection, used by one thread at a time (each thread has its own DB)."""

    def __init__(self, dsn: str) -> None:
        self._dsn = dsn
        self._conn: psycopg.Connection[dict[str, Any]] | None = None
        self._lock = threading.Lock()

    def _connect(self) -> psycopg.Connection[dict[str, Any]]:
        if self._conn is None or self._conn.closed:
            self._conn = psycopg.connect(
                self._dsn, row_factory=dict_row, connect_timeout=5, application_name="intelligence-worker"
            )
        return self._conn

    @contextmanager
    def tx(self) -> Iterator[psycopg.Cursor[dict[str, Any]]]:
        with self._lock:
            try:
                conn = self._connect()
                with conn.transaction(), conn.cursor() as cur:
                    yield cur
            except psycopg.Error as exc:
                if self._conn is not None and self._conn.broken:
                    self._conn = None
                raise InfraError("postgres", exc) from exc

    def _one(self, fn: Callable[[psycopg.Cursor[dict[str, Any]]], T]) -> T:
        with self.tx() as cur:
            return fn(cur)

    def ping(self) -> None:
        self._one(lambda c: c.execute("SELECT 1"))

    def close(self) -> None:
        if self._conn is not None:
            self._conn.close()

    # ---- enqueue ----

    def enqueue_target(self, job_id: str, source_id: str) -> EnqueueTarget | None:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> EnqueueTarget | None:
            cur.execute(
                """SELECT j.owner, j.ai_options, j.status AS job_status, s.status AS source_status, r.content_hash
                     FROM extraction_jobs j
                     JOIN extraction_sources s ON s.job_id = j.job_id AND s.source_id = %s
                LEFT JOIN extraction_results r ON r.source_id = s.source_id
                    WHERE j.job_id = %s""",
                (source_id, job_id),
            )
            row = cur.fetchone()
            if row is None:
                return None
            return EnqueueTarget(
                job_id,
                source_id,
                row["owner"],
                row["ai_options"],
                row["job_status"],
                row["source_status"],
                row["content_hash"],
            )

        return self._one(q)

    def enqueue(self, t: EnqueueTarget, runs: list[NewRun], max_attempts: int, *, reset_failed: bool) -> int:
        """Insert one run per feature (idempotent). With reset_failed, an explicit request also
        re-queues runs of the same configuration that failed earlier. Returns runs (re)queued."""
        if not runs or t.content_hash is None:
            return 0

        def q(cur: psycopg.Cursor[dict[str, Any]]) -> int:
            n = 0
            for r in runs:
                cur.execute(
                    _ENQUEUE_RESET if reset_failed else _ENQUEUE,
                    (
                        str(uuid.uuid4()),
                        t.job_id,
                        t.source_id,
                        t.owner,
                        r.feature,
                        r.config_hash,
                        t.content_hash,
                        max_attempts,
                        r.provider,
                        r.model,
                        r.prompt_version,
                        Jsonb(r.options),
                        tracing.current_traceparent(),
                    ),
                )
                n += cur.rowcount
            return n

        return self._one(q)

    # ---- executor ----

    def reclaim_expired(self) -> list[Terminal]:
        """Runs whose lease expired (worker crashed or hung): retry, or fail as worker_lost."""

        def q(cur: psycopg.Cursor[dict[str, Any]]) -> list[Terminal]:
            cur.execute(
                """UPDATE ai_runs SET status = 'queued', lease_owner = NULL, lease_expires_at = NULL,
                          next_attempt_at = now(), updated_at = now(),
                          error_code = 'worker_lost', error_class = 'transient',
                          error_message = 'the worker processing this run stopped responding'
                    WHERE status = 'running' AND lease_expires_at < now() AND attempts < max_attempts"""
            )
            cur.execute(
                """UPDATE ai_runs SET status = 'failed', lease_owner = NULL, lease_expires_at = NULL,
                          updated_at = now(), completed_at = now(),
                          error_code = 'worker_lost', error_class = 'transient',
                          error_message = 'the worker processing this run stopped responding'
                    WHERE status = 'running' AND lease_expires_at < now() AND attempts >= max_attempts
                RETURNING run_id::text, job_id::text, source_id::text, feature, status, attempts, provider, model,
                          input_tokens, output_tokens, error_code, error_class, error_message"""
            )
            return [Terminal(**row) for row in cur.fetchall()]

        return self._one(q)

    def claim(self, worker_id: str, lease_s: int) -> ClaimedRun | None:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> ClaimedRun | None:
            cur.execute(
                _CLAIM,
                (worker_id, lease_s),
            )
            row = cur.fetchone()
            return ClaimedRun(**row) if row else None

        return self._one(q)

    def source_text(self, source_id: str) -> SourceText | None:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> SourceText | None:
            cur.execute(
                """SELECT r.title, r.search_text, r.text_length, r.source_type, r.content_hash,
                          j.status AS job_status, s.status AS source_status
                     FROM extraction_results r
                     JOIN extraction_sources s ON s.source_id = r.source_id
                     JOIN extraction_jobs j ON j.job_id = r.job_id
                    WHERE r.source_id = %s""",
                (source_id,),
            )
            row = cur.fetchone()
            if row is None:
                return None
            # search_text is title + "\n" + text (first 256 KiB); offsets refer to the text part.
            stored = row["search_text"] or ""
            prefix = (row["title"] or "").replace("\x00", " ") + "\n"
            if stored.startswith(prefix):
                text = stored[len(prefix) :]
            else:
                text = stored.split("\n", 1)[1] if "\n" in stored else ""
            doc = Document(source_id, row["title"], text, row["source_type"], int(row["text_length"]))
            return SourceText(doc, row["content_hash"], row["job_status"], row["source_status"])

        return self._one(q)

    def tokens_today(self) -> int:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> int:
            cur.execute(
                """SELECT coalesce(sum(input_tokens + output_tokens), 0) AS n FROM ai_usage
                    WHERE day = (now() AT TIME ZONE 'UTC')::date"""
            )
            row = cur.fetchone()
            return int(row["n"]) if row else 0

        return self._one(q)

    # ---- website guide (Phase 15.3) ----

    def claim_guide(self, worker_id: str, lease_s: int, provider: str, model: str, version: str) -> GuideRun | None:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> GuideRun | None:
            cur.execute(_GUIDE_CLAIM, (worker_id, lease_s, provider, model, version))
            row = cur.fetchone()
            return GuideRun(**row) if row else None

        return self._one(q)

    def reclaim_guide_expired(self) -> int:
        """Guide runs whose lease expired: queued again, or failed after the last attempt."""

        def q(cur: psycopg.Cursor[dict[str, Any]]) -> int:
            cur.execute(
                """UPDATE site_guide_runs
                      SET status = CASE WHEN attempts < max_attempts THEN 'queued' ELSE 'failed' END,
                          completed_at = CASE WHEN attempts < max_attempts THEN NULL ELSE now() END,
                          lease_owner = NULL, lease_expires_at = NULL, next_attempt_at = now(), updated_at = now(),
                          error_code = 'worker_lost', error_class = 'transient',
                          error_message = 'the worker processing this run stopped responding'
                    WHERE status = 'running' AND lease_expires_at < now()"""
            )
            return cur.rowcount

        return self._one(q)

    def _finish_guide(
        self, run: GuideRun, worker_id: str, sets: str, params: tuple[Any, ...], usage: Usage, duration_ms: int
    ) -> None:
        def q(cur: psycopg.Cursor[dict[str, Any]]) -> None:
            cur.execute(
                _GUIDE_FINISH.format(sets=sql.SQL(sets)),
                (
                    *params,
                    usage.calls,
                    usage.input_tokens,
                    usage.output_tokens,
                    duration_ms,
                    run.run_id,
                    worker_id,
                    run.attempts,
                ),
            )
            if cur.fetchone() is None:
                raise LeaseLost(run.run_id)
            self._usage(cur, run.provider, run.model, usage)

        self._one(q)

    def succeed_guide(
        self, run: GuideRun, worker_id: str, output: dict[str, Any], usage: Usage, duration_ms: int
    ) -> None:
        self._finish_guide(
            run,
            worker_id,
            "status = 'succeeded', output = %s, completed_at = now(), error_code = NULL, error_class = NULL, "
            "error_message = NULL",
            (Jsonb(output),),
            usage,
            duration_ms,
        )

    def fail_guide(
        self, run: GuideRun, worker_id: str, err: AIError, retry_at: datetime | None, duration_ms: int
    ) -> None:
        if retry_at is not None:
            sets = "status = 'queued', next_attempt_at = %s, error_code = %s, error_class = %s, error_message = %s"
            params: tuple[Any, ...] = (retry_at, err.code, err.error_class, err.message[:1024])
        else:
            sets = "status = 'failed', completed_at = now(), error_code = %s, error_class = %s, error_message = %s"
            params = (err.code, err.error_class, err.message[:1024])
        self._finish_guide(run, worker_id, sets, params, err.usage, duration_ms)

    def _usage(self, cur: psycopg.Cursor[dict[str, Any]], provider: str, model: str, usage: Usage) -> None:
        if usage.calls:
            cur.execute(
                """INSERT INTO ai_usage (day, provider, model, requests, input_tokens, output_tokens)
                   VALUES ((now() AT TIME ZONE 'UTC')::date, %s, %s, %s, %s, %s)
                   ON CONFLICT (day, provider, model) DO UPDATE
                      SET requests = ai_usage.requests + EXCLUDED.requests,
                          input_tokens = ai_usage.input_tokens + EXCLUDED.input_tokens,
                          output_tokens = ai_usage.output_tokens + EXCLUDED.output_tokens""",
                (provider, model, usage.calls, usage.input_tokens, usage.output_tokens),
            )

    def _finish(
        self,
        cur: psycopg.Cursor[dict[str, Any]],
        run: ClaimedRun,
        worker_id: str,
        sets: str,
        params: tuple[Any, ...],
        usage: Usage,
        duration_ms: int,
    ) -> Terminal | None:
        cur.execute(
            _FINISH.format(sets=sql.SQL(sets)),
            (
                *params,
                usage.calls,
                usage.input_tokens,
                usage.output_tokens,
                duration_ms,
                run.run_id,
                worker_id,
                run.attempts,
            ),
        )
        row = cur.fetchone()
        if row is None:
            raise LeaseLost(run.run_id)
        self._usage(cur, run.provider, run.model, usage)
        return Terminal(**row) if row["status"] in ("succeeded", "failed") else None

    def succeed(
        self, run: ClaimedRun, worker_id: str, output: dict[str, Any], usage: Usage, duration_ms: int
    ) -> Terminal | None:
        return self._one(
            lambda cur: self._finish(
                cur,
                run,
                worker_id,
                "status = 'succeeded', output = %s, completed_at = now(), error_code = NULL, error_class = NULL, "
                "error_message = NULL",
                (Jsonb(output),),
                usage,
                duration_ms,
            )
        )

    def fail(
        self, run: ClaimedRun, worker_id: str, err: AIError, retry_at: datetime | None, duration_ms: int
    ) -> Terminal | None:
        if retry_at is not None:
            sets = "status = 'queued', next_attempt_at = %s, error_code = %s, error_class = %s, error_message = %s"
            params: tuple[Any, ...] = (retry_at, err.code, err.error_class, err.message[:1024])
        else:
            sets = "status = 'failed', completed_at = now(), error_code = %s, error_class = %s, error_message = %s"
            params = (err.code, err.error_class, err.message[:1024])
        return self._one(lambda cur: self._finish(cur, run, worker_id, sets, params, err.usage, duration_ms))

    def save_chunks(self, run: ClaimedRun, worker_id: str, chunks: list[Chunk]) -> None:
        """Store a source's chunks (idempotent) and drop its chunks from older content or
        configurations, in one transaction, only while this worker holds the run's lease."""

        def q(cur: psycopg.Cursor[dict[str, Any]]) -> None:
            cur.execute(
                "SELECT 1 FROM ai_runs WHERE run_id = %s AND status = 'running' AND lease_owner = %s AND attempts = %s"
                " FOR UPDATE",
                (run.run_id, worker_id, run.attempts),
            )
            if cur.fetchone() is None:
                raise LeaseLost(run.run_id)
            cur.execute(
                """DELETE FROM ai_chunks WHERE source_id = %s
                     AND NOT (content_hash = %s AND embedding_model = %s AND embedding_version = %s)""",
                (run.source_id, run.content_hash, run.model, run.prompt_version),
            )
            prefix = f"{run.source_id}:{run.content_hash.removeprefix('sha256:')[:16]}:{run.model}@{run.prompt_version}"
            for c in chunks:
                cur.execute(
                    """INSERT INTO ai_chunks (chunk_id, job_id, source_id, owner, chunk_index, char_start, char_end,
                                              text, content_hash, embedding_model, embedding_version, embedding)
                       VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s::vector)
                       ON CONFLICT (chunk_id) DO NOTHING""",
                    (
                        f"{prefix}:{c.index}",
                        run.job_id,
                        run.source_id,
                        run.owner,
                        c.index,
                        c.start,
                        c.end,
                        c.text[:16384],
                        run.content_hash,
                        run.model,
                        run.prompt_version,
                        "[" + ",".join(f"{x:.7g}" for x in c.vector) + "]",
                    ),
                )

        self._one(q)

    def skip(self, run: ClaimedRun, worker_id: str, reason: str) -> None:
        self._one(
            lambda cur: self._finish(
                cur,
                run,
                worker_id,
                "status = 'skipped', completed_at = now(), output = %s",
                (Jsonb({"skipped": reason}),),
                Usage(),
                0,
            )
        )
