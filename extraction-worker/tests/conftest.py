from __future__ import annotations

import gzip
import json
import logging
import uuid
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import httpx
import pytest
from prometheus_client import CollectorRegistry

from streamscale_extraction.config import Config, _default_contract_dir
from streamscale_extraction.db import AttemptFields, ClaimResult, ResultFields
from streamscale_extraction.errors import LeaseLost, init_catalog
from streamscale_extraction.fetch import Fetcher, FetchLimits
from streamscale_extraction.metrics import Metrics, install
from streamscale_extraction.robots import MemoryCache, Robots
from streamscale_extraction.storage import MemoryStore
from streamscale_extraction.worker import Worker

REPO = Path(__file__).resolve().parents[2]
FIXTURES = REPO / "testdata" / "extraction"
CONTRACT_DIR = _default_contract_dir()
init_catalog(CONTRACT_DIR)


def fixture_bytes(name: str) -> bytes:
    return (FIXTURES / name).read_bytes()


@pytest.fixture
def contract_dir() -> str:
    return CONTRACT_DIR


def gzip_bomb(decoded_size: int) -> bytes:
    return gzip.compress(b"\0" * decoded_size, compresslevel=9)


class Site:
    """Routing table for httpx.MockTransport (stands in for origin + egress proxy)."""

    def __init__(self) -> None:
        self.routes: dict[str, Any] = {}
        self.hits: list[str] = []

    def add(self, url: str, body: bytes | str = b"", status: int = 200, headers: dict[str, str] | None = None) -> None:
        self.routes[url] = (status, body.encode() if isinstance(body, str) else body, headers or {})

    def handler(self, request: httpx.Request) -> httpx.Response:
        url = str(request.url)
        self.hits.append(url)
        route = self.routes.get(url)
        if route is None:
            if url.endswith("/robots.txt"):
                return httpx.Response(404)
            return httpx.Response(404, content=b"not found")
        if callable(route):
            resp: httpx.Response = route(request)
            return resp
        status, body, headers = route
        return httpx.Response(status, content=body, headers=headers)

    def fetcher(self, **limits: Any) -> Fetcher:
        return Fetcher(
            "http://proxy.invalid:3128",
            "StreamScaleBot/1.0 (+test)",
            FetchLimits(**limits),
            transport=httpx.MockTransport(self.handler),
        )


@pytest.fixture
def site() -> Site:
    return Site()


class FakeDB:
    """In-memory model of the extraction_sources/attempts/results state machine
    (same transitions as db.py's SQL)."""

    def __init__(self) -> None:
        self.sources: dict[str, dict[str, Any]] = {}
        self.attempts: dict[tuple[str, int], AttemptFields] = {}
        self.results: dict[str, tuple[int, ResultFields]] = {}
        self.fail_persist: BaseException | None = None
        self.followers: dict[str, list[dict[str, Any]]] = {}  # leader source -> completed followers
        self.objects: dict[str, str] = {}  # content-addressed object key -> state
        self.latest_versions: dict[str, dict[str, Any]] = {}  # source -> latest version's objects

    def add_source(self, source_id: str, max_attempts: int = 3, status: str = "queued", attempts: int = 0) -> None:
        self.sources[source_id] = {
            "status": status,
            "attempts": attempts,
            "max_attempts": max_attempts,
            "lease_owner": None,
            "next_attempt_at": None,
            "last_error_code": None,
            "last_error_class": None,
            "last_error_message": None,
            "final_url": None,
        }

    def claim(self, source_id: str, attempt: int, worker_id: str, lease_s: int) -> ClaimResult:
        s = self.sources.get(source_id)
        if s is None:
            return ClaimResult(False)
        own = s["status"] == "running" and s["lease_owner"] == worker_id and s["attempts"] == attempt
        fresh = s["attempts"] == attempt - 1 and s["status"] in ("pending_dispatch", "queued", "retry_scheduled")
        if own or fresh:
            if fresh:
                s["attempts"] += 1
            s["status"], s["lease_owner"] = "running", worker_id
            return ClaimResult(True)
        return ClaimResult(False, s["status"], s["attempts"])

    def _guard(self, source_id: str, worker_id: str, attempt: int) -> dict[str, Any]:
        if self.fail_persist is not None:
            raise self.fail_persist
        s = self.sources[source_id]
        if s["lease_owner"] != worker_id or s["attempts"] != attempt or s["status"] != "running":
            raise LeaseLost(source_id)
        return s

    def persist_success(self, source_id: str, attempt: int, worker_id: str, r: ResultFields, a: AttemptFields) -> str:
        s = self._guard(source_id, worker_id, attempt)
        s.update(status="succeeded", lease_owner=None, final_url=r.final_url, last_error_code=None)
        self.attempts.setdefault((source_id, attempt), a)
        self.results[source_id] = (attempt, r)
        return "succeeded"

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
        s = self._guard(source_id, worker_id, attempt)
        s.update(
            status="retry_scheduled" if retry_at else "failed",
            lease_owner=None,
            next_attempt_at=retry_at,
            last_error_code=a.error_code,
            last_error_class=a.error_class,
            last_error_message=a.error_message,
        )
        self.attempts.setdefault((source_id, attempt), a)
        return "running" if retry_at else "failed"

    def job_owner(self, job_id: str) -> str:
        return "user:test"

    def reserve_object(self, key: str, owner: str, sha256_hex: str, kind: str, size: int) -> bool:
        state = self.objects.get(key)
        if state == "deleting":
            from streamscale_extraction.errors import InfraError

            raise InfraError("objects", RuntimeError("being cleaned up"))
        if state is None:
            self.objects[key] = "pending"
            return True
        return state == "pending"

    def object_live(self, key: str) -> None:
        if self.objects.get(key) == "pending":
            self.objects[key] = "live"

    def touch_object(self, key: str) -> bool:
        return self.objects.get(key) == "live"

    def latest_version_objects(self, source_id: str) -> dict[str, Any] | None:
        return self.latest_versions.get(source_id)

    def completed_followers(self, leader_id: str) -> list[dict[str, Any]]:
        return list(self.followers.get(leader_id, []))

    def load_outcome(self, source_id: str, attempt: int) -> dict[str, Any] | None:
        s = self.sources[source_id]
        a = self.attempts.get((source_id, attempt))
        res = self.results.get(source_id)
        st: dict[str, Any] = {
            **s,
            "job_status": "succeeded" if s["status"] == "succeeded" else "failed",
            "outcome": a.outcome if a else None,
            "http_status": a.http_status if a else None,
            "attempt_error_message": a.error_message if a else None,
            "result_attempt": None,
        }
        if res is not None:
            ra, r = res
            st.update(
                result_attempt=ra,
                result_object_key=r.result_object_key,
                content_hash=r.content_hash,
                source_type=r.source_type,
                content_type=r.content_type,
                connector_name=r.connector_name,
                connector_version=r.connector_version,
                bytes_fetched=r.bytes_fetched,
                warning_count=len(r.warnings),
                final_url=r.final_url,
            )
        return st


class FakeProducer:
    def __init__(self) -> None:
        self.sent: list[tuple[str, str, bytes, dict[str, str]]] = []
        self.fail: BaseException | None = None

    def send(self, messages: list[tuple[str, str, bytes, dict[str, str]]]) -> None:
        if self.fail is not None:
            raise self.fail
        self.sent.extend(messages)

    def topics(self) -> list[str]:
        return [m[0] for m in self.sent]

    def docs(self, topic: str) -> list[dict[str, Any]]:
        return [json.loads(m[2]) for m in self.sent if m[0] == topic]


def job_message(
    url: str,
    *,
    attempt: int = 1,
    max_attempts: int = 3,
    source_id: str | None = None,
    profile: str = "auto",
    not_before: str | None = None,
    api_key_id: str = "k1",
) -> dict[str, Any]:
    sid = source_id or str(uuid.uuid4())
    from streamscale_extraction.contract import envelope

    doc = {
        **envelope("extraction.job", str(uuid.UUID(int=7)), sid, attempt, "req-1"),
        "url": url,
        "normalized_url": url,
        "profile": profile,
        "render_mode": "auto",
        "options": {"ocr": False},
        "max_attempts": max_attempts,
        "submitted_at": datetime.now(UTC).isoformat().replace("+00:00", "Z"),
        "api_key_id": api_key_id,
    }
    if not_before:
        doc["not_before"] = not_before
    return doc


class Harness:
    def __init__(self, site: Site, **cfg: Any) -> None:
        self.site = site
        self.db = FakeDB()
        self.store = MemoryStore()
        self.producer = FakeProducer()
        base = Config(worker_id="w1", retry_base_s=30, retry_max_s=600, contract_dir=CONTRACT_DIR)
        self.cfg = replace(base, **cfg)
        fetcher = site.fetcher(max_bytes=self.cfg.max_response_bytes)
        self.worker = Worker(
            self.cfg,
            self.db,
            self.store,
            self.producer,
            fetcher,
            Robots(fetcher, MemoryCache(), self.cfg.respect_robots),
        )


@pytest.fixture
def harness(site: Site) -> Harness:
    return Harness(site)


@pytest.fixture(autouse=True)
def _quiet_logs(caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.INFO)


@pytest.fixture(autouse=True)
def mx() -> Metrics:
    """A fresh metrics registry per test (Phase 11)."""
    return install(Metrics(CollectorRegistry()))
