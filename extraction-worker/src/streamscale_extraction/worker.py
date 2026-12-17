"""Per-message processing (spec H3): decode → delay → claim → robots → fetch →
classify → extract → store → persist → produce → (caller) commit."""

from __future__ import annotations

import contextlib
import hashlib
import json
import logging
import random
import time
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Any, Protocol

from opentelemetry.trace import Span, SpanKind

from . import contract, metrics, normalize, sandbox, tracing
from .classify import Classification, classify
from .clean import clean
from .config import Config
from .connectors import connector_for, extract_sandboxed
from .connectors.audit import has_noindex
from .connectors.base import ConnectorOutput, ExtractContext, Limits
from .db import AttemptFields, ResultFields
from .errors import PERMANENT, TRANSIENT, ExtractionError, InfraError, LeaseLost, ResultRejected
from .fetch import FetchedPayload, Fetcher
from .log import redact_url, sanitize
from .render import RendererClient, needs_render
from .robots import Robots
from .sandbox import SandboxLimits
from .storage import OBJECTS_PREFIX, ObjectStore, cas_key, object_prefix

log = logging.getLogger("extraction-worker")

INLINE_TEXT_LIMIT = 64 * 1024
SEARCH_TEXT_BYTES = 256 * 1024  # matches extraction_results_search_text_len


def search_text(title: str | None, text: str) -> str:
    """Title + text for full-text search, capped on a UTF-8 boundary (NUL removed: PostgreSQL rejects it)."""
    s = ((title or "") + "\n" + text).replace("\x00", " ")
    b = s.encode()
    if len(b) <= SEARCH_TEXT_BYTES:
        return s
    return b[:SEARCH_TEXT_BYTES].decode(errors="ignore")


# JSON paging needs the worker's fetch layer; parsing is depth-checked and size-capped.
IN_PROCESS_TYPES = frozenset({"rest_api"})
EXCERPT_CHARS = 4096


class Producer(Protocol):
    def send(self, messages: list[tuple[str, str, bytes, dict[str, str]]]) -> None: ...


class Store(Protocol):
    def claim(self, source_id: str, attempt: int, worker_id: str, lease_s: int) -> Any: ...
    def persist_success(
        self, source_id: str, attempt: int, worker_id: str, r: ResultFields, a: AttemptFields
    ) -> str: ...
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
    ) -> str: ...
    def load_outcome(self, source_id: str, attempt: int) -> dict[str, Any] | None: ...
    def completed_followers(self, leader_id: str) -> list[dict[str, Any]]: ...
    def job_owner(self, job_id: str) -> str: ...
    def reserve_object(self, key: str, owner: str, sha256_hex: str, kind: str, size: int) -> bool: ...
    def object_live(self, key: str) -> None: ...
    def touch_object(self, key: str) -> bool: ...
    def latest_version_objects(self, source_id: str) -> dict[str, Any] | None: ...


@dataclass
class Delay(Exception):
    """The message is a retry that is not due yet."""

    until: datetime


@dataclass
class Incoming:
    topic: str
    partition: int
    offset: int
    key: str | None
    value: bytes
    headers: dict[str, str] = field(default_factory=dict)  # trace headers (Phase 11.3)


@dataclass
class Attempt:
    started: datetime
    payload: FetchedPayload | None = None
    classification: Classification | None = None
    output: ConnectorOutput | None = None
    connector_name: str | None = None
    connector_version: str | None = None
    error: ExtractionError | None = None
    extract_ms: int = 0
    html_bytes: int = 0  # body size as fetched (rendering replaces the payload)
    warnings: list[dict[str, str]] = field(default_factory=list)


def retry_delay_s(attempt: int, base: int, cap: int, retry_after: float | None) -> float:
    """H5: min(base*4^(attempt-1), max) ±20% jitter; Retry-After wins (capped)."""
    if retry_after is not None:
        return min(max(retry_after, 1.0), float(cap))
    d = min(base * (4 ** (attempt - 1)), cap)
    return float(d) * (0.8 + random.random() * 0.4)


def _parse_ts(s: str) -> datetime:
    return datetime.fromisoformat(s.replace("Z", "+00:00"))


class Worker:
    def __init__(
        self,
        cfg: Config,
        db: Store,
        store: ObjectStore,
        producer: Producer,
        fetcher: Fetcher,
        robots: Robots,
        renderer: RendererClient | None = None,
    ) -> None:
        self.cfg = cfg
        self.db = db
        self.store = store
        self.producer = producer
        self.fetcher = fetcher
        self.robots = robots
        self.renderer = renderer or RendererClient(cfg.renderer_url, cfg.render_timeout_ms, cfg.max_text_bytes)
        self.limits = Limits(api_max_pages=cfg.api_max_pages, max_text_bytes=cfg.max_text_bytes)

    # ---------- entry point ----------

    def handle(self, msg: Incoming) -> None:
        """Process one message. Raises Delay (not due) or InfraError (do not commit)."""
        # Phase 11.3: continue the trace of whoever published the message (the API request).
        with tracing.tracer().start_as_current_span(
            "extraction attempt",
            context=tracing.extract_headers(msg.headers),
            kind=SpanKind.CONSUMER,
            attributes={"messaging.system": "kafka", "messaging.destination.name": msg.topic},
            record_exception=False,
            set_status_on_exception=False,
        ) as span:
            try:
                self._handle(msg, span)
            except Delay:
                span.set_attribute("extraction.outcome", "delayed")
                raise
            except InfraError as exc:
                tracing.error(span, f"infra_{exc.dependency}")
                raise

    def _handle(self, msg: Incoming, span: Span) -> None:
        doc = self._decode(msg)
        if doc is None:
            return
        nb = doc.get("not_before")
        if nb:
            until = _parse_ts(nb)
            if until > datetime.now(UTC):
                raise Delay(until)
        # Phase 10.3: robots.txt Crawl-delay. Checked before the claim, so a source whose host
        # is not due yet is neither claimed nor charged an attempt.
        wait = self.robots.crawl_wait(doc["normalized_url"])
        if wait > 0:
            if (mx := metrics.active()) is not None:
                mx.crawl_waits.inc()
            log.info(
                "crawl_delay: host not due yet; message delayed",
                extra={"source_id": doc["source_id"], "wait_s": round(wait, 3)},
            )
            raise Delay(datetime.now(UTC) + timedelta(seconds=wait))
        source_id, attempt = doc["source_id"], int(doc["attempt"])
        span.set_attributes({"job_id": doc["job_id"], "source_id": source_id, "extraction.attempt": attempt})
        claim = self.db.claim(source_id, attempt, self.cfg.worker_id, self.cfg.lease_s)
        if not claim.claimed:
            if claim.attempts == attempt and claim.status in ("succeeded", "failed", "retry_scheduled"):
                log.info(
                    "redelivered after outcome was persisted; republishing",
                    extra={"source_id": source_id, "attempt": attempt, "status": claim.status},
                )
                self._publish_outcome(doc, msg, attempt)
            else:
                log.info(
                    "skip_stale_message",
                    extra={
                        "source_id": source_id,
                        "attempt": attempt,
                        "status": claim.status,
                        "current_attempts": claim.attempts,
                    },
                )
            return

        log.info(
            "extraction attempt started",
            extra={
                "source_id": source_id,
                "job_id": doc["job_id"],
                "attempt": attempt,
                "url": redact_url(doc["normalized_url"]),
            },
        )
        a = self._run(doc)
        mx = metrics.active()
        connector = a.classification.source_type if a.classification else None
        try:
            with mx.stage(connector, "persist") if mx else contextlib.nullcontext():
                if a.error is None:
                    try:
                        self._persist_success(doc, msg, attempt, a)
                    except (ResultRejected, ValueError) as exc:
                        # Content that cannot be encoded, breaks the result contract or is refused
                        # by PostgreSQL fails this source only; retrying would block the queue.
                        reason = str(exc) if isinstance(exc, ResultRejected) else type(exc).__name__
                        log.warning("result could not be stored", extra={"source_id": source_id, "exc_type": reason})
                        a.error = ExtractionError(
                            "unstorable_content", f"the extracted content could not be stored ({reason})"
                        )
                if a.error is not None:
                    self._persist_failure(doc, msg, attempt, a)
        except LeaseLost:
            log.warning(
                "lease_lost: another worker or the sweeper took over; result dropped",
                extra={"source_id": source_id, "attempt": attempt},
            )
            return
        finally:
            if a.error is not None:
                tracing.error(span, a.error.code)
            span.set_attribute("extraction.outcome", "failed" if a.error else "succeeded")
        if mx is not None:
            e = a.error
            if contract.is_site_report(doc):
                mx.report_page("failed" if e else "succeeded", e.code if e else None)
            else:
                mx.attempt(
                    "failed" if e else "succeeded", e.error_class if e else None, e.code if e else None, connector
                )
            if a.payload is not None:
                mx.bytes.labels(metrics.bounded(connector, metrics.SOURCE_TYPES)).observe(len(a.payload.body))
                mx.duration.labels(metrics.bounded(connector, metrics.CONNECTORS), "fetch").observe(
                    a.payload.fetch_ms / 1000
                )
        self._publish_outcome(doc, msg, attempt)

    # ---------- decode ----------

    def _decode(self, msg: Incoming) -> dict[str, Any] | None:
        reason, detail, doc = None, "", None
        try:
            doc = json.loads(msg.value)
        except ValueError:
            reason, detail = "malformed_message", "not valid JSON"
        if reason is None:
            if not isinstance(doc, dict):
                reason, detail = "malformed_message", "not a JSON object"
            elif doc.get("schema_version") != contract.SCHEMA_VERSION:
                reason, detail = "unsupported_schema_version", f"schema_version={doc.get('schema_version')!r}"
            else:
                try:
                    contract.validate(self.cfg.contract_dir, "job", doc)
                except contract.SchemaError as exc:
                    reason, detail = "malformed_message", str(exc)
        if reason is None:
            assert isinstance(doc, dict)
            return doc
        ids = doc if isinstance(doc, dict) else {}
        log.warning(
            "job message rejected to DLQ",
            extra={"reason": reason, "topic": msg.topic, "partition": msg.partition, "offset": msg.offset},
        )
        self.producer.send(
            [
                self._dlq(
                    msg,
                    reason,
                    "malformed",
                    0,
                    sanitize(detail, 256),
                    str(ids.get("job_id") or ""),
                    str(ids.get("source_id") or ""),
                )
            ]
        )
        return None

    def _dlq(
        self, msg: Incoming, reason: str, cls: str, attempts: int, error: str, job_id: str, source_id: str
    ) -> tuple[str, str, bytes, dict[str, str]]:
        if (mx := metrics.active()) is not None:
            mx.dlq.labels(
                metrics.bounded(reason, {"retries_exhausted", "malformed_message", "unsupported_schema_version"})
            ).inc()
        headers = {
            "dlq.reason": reason,
            "dlq.kind": cls,
            "dlq.failure_class": cls,
            "dlq.original_topic": msg.topic,
            "dlq.partition": str(msg.partition),
            "dlq.offset": str(msg.offset),
            "dlq.attempts": str(attempts),
            "dlq.error": error,
        }
        if job_id:
            headers["dlq.job_id"] = job_id
        if source_id:
            headers["dlq.source_id"] = source_id
        return (self.cfg.topics.dlq, msg.key or source_id or "", msg.value, headers)

    # ---------- the attempt ----------

    def _fetch_checked(self, url: str) -> FetchedPayload:
        """robots.txt counts for every address on the way, redirects included."""
        self.robots.check(url)
        return self.fetcher.fetch(url, on_redirect=self.robots.check)

    def _extract(self, source_type: str, payload: FetchedPayload, c: Classification, ctx: ExtractContext) -> Any:
        if source_type in IN_PROCESS_TYPES or not self.cfg.sandbox:
            # rest_api fetches further pages through the worker's fetch layer (robots, proxy).
            ctx.fetch_page = self._fetch_checked
            return connector_for(source_type).extract(payload, c, ctx)
        return sandbox.run(
            extract_sandboxed,
            (source_type, payload, c, ctx),
            SandboxLimits(timeout_s=max(1.0, ctx.remaining()), memory_mb=self.cfg.parse_memory_mb),
        )

    def _render(self, a: Attempt, ctx: ExtractContext) -> None:
        """Render the page in the isolated browser and extract the resulting DOM."""
        assert a.payload is not None and a.classification is not None
        static = a.payload
        mx = metrics.active()
        with mx.stage("html", "render") if mx else contextlib.nullcontext():
            r = self.renderer.render(static.final_url)
        if r.final_url != static.final_url:  # a script moved on: robots.txt counts there, too
            self.robots.check(r.final_url)
        body = r.html.encode()
        a.payload = FetchedPayload(
            url=static.url,
            final_url=r.final_url,
            status=r.status,
            headers={**static.headers, "content-type": "text/html; charset=utf-8"},
            content_disposition=None,
            body=body,
            redirect_chain=static.redirect_chain + r.redirect_chain,
            fetch_ms=static.fetch_ms,
            audit_headers=static.audit_headers,
            tls_expires_at=static.tls_expires_at,
        )
        a.classification = Classification(
            "html_rendered", "text/html", static.declared_content_type, "utf-8", list(a.classification.warnings)
        )
        out = self._extract("html_rendered", a.payload, a.classification, ctx)
        out.metadata.update(
            rendered=True,
            render_ms=r.render_ms,
            blocked_requests=r.blocked_requests,
            static_content_hash=static.content_hash,
        )
        a.output = out

    def _measure(self, a: Attempt) -> None:
        """Phase 15.1: how long a page of a website report takes to load. Its content was read before."""
        assert a.payload is not None and a.classification is not None
        if a.classification.source_type != "html":
            raise ExtractionError("unsupported_content_type", "only web pages can be measured")
        a.output = ConnectorOutput(metadata={"audit": {"browser": self.renderer.measure(a.payload.final_url)}})

    def _run(self, doc: dict[str, Any]) -> Attempt:
        a = Attempt(started=datetime.now(UTC))
        try:
            with tracing.tracer().start_as_current_span("extraction fetch"):
                a.payload = self._fetch_checked(doc["normalized_url"])
            a.classification = classify(
                a.payload.body,
                a.payload.declared_content_type,
                a.payload.final_url,
                a.payload.content_disposition,
                a.payload.link_header,
            )
            ctx = ExtractContext(
                deadline=time.monotonic() + self.cfg.parse_timeout_s,
                profile=doc["profile"],
                render_mode=doc["render_mode"],
                options=dict(doc.get("options") or {}),
                limits=self.limits,
                ocr_enabled=self.cfg.ocr_enabled,
                audit=contract.is_site_report(doc),
            )
            a.html_bytes = len(a.payload.body)
            t0 = time.monotonic()
            mode = doc["render_mode"]
            if ctx.audit and ctx.options.get("measure"):
                self._measure(a)
            elif a.classification.source_type == "html" and mode == "always":
                self._render(a, ctx)
            else:
                mx = metrics.active()
                with mx.stage(a.classification.source_type, "parse") if mx else contextlib.nullcontext():
                    static_out: ConnectorOutput = self._extract(
                        a.classification.source_type, a.payload, a.classification, ctx
                    )
                a.output = static_out
                if (
                    a.classification.source_type == "html"
                    and mode == "auto"
                    and needs_render(a.payload.body, static_out.text)
                ):
                    static_payload, static_c = a.payload, a.classification
                    try:
                        self._render(a, ctx)
                    except ExtractionError as exc:
                        # auto mode: keep the static result and say why rendering did not happen.
                        a.payload, a.classification, a.output = static_payload, static_c, static_out
                        static_out.warn(
                            "render_failed", f"page looked client-rendered but rendering failed ({exc.code})"
                        )
            assert a.output is not None
            a.output.make_storable()
            connector = connector_for(a.classification.source_type)
            a.connector_name, a.connector_version = connector.name, connector.version
            a.extract_ms = int((time.monotonic() - t0) * 1000)
        except ExtractionError as exc:
            a.error = exc
        except InfraError:
            raise
        except Exception as exc:  # connector bugs must not kill the worker
            log.exception("connector crashed", extra={"source_id": doc["source_id"]})
            a.error = ExtractionError("connector_crash", f"connector raised {type(exc).__name__}")
        return a

    # ---------- persistence ----------

    def _attempt_fields(self, msg: Incoming, a: Attempt, outcome: str) -> AttemptFields:
        e = a.error
        return AttemptFields(
            worker_id=self.cfg.worker_id,
            outcome=outcome,
            error_code=e.code if e else None,
            error_class=e.error_class if e else None,
            error_message=sanitize(e.message) if e else None,
            http_status=(e.http_status if e and e.http_status else (a.payload.status if a.payload else None)),
            bytes_fetched=len(a.payload.body) if a.payload else None,
            fetch_ms=a.payload.fetch_ms if a.payload else None,
            extract_ms=a.extract_ms if a.output else None,
            kafka_topic=msg.topic,
            kafka_partition=msg.partition,
            kafka_offset=msg.offset,
            started_at=a.started,
            finished_at=datetime.now(UTC),
        )

    def _persist_success(self, doc: dict[str, Any], msg: Incoming, attempt: int, a: Attempt) -> None:
        assert a.payload is not None and a.classification is not None and a.output is not None
        p, c, out = a.payload, a.classification, a.output
        source_type = out.source_type or c.source_type
        prefix = object_prefix(doc["job_id"], doc["source_id"], attempt)
        warnings = c.warnings + out.warnings
        text = out.text or ""
        text_bytes = text.encode()

        sd = out.structured_data
        inline_sd = sd if sd is None or len(json.dumps(sd)) <= self.limits.inline_structured_bytes else None
        metadata, _ = clean({"http_status": p.status, "headers": p.headers, **out.metadata})
        if contract.is_site_report(doc):
            metadata["sitemaps"] = clean(self.robots.sitemaps(doc["normalized_url"]))[0]
            metadata["audit"] = {
                **metadata.get("audit", {}),
                "headers": clean(p.audit_headers)[0],
                "noindex": bool(metadata.get("audit", {}).get("noindex"))
                or has_noindex(p.audit_headers.get("x-robots-tag")),
                "tls_expires_at": p.tls_expires_at,
                "redirects": len(p.redirect_chain),
                "bytes": a.html_bytes,  # as sent by the server, not as rendered
            }
        snap = normalize.snapshot(out.title, text, metadata, sd, [ln.url for ln in out.links])
        nhash = normalize.snapshot_hash(snap)

        # Phase 10.2: stored files are content-addressed per owner. When the normalized content
        # equals the document's latest version, its stored files are referenced instead of
        # storing another copy of practically the same page.
        keys: dict[str, str] = {"result": f"{prefix}/result.json"}
        prev = self.db.latest_version_objects(doc["source_id"])
        reused = prev is not None and prev["normalized_hash"] == nhash and self._touch_all(prev)
        if reused:
            assert prev is not None
            keys["raw"] = prev["raw_object_key"]
            for name, col in (("text", "text_object_key"), ("structured", "structured_object_key")):
                if prev[col]:
                    keys[name] = prev[col]
        else:
            owner = self.db.job_owner(doc["job_id"])
            keys["raw"] = self._store_object(
                owner, "raw", p.body, "application/octet-stream", {"content-hash": p.content_hash}
            )
            if text:
                keys["text"] = self._store_object(owner, "text", text_bytes, "text/plain; charset=utf-8")
            if out.structured_artifact is not None:
                keys["structured"] = self._store_object(
                    owner, "structured", out.structured_artifact, "application/json"
                )
            if sd is not None and inline_sd is None and "structured" not in keys:
                keys["structured"] = self._store_object(
                    owner, "structured", json.dumps(sd).encode(), "application/json"
                )
        if sd is not None and inline_sd is None:
            # Too large for PostgreSQL/result.json inline; kept as the structured artifact.
            inline_sd = {"external": True, "artifact": "structured"}
            warnings.append({"code": "structured_data_external", "message": "structured data stored as artifact"})

        links = [{"url": ln.url, "text": ln.text, "rel": ln.rel, "kind": ln.kind} for ln in out.links]
        status = "partial" if out.partial else "succeeded"
        extracted_at = datetime.now(UTC)
        result = {
            "schema_version": contract.RESULT_SCHEMA_VERSION,
            "job_id": doc["job_id"],
            "source_id": doc["source_id"],
            "attempt": attempt,
            "source_url": doc["url"],
            "final_url": p.final_url,
            "redirect_chain": p.redirect_chain,
            "source_type": source_type,
            "content_type": c.content_type,
            "declared_content_type": p.declared_content_type,
            "status": status,
            "profile": out.profile,
            "title": out.title,
            "extracted_text": text if text and len(text_bytes) <= INLINE_TEXT_LIMIT else None,
            "text_length": len(text),
            "text_truncated": len(text_bytes) > INLINE_TEXT_LIMIT,
            "structured_data": inline_sd,
            "metadata": metadata,
            "discovered_links": links,
            "content_hash": p.content_hash,
            "bytes_fetched": len(p.body),
            "extraction_timestamp": contract.rfc3339(extracted_at),
            "connector_name": a.connector_name,
            "connector_version": a.connector_version,
            "warnings": warnings,
            "error": None,
            "timings": {"fetch_ms": p.fetch_ms, "extract_ms": a.extract_ms},
        }
        contract.validate(self.cfg.contract_dir, "result", result)
        self.store.put(keys["result"], json.dumps(result, ensure_ascii=False).encode(), "application/json")

        assert a.connector_name is not None and a.connector_version is not None
        fields = ResultFields(
            status=status,
            source_type=source_type,
            content_type=c.content_type,
            profile=out.profile,
            title=out.title,
            text_excerpt=text[:EXCERPT_CHARS] or None,
            text_length=len(text),
            structured_data=inline_sd,
            metadata=metadata,
            warnings=warnings,
            content_hash=p.content_hash,
            bytes_fetched=len(p.body),
            raw_object_key=keys["raw"],
            result_object_key=keys["result"],
            text_object_key=keys.get("text"),
            structured_object_key=keys.get("structured"),
            connector_name=a.connector_name,
            connector_version=a.connector_version,
            extracted_at=extracted_at,
            final_url=p.final_url,
            links=[(ln.url, ln.text, ln.rel, ln.kind) for ln in out.links],
            search_text=search_text(out.title, text),
            normalized=snap,
            normalized_hash=nhash,
        )
        status = self.db.persist_success(
            doc["source_id"], attempt, self.cfg.worker_id, fields, self._attempt_fields(msg, a, "succeeded")
        )
        if (mx := metrics.active()) is not None and not contract.is_site_report(doc):
            mx.job_status(status)
        log.info(
            "extraction attempt succeeded",
            extra={
                "source_id": doc["source_id"],
                "job_id": doc["job_id"],
                "request_id": doc.get("request_id"),
                "attempt": attempt,
                "source_type": source_type,
                "bytes": len(p.body),
                "fetch_ms": p.fetch_ms,
                "extract_ms": a.extract_ms,
                "status": status,
            },
        )

    def _store_object(
        self, owner: str, kind: str, data: bytes, content_type: str, metadata: dict[str, str] | None = None
    ) -> str:
        """Store bytes once per owner and content (Phase 10.2) and return the key."""
        sha = hashlib.sha256(data).hexdigest()
        key = cas_key(owner, sha)
        if self.db.reserve_object(key, owner, sha, kind, len(data)):
            self.store.put(key, data, content_type, metadata)
            self.db.object_live(key)
        return key

    def _touch_all(self, prev: dict[str, Any]) -> bool:
        """Mark the previous version's stored objects as referenced now; False if one is gone."""
        for col in ("raw_object_key", "text_object_key", "structured_object_key"):
            key = prev.get(col)
            if key and key.startswith(OBJECTS_PREFIX) and not self.db.touch_object(key):
                return False
        return True

    def _persist_failure(self, doc: dict[str, Any], msg: Incoming, attempt: int, a: Attempt) -> None:
        e = a.error
        assert e is not None
        retry_at = None
        if e.error_class == TRANSIENT and attempt < int(doc["max_attempts"]):
            delay = retry_delay_s(attempt, self.cfg.retry_base_s, self.cfg.retry_max_s, e.retry_after_s)
            retry_at = datetime.now(UTC) + timedelta(seconds=delay)
        status = self.db.persist_failure(
            doc["source_id"],
            attempt,
            self.cfg.worker_id,
            self._attempt_fields(msg, a, "failed"),
            retry_at=retry_at,
            source_type=a.classification.source_type if a.classification else None,
            content_type=a.classification.content_type if a.classification else None,
            final_url=a.payload.final_url if a.payload else None,
        )
        if (mx := metrics.active()) is not None:
            if not contract.is_site_report(doc):
                mx.job_status(status)
            if retry_at is not None and not contract.is_site_report(doc):
                mx.retries.labels(metrics.error_code(e.code)).inc()
        log.info(
            "extraction attempt failed",
            extra={
                "source_id": doc["source_id"],
                "job_id": doc["job_id"],
                "request_id": doc.get("request_id"),
                "attempt": attempt,
                "code": e.code,
                "class": e.error_class,
                "error_code": e.code,
                "error_class": e.error_class,
                "will_retry": retry_at is not None,
                "status": status,
            },
        )

    # ---------- outcome messages (same path for first delivery and redelivery) ----------

    def _publish_outcome(self, doc: dict[str, Any], msg: Incoming, attempt: int) -> None:
        st = self.db.load_outcome(doc["source_id"], attempt)
        if st is None:
            return
        msgs = self.outcome_messages(doc, msg, attempt, st)
        if st["status"] in ("succeeded", "failed"):
            msgs += self.follower_messages(doc, attempt)
        if msgs:
            self.producer.send(msgs)

    def follower_messages(self, doc: dict[str, Any], attempt: int) -> list[tuple[str, str, bytes, dict[str, str]]]:
        """extraction.processed for sources that joined this one (Phase 10): they finished with
        it, so consumers (AI enrichment) see them as processed too. Deterministic message IDs
        make republishing on redelivery harmless."""
        out: list[tuple[str, str, bytes, dict[str, str]]] = []
        rid = doc.get("request_id")
        for f in self.db.completed_followers(doc["source_id"]):
            ok = f["status"] == "succeeded"
            err = None
            if not ok:
                err = {
                    "code": f["last_error_code"] or "internal",
                    "class": f["last_error_class"] or PERMANENT,
                    "message": (f["last_error_message"] or "")[:1024],
                    "retryable": False,
                }
            body = {
                **contract.envelope(contract.TYPE_SOURCE_PROCESSED, f["job_id"], f["source_id"], 1, rid),
                "final_status": f["status"],
                "result_ref": f"s3://{self.store.bucket}/{f['result_object_key']}" if ok else None,
                "error": err,
                "attempts": 1,
                "job_status": f["job_status"],
            }
            contract.validate_message(self.cfg.contract_dir, body)
            hdr = {"schema_version": "1", "message_type": body["message_type"]}
            if rid:
                hdr["request_id"] = rid
            out.append((self.cfg.topics.processed, f["source_id"], contract.encode(body), hdr))
        return out

    def outcome_messages(
        self, doc: dict[str, Any], msg: Incoming, attempt: int, st: dict[str, Any]
    ) -> list[tuple[str, str, bytes, dict[str, str]]]:
        t = self.cfg.topics
        sid, jid, rid = doc["source_id"], doc["job_id"], doc.get("request_id")
        out: list[tuple[str, str, bytes, dict[str, str]]] = []

        def add(topic: str, body: dict[str, Any]) -> None:
            contract.validate_message(self.cfg.contract_dir, body)
            hdr = {"schema_version": "1", "message_type": body["message_type"]}
            if rid:
                hdr["request_id"] = rid
            out.append((topic, sid, contract.encode(body), hdr))

        status = st["status"]
        if status == "succeeded" and st.get("result_attempt") == attempt:
            ref = f"s3://{self.store.bucket}/{st['result_object_key']}"
            add(
                t.completed,
                {
                    **contract.envelope(contract.TYPE_ATTEMPT_SUCCEEDED, jid, sid, attempt, rid),
                    "result_ref": ref,
                    "content_hash": st["content_hash"],
                    "source_type": st["source_type"],
                    "content_type": st["content_type"],
                    "connector_name": st["connector_name"],
                    "connector_version": st["connector_version"],
                    "bytes_fetched": int(st["bytes_fetched"]),
                    "warning_count": int(st["warning_count"] or 0),
                    "final_url": st["final_url"] or doc["normalized_url"],
                },
            )
            add(
                t.processed,
                {
                    **contract.envelope(contract.TYPE_SOURCE_PROCESSED, jid, sid, attempt, rid),
                    "final_status": "succeeded",
                    "result_ref": ref,
                    "error": None,
                    "attempts": attempt,
                    "job_status": st["job_status"],
                },
            )
            return out
        if status not in ("retry_scheduled", "failed") or st.get("outcome") != "failed":
            return out
        will_retry = status == "retry_scheduled"
        err = {
            "code": st["last_error_code"],
            "class": st["last_error_class"],
            "message": st["last_error_message"] or st.get("attempt_error_message") or "",
            "retryable": will_retry,
        }
        nxt = st["next_attempt_at"]
        add(
            t.failed,
            {
                **contract.envelope(contract.TYPE_ATTEMPT_FAILED, jid, sid, attempt, rid),
                "error": err,
                "will_retry": will_retry,
                "next_attempt_at": contract.rfc3339(nxt) if (will_retry and nxt) else None,
                "http_status": st.get("http_status"),
            },
        )
        if will_retry:
            retry = {k: v for k, v in doc.items() if k not in ("not_before", "previous_error")}
            retry.update(contract.envelope(contract.TYPE_JOB, jid, sid, attempt + 1, rid))
            retry["not_before"] = contract.rfc3339(nxt)
            retry["previous_error"] = {"code": err["code"], "class": err["class"]}
            add(t.retry_for(msg.topic), retry)
            return out
        add(
            t.processed,
            {
                **contract.envelope(contract.TYPE_SOURCE_PROCESSED, jid, sid, attempt, rid),
                "final_status": "failed",
                "result_ref": None,
                "error": err,
                "attempts": attempt,
                "job_status": st["job_status"],
            },
        )
        # Retries exhausted → DLQ. Permanent failures are normal outcomes, and so is every failure of a
        # website report's page: the report shows it, and there is nothing to replay.
        if err["class"] == TRANSIENT and not contract.is_site_report(doc):
            out.append(self._dlq(msg, "retries_exhausted", TRANSIENT, attempt, err["code"], jid, sid))
        return out
