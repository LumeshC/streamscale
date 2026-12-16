"""PostgreSQL access for the worker: claim, persist outcomes, reload outcomes
for redelivery. Every state change happens in one transaction guarded by the
worker's lease (lease_owner + attempts)."""

from __future__ import annotations

import json
from dataclasses import dataclass
from datetime import datetime
from typing import Any

import psycopg
from psycopg.rows import dict_row

from . import metrics, normalize
from .errors import InfraError, LeaseLost, ResultRejected
from .metrics import timed_db


def rejects_data(exc: psycopg.Error) -> bool:
    """True when the server refused the values themselves: class 22 (data exception, such as NUL
    in jsonb), class 54 (a value over a server limit) or a check / not-null violation. The same
    values are refused every time, so this is not an outage."""
    state = exc.sqlstate or ""
    return isinstance(exc, psycopg.DataError) or state[:2] in ("22", "54") or state in ("23502", "23514")


@dataclass
class ClaimResult:
    claimed: bool
    status: str | None = None  # current status when not claimed
    attempts: int | None = None


@dataclass
class ResultFields:
    status: str
    source_type: str
    content_type: str
    profile: str
    title: str | None
    text_excerpt: str | None
    text_length: int
    structured_data: dict[str, Any] | None
    metadata: dict[str, Any]
    warnings: list[dict[str, str]]
    content_hash: str
    bytes_fetched: int
    raw_object_key: str | None
    result_object_key: str
    text_object_key: str | None
    structured_object_key: str | None
    connector_name: str
    connector_version: str
    extracted_at: datetime
    final_url: str
    links: list[tuple[str, str | None, str | None, str]]
    search_text: str = ""  # title + text, capped at SEARCH_TEXT_BYTES (Phase 8 full-text search)
    normalized: dict[str, Any] | None = None  # Phase 10 snapshot (normalize.snapshot)
    normalized_hash: str | None = None


@dataclass
class AttemptFields:
    worker_id: str
    outcome: str
    error_code: str | None
    error_class: str | None
    error_message: str | None
    http_status: int | None
    bytes_fetched: int | None
    fetch_ms: int | None
    extract_ms: int | None
    kafka_topic: str
    kafka_partition: int
    kafka_offset: int
    started_at: datetime
    finished_at: datetime


class DB:
    def __init__(self, dsn: str) -> None:
        self.dsn = dsn
        self._conn: psycopg.Connection[dict[str, Any]] | None = None

    def _c(self) -> psycopg.Connection[dict[str, Any]]:
        if self._conn is None or self._conn.closed or self._conn.broken:
            try:
                # autocommit + explicit transaction() blocks: every state change is one tx.
                self._conn = psycopg.connect(
                    self.dsn,
                    row_factory=dict_row,
                    connect_timeout=5,
                    autocommit=True,
                    application_name="extraction-worker",
                    # A worker never waits on a row lock for long (it retries the message later),
                    # and the server ends a session left inside a transaction: a worker that hung
                    # mid-transaction once held a source's lock for 40 minutes (2026-12-11).
                    options="-c lock_timeout=30s -c idle_in_transaction_session_timeout=60s",
                )
            except psycopg.Error as exc:
                raise InfraError("postgres", exc) from exc
        return self._conn

    def close(self) -> None:
        if self._conn is not None:
            self._conn.close()

    def ping(self) -> None:
        try:
            with self._c().transaction():
                self._c().execute("SELECT 1")
        except psycopg.Error as exc:
            self._conn = None
            raise InfraError("postgres", exc) from exc

    def _tx(self) -> Any:
        return self._c().transaction()

    @timed_db(metrics.active, "claim")
    def claim(self, source_id: str, attempt: int, worker_id: str, lease_s: int) -> ClaimResult:
        try:
            with self._tx():
                row = (
                    self._c()
                    .execute(
                        # Re-claiming our own live lease (same attempt) does not consume an attempt:
                        # that is the retry path after a worker infrastructure error.
                        """UPDATE extraction_sources
                          SET attempts = CASE WHEN status = 'running' AND lease_owner = %(w)s AND attempts = %(a)s
                                              THEN attempts ELSE attempts + 1 END,
                              status = 'running', lease_owner = %(w)s,
                              lease_expires_at = now() + make_interval(secs => %(lease)s),
                              next_attempt_at = NULL, updated_at = now()
                        WHERE source_id = %(s)s
                          AND ((attempts = %(a)s - 1
                                AND (status IN ('pending_dispatch', 'queued', 'retry_scheduled')
                                     OR (status = 'running' AND lease_expires_at < now())))
                               OR (status = 'running' AND lease_owner = %(w)s AND attempts = %(a)s))
                    RETURNING job_id::text""",
                        {"w": worker_id, "lease": lease_s, "s": source_id, "a": attempt},
                    )
                    .fetchone()
                )
                if row is not None:
                    self._c().execute("SELECT extraction_recompute_job(%s)", (row["job_id"],))
                    return ClaimResult(True)
                cur = (
                    self._c()
                    .execute("SELECT status, attempts FROM extraction_sources WHERE source_id = %s", (source_id,))
                    .fetchone()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc
        if cur is None:
            return ClaimResult(False, None, None)
        return ClaimResult(False, cur["status"], cur["attempts"])

    def _guarded_update(self, source_id: str, worker_id: str, attempt: int, sets: str, params: dict[str, Any]) -> str:
        row = (
            self._c()
            .execute(
                f"""UPDATE extraction_sources
                    SET {sets}, lease_owner = NULL, lease_expires_at = NULL, updated_at = now()
                 WHERE source_id = %(s)s AND lease_owner = %(w)s AND attempts = %(a)s AND status = 'running'
             RETURNING job_id::text""",  # noqa: S608 - `sets` is a constant from this module
                {**params, "s": source_id, "w": worker_id, "a": attempt},
            )
            .fetchone()
        )
        if row is None:
            raise LeaseLost(source_id)
        job_id: str = row["job_id"]
        return job_id

    def _insert_attempt(self, source_id: str, attempt: int, a: AttemptFields) -> None:
        self._c().execute(
            """INSERT INTO extraction_attempts (source_id, attempt, worker_id, outcome, error_code, error_class,
                   error_message, http_status, bytes_fetched, fetch_ms, extract_ms, kafka_topic,
                   kafka_partition, kafka_offset, started_at, finished_at)
               VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)
               ON CONFLICT (source_id, attempt) DO NOTHING""",
            (
                source_id,
                attempt,
                a.worker_id,
                a.outcome,
                a.error_code,
                a.error_class,
                a.error_message,
                a.http_status,
                a.bytes_fetched,
                a.fetch_ms,
                a.extract_ms,
                a.kafka_topic,
                a.kafka_partition,
                a.kafka_offset,
                a.started_at,
                a.finished_at,
            ),
        )

    @timed_db(metrics.active, "persist_success")
    def persist_success(self, source_id: str, attempt: int, worker_id: str, r: ResultFields, a: AttemptFields) -> str:
        try:
            with self._tx():
                job_id = self._guarded_update(
                    source_id,
                    worker_id,
                    attempt,
                    """status = 'succeeded', source_type = %(st)s, content_type = %(ct)s, final_url = %(fu)s,
                       last_error_code = NULL, last_error_class = NULL, last_error_message = NULL,
                       next_attempt_at = NULL, completed_at = now()""",
                    {"st": r.source_type, "ct": r.content_type, "fu": r.final_url},
                )
                self._insert_attempt(source_id, attempt, a)
                self._c().execute(
                    """INSERT INTO extraction_results (source_id, job_id, attempt, schema_version, status,
                           source_type, content_type, profile, title, text_excerpt, text_length, structured_data,
                           metadata, warnings, link_count, content_hash, bytes_fetched, raw_object_key,
                           result_object_key, text_object_key, structured_object_key, connector_name,
                           connector_version, extracted_at, search_text, search_tsv, normalized_hash, normalized)
                       VALUES (%(s)s, %(j)s, %(a)s, 'extraction-result/1', %(status)s, %(st)s, %(ct)s, %(profile)s,
                           %(title)s, %(excerpt)s, %(tlen)s, %(sd)s, %(meta)s, %(warn)s, %(lc)s, %(hash)s, %(bytes)s,
                           %(raw)s, %(res)s, %(txt)s, %(sobj)s, %(cn)s, %(cv)s, %(at)s,
                           %(search)s, to_tsvector('simple', %(search)s), %(nhash)s, %(norm)s)
                       ON CONFLICT (source_id) DO UPDATE SET
                           attempt = EXCLUDED.attempt, status = EXCLUDED.status, source_type = EXCLUDED.source_type,
                           content_type = EXCLUDED.content_type, profile = EXCLUDED.profile, title = EXCLUDED.title,
                           text_excerpt = EXCLUDED.text_excerpt, text_length = EXCLUDED.text_length,
                           structured_data = EXCLUDED.structured_data, metadata = EXCLUDED.metadata,
                           warnings = EXCLUDED.warnings, link_count = EXCLUDED.link_count,
                           content_hash = EXCLUDED.content_hash, bytes_fetched = EXCLUDED.bytes_fetched,
                           raw_object_key = EXCLUDED.raw_object_key, result_object_key = EXCLUDED.result_object_key,
                           text_object_key = EXCLUDED.text_object_key,
                           structured_object_key = EXCLUDED.structured_object_key,
                           connector_name = EXCLUDED.connector_name, connector_version = EXCLUDED.connector_version,
                           extracted_at = EXCLUDED.extracted_at,
                           search_text = EXCLUDED.search_text, search_tsv = EXCLUDED.search_tsv,
                           normalized_hash = EXCLUDED.normalized_hash, normalized = EXCLUDED.normalized
                       WHERE EXCLUDED.attempt >= extraction_results.attempt""",
                    {
                        "s": source_id,
                        "j": job_id,
                        "a": attempt,
                        "status": r.status,
                        "st": r.source_type,
                        "ct": r.content_type,
                        "profile": r.profile,
                        "title": r.title,
                        "excerpt": r.text_excerpt,
                        "tlen": r.text_length,
                        "sd": json.dumps(r.structured_data) if r.structured_data is not None else None,
                        "meta": json.dumps(r.metadata),
                        "warn": json.dumps(r.warnings),
                        "lc": len(r.links),
                        "hash": r.content_hash,
                        "bytes": r.bytes_fetched,
                        "raw": r.raw_object_key,
                        "res": r.result_object_key,
                        "txt": r.text_object_key,
                        "sobj": r.structured_object_key,
                        "cn": r.connector_name,
                        "cv": r.connector_version,
                        "at": r.extracted_at,
                        "search": r.search_text,
                        "nhash": r.normalized_hash,
                        "norm": json.dumps(r.normalized, ensure_ascii=False) if r.normalized is not None else None,
                    },
                )
                self._c().execute("DELETE FROM extracted_links WHERE source_id = %s", (source_id,))
                if r.links:
                    with self._c().cursor() as cur:
                        cur.executemany(
                            """INSERT INTO extracted_links (source_id, position, url, anchor_text, rel, kind)
                               VALUES (%s, %s, %s, %s, %s, %s)""",
                            [(source_id, i, url, text, rel, kind) for i, (url, text, rel, kind) in enumerate(r.links)],
                        )
                self._record_version(source_id, r)
                row = self._c().execute("SELECT extraction_recompute_job(%s) AS s", (job_id,)).fetchone()
                self._c().execute("SELECT * FROM extraction_complete_followers(%s)", (source_id,))
                assert row is not None
                status: str = row["s"]
                return status
        except LeaseLost:
            raise
        except UnicodeEncodeError as exc:  # psycopg cannot encode the value: the data is at fault
            raise ResultRejected(exc) from exc
        except psycopg.Error as exc:
            if rejects_data(exc):
                raise ResultRejected(exc) from exc
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc

    @timed_db(metrics.active, "persist_failure")
    def persist_failure(
        self,
        source_id: str,
        attempt: int,
        worker_id: str,
        a: AttemptFields,
        *,
        retry_at: datetime | None,
        source_type: str | None,
        content_type: str | None,
        final_url: str | None,
    ) -> str:
        try:
            with self._tx():
                if retry_at is not None:
                    sets = """status = 'retry_scheduled', next_attempt_at = %(next)s, completed_at = NULL"""
                else:
                    sets = """status = 'failed', next_attempt_at = NULL, completed_at = now()"""
                job_id = self._guarded_update(
                    source_id,
                    worker_id,
                    attempt,
                    sets
                    + """, last_error_code = %(code)s, last_error_class = %(cls)s, last_error_message = %(msg)s,
                              source_type = COALESCE(%(st)s, source_type),
                              content_type = COALESCE(%(ct)s, content_type),
                              final_url = COALESCE(%(fu)s, final_url)""",
                    {
                        "next": retry_at,
                        "code": a.error_code,
                        "cls": a.error_class,
                        "msg": a.error_message,
                        "st": source_type,
                        "ct": content_type,
                        "fu": final_url,
                    },
                )
                self._insert_attempt(source_id, attempt, a)
                row = self._c().execute("SELECT extraction_recompute_job(%s) AS s", (job_id,)).fetchone()
                if retry_at is None:  # terminal: sources waiting for this one fail the same way
                    self._c().execute("SELECT * FROM extraction_complete_followers(%s)", (source_id,))
                assert row is not None
                status: str = row["s"]
                return status
        except LeaseLost:
            raise
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc

    def _record_version(self, source_id: str, r: ResultFields) -> None:
        """Phase 10 versioning, inside the success transaction. A new version only when the
        normalized content differs from the document's latest version; otherwise the latest
        version records one more check. Sources created before Phase 10 have no document key."""
        c = self._c()
        src = c.execute(
            """SELECT s.document_key, s.canonical_url, s.config_version, s.version, j.owner, j.profile,
                      j.render_mode, coalesce((j.options->>'ocr')::boolean, false) AS ocr
                 FROM extraction_sources s JOIN extraction_jobs j ON j.job_id = s.job_id
                WHERE s.source_id = %s""",
            (source_id,),
        ).fetchone()
        if src is None or not src["document_key"] or r.normalized_hash is None or src["version"] is not None:
            return
        doc = c.execute(
            """INSERT INTO extraction_documents (document_id, owner, document_key, canonical_url, profile, render_mode,
                                                ocr, config_version)
               VALUES (gen_random_uuid(), %(o)s, %(k)s, %(u)s, %(p)s, %(rm)s, %(ocr)s, %(cv)s)
               ON CONFLICT (owner, document_key) DO UPDATE SET updated_at = now()
               RETURNING document_id::text AS document_id, latest_version""",
            {
                "o": src["owner"],
                "k": src["document_key"],
                "u": src["canonical_url"],
                "p": src["profile"],
                "rm": src["render_mode"],
                "ocr": src["ocr"],
                "cv": src["config_version"] or "",
            },
        ).fetchone()
        assert doc is not None
        doc_id, latest = doc["document_id"], int(doc["latest_version"])
        prev = None
        if latest:
            prev = c.execute(
                """SELECT v.normalized_hash, r.normalized FROM extraction_versions v
                     LEFT JOIN extraction_results r ON r.source_id = v.source_id
                    WHERE v.document_id = %s AND v.version = %s""",
                (doc_id, latest),
            ).fetchone()
        if prev is not None and prev["normalized_hash"] == r.normalized_hash:
            c.execute(
                """UPDATE extraction_versions SET checks = checks + 1, last_checked_at = now()
                    WHERE document_id = %s AND version = %s""",
                (doc_id, latest),
            )
            version, kind = latest, "unchanged"
        else:
            version, kind = latest + 1, "first" if latest == 0 else "changed"
            summary = (
                normalize.change_summary(prev["normalized"] if prev else None, r.normalized or {}) if latest else {}
            )
            c.execute(
                """INSERT INTO extraction_versions (document_id, version, source_id, normalized_hash, raw_hash,
                          extracted_at, connector_name, connector_version, config_version, normalizer_version,
                          change_kind, change_summary, last_checked_at)
                   VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, now())""",
                (
                    doc_id,
                    version,
                    source_id,
                    r.normalized_hash,
                    r.content_hash,
                    r.extracted_at,
                    r.connector_name,
                    r.connector_version,
                    src["config_version"] or "",
                    normalize.NORMALIZER_VERSION,
                    kind,
                    json.dumps(summary),
                ),
            )
            c.execute("UPDATE extraction_documents SET latest_version = %s WHERE document_id = %s", (version, doc_id))
        c.execute("UPDATE extraction_documents SET last_checked_at = now() WHERE document_id = %s", (doc_id,))
        c.execute(
            "UPDATE extraction_sources SET document_id = %s, version = %s, change_kind = %s WHERE source_id = %s",
            (doc_id, version, kind, source_id),
        )

    @timed_db(metrics.active, "job_owner")
    def job_owner(self, job_id: str) -> str:
        try:
            with self._tx():
                row = self._c().execute("SELECT owner FROM extraction_jobs WHERE job_id = %s", (job_id,)).fetchone()
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc
        if row is None:
            raise LeaseLost(job_id)  # the job is gone (deleted): drop the work
        return str(row["owner"])

    @timed_db(metrics.active, "reserve_object")
    def reserve_object(self, key: str, owner: str, sha256_hex: str, kind: str, size: int) -> bool:
        """Register a content-addressed object and mark it as referenced now. Returns True when
        the caller must upload it (new, or a previous upload never completed). An object the
        cleanup job is deleting raises InfraError: the message is retried after a back-off
        (no attempt is charged) and the object is uploaded again once the cleanup finished."""
        try:
            with self._tx():
                row = (
                    self._c()
                    .execute(
                        """INSERT INTO extraction_objects (object_key, owner, sha256, kind, size_bytes)
                           VALUES (%s, %s, %s, %s, %s)
                           ON CONFLICT (object_key) DO UPDATE SET last_referenced_at = now()
                           RETURNING state""",
                        (key, owner, sha256_hex, kind, size),
                    )
                    .fetchone()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc
        assert row is not None
        if row["state"] == "deleting":
            raise InfraError("objects", RuntimeError("stored object is being cleaned up; retry later"))
        return bool(row["state"] == "pending")

    @timed_db(metrics.active, "touch_object")
    def touch_object(self, key: str) -> bool:
        """Mark a live object as referenced now. False if it no longer exists; raises InfraError
        while the cleanup job is deleting it (retry later)."""
        try:
            with self._tx():
                row = (
                    self._c()
                    .execute(
                        "UPDATE extraction_objects SET last_referenced_at = now() "
                        "WHERE object_key = %s RETURNING state",
                        (key,),
                    )
                    .fetchone()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc
        if row is None:
            return False
        if row["state"] == "deleting":
            raise InfraError("objects", RuntimeError("stored object is being cleaned up; retry later"))
        return bool(row["state"] == "live")

    @timed_db(metrics.active, "object_live")
    def object_live(self, key: str) -> None:
        try:
            with self._tx():
                self._c().execute(
                    "UPDATE extraction_objects SET state = 'live', last_referenced_at = now() "
                    "WHERE object_key = %s AND state = 'pending'",
                    (key,),
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc

    @timed_db(metrics.active, "latest_version_objects")
    def latest_version_objects(self, source_id: str) -> dict[str, Any] | None:
        """The stored objects of the latest version of this source's document (Phase 10.2), so
        an extraction whose normalized content is unchanged can reference them instead of
        storing another copy. None when there is no such version or its objects are gone."""
        try:
            with self._tx():
                return (
                    self._c()
                    .execute(
                        """SELECT v.normalized_hash, r.raw_object_key, r.text_object_key, r.structured_object_key
                             FROM extraction_sources s
                             JOIN extraction_jobs j ON j.job_id = s.job_id
                             JOIN extraction_documents d ON d.owner = j.owner AND d.document_key = s.document_key
                             JOIN extraction_versions v
                               ON v.document_id = d.document_id AND v.version = d.latest_version
                             JOIN extraction_results r ON r.source_id = v.source_id
                            WHERE s.source_id = %s AND r.raw_object_key IS NOT NULL""",
                        (source_id,),
                    )
                    .fetchone()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc

    @timed_db(metrics.active, "completed_followers")
    def completed_followers(self, leader_id: str) -> list[dict[str, Any]]:
        """Sources that joined leader_id and were completed with it (for their outcome events)."""
        try:
            with self._tx():
                return list(
                    self._c()
                    .execute(
                        """SELECT s.source_id::text AS source_id, s.job_id::text AS job_id, s.status,
                                  s.normalized_url, s.last_error_code, s.last_error_class, s.last_error_message,
                                  j.status AS job_status, r.result_object_key
                             FROM extraction_sources s
                             JOIN extraction_jobs j ON j.job_id = s.job_id
                             LEFT JOIN extraction_results r ON r.source_id = s.source_id
                            WHERE s.joined_source_id = %s AND s.status IN ('succeeded', 'failed')""",
                        (leader_id,),
                    )
                    .fetchall()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc

    @timed_db(metrics.active, "load_outcome")
    def load_outcome(self, source_id: str, attempt: int) -> dict[str, Any] | None:
        """State needed to (re)publish an attempt's outcome messages."""
        try:
            with self._tx():
                row = (
                    self._c()
                    .execute(
                        """SELECT s.status, s.attempts, s.max_attempts, s.next_attempt_at, s.last_error_code,
                              s.last_error_class, s.last_error_message, s.job_id::text AS job_id,
                              j.status AS job_status,
                              a.http_status, a.error_message AS attempt_error_message, a.outcome,
                              r.attempt AS result_attempt, r.result_object_key, r.content_hash, r.source_type,
                              r.content_type, r.connector_name, r.connector_version, r.bytes_fetched,
                              jsonb_array_length(r.warnings) AS warning_count, s.final_url
                         FROM extraction_sources s
                         JOIN extraction_jobs j ON j.job_id = s.job_id
                         LEFT JOIN extraction_attempts a ON a.source_id = s.source_id AND a.attempt = %(a)s
                         LEFT JOIN extraction_results r ON r.source_id = s.source_id
                        WHERE s.source_id = %(s)s""",
                        {"s": source_id, "a": attempt},
                    )
                    .fetchone()
                )
        except psycopg.Error as exc:
            self._conn = None if isinstance(exc, psycopg.OperationalError) else self._conn
            raise InfraError("postgres", exc) from exc
        return row
