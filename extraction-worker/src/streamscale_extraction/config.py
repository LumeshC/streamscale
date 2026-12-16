"""Worker configuration from environment variables (defaults match docs/spec K2)."""

from __future__ import annotations

import os
import socket
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .kafka_security import tls_enabled


def _int(name: str, default: int) -> int:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError as exc:
        raise ValueError(f"{name} must be an integer") from exc


def _str(name: str, default: str) -> str:
    raw = os.environ.get(name, "").strip()
    return raw or default


def _bool(name: str, default: bool) -> bool:
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in {"1", "true", "yes", "on"}


def _csv(name: str, default: str) -> list[str]:
    return [p.strip() for p in _str(name, default).split(",") if p.strip()]


def _redis_url() -> str:
    scheme = "rediss" if tls_enabled("REDIS_TLS") else "redis"
    return f"{scheme}://{_str('REDIS_ADDR', 'localhost:6379')}/{_int('REDIS_DB', 0)}"


def _default_contract_dir() -> str:
    # In the image the schemas are copied to /app/contract; in the repo they
    # live under pkg/extraction/contract/schemas/v1.
    here = Path(__file__).resolve()
    for parent in here.parents:
        cand = parent / "pkg" / "extraction" / "contract" / "schemas" / "v1"
        if cand.is_dir():
            return str(cand)
    return "/app/contract"


@dataclass(frozen=True)
class Topics:
    jobs: str = "extraction.jobs"
    retry: str = "extraction.retry"
    documents: str = "extraction.documents"
    documents_retry: str = "extraction.documents.retry"
    completed: str = "extraction.completed"
    failed: str = "extraction.failed"
    processed: str = "extraction.processed"
    dlq: str = "extraction.dlq"

    def retry_for(self, topic: str) -> str:
        """Retries stay with the kind of worker (web or document) that had the message."""
        return self.documents_retry if topic in (self.documents, self.documents_retry) else self.retry


@dataclass(frozen=True)
class Config:
    kafka_brokers: str = "localhost:9092"
    consumer_group: str = "streamscale-extraction-worker"
    topics: Topics = field(default_factory=Topics)
    # Phase 12.1: which work this worker takes: "web", "documents" or both.
    workloads: tuple[str, ...] = ("web", "documents")
    database_url: str = "postgresql://streamscale:streamscale@localhost:5432/streamscale"
    s3_endpoint: str = "http://localhost:7070"
    s3_region: str = "us-east-1"
    s3_bucket: str = "streamscale-extraction"
    s3_access_key: str = ""
    s3_secret_key: str = ""
    redis_enabled: bool = True
    redis_url: str = "redis://localhost:6379/0"
    redis_username: str = ""
    redis_password: str = field(default="", repr=False)
    redis_ca_file: str = ""
    egress_proxy_url: str = "http://localhost:3128"
    renderer_url: str = "http://extraction-renderer:8085"
    render_timeout_ms: int = 30_000
    allowed_ports: tuple[int, ...] = (80, 443)
    max_url_length: int = 2048
    max_attempts: int = 3
    retry_base_s: int = 30
    retry_max_s: int = 600
    lease_s: int = 300
    fetch_timeout_s: int = 30
    connect_timeout_s: int = 5
    read_timeout_s: int = 15
    max_redirects: int = 5
    max_response_bytes: int = 26_214_400
    parse_timeout_s: int = 60
    parse_memory_mb: int = 1024
    sandbox: bool = True
    max_text_bytes: int = 10_485_760
    api_max_pages: int = 5
    ocr_enabled: bool = False
    respect_robots: bool = True
    bot_info_url: str = "https://github.com/LumeshC/streamscale"
    health_addr: str = ":8084"
    worker_id: str = field(default_factory=lambda: f"{socket.gethostname()}-{os.getpid()}")
    contract_dir: str = field(default_factory=_default_contract_dir)

    @property
    def consume_topics(self) -> list[str]:
        t = self.topics
        pairs = {"web": (t.jobs, t.retry), "documents": (t.documents, t.documents_retry)}
        return [topic for w in self.workloads for topic in pairs[w]]

    def redis_options(self) -> dict[str, Any]:
        """Login and CA for redis-py; values in REDIS_URL win."""
        o: dict[str, Any] = {}
        if self.redis_username:
            o["username"] = self.redis_username
        if self.redis_password:
            o["password"] = self.redis_password
        if self.redis_ca_file and self.redis_url.startswith("rediss://"):
            o["ssl_ca_certs"] = self.redis_ca_file
        return o

    @property
    def user_agent(self) -> str:
        return f"StreamScaleBot/1.0 (+{self.bot_info_url})"

    @staticmethod
    def from_env() -> Config:
        ports = tuple(int(p) for p in _csv("EXTRACTION_ALLOWED_PORTS", "80,443"))
        cfg = Config(
            kafka_brokers=_str("KAFKA_BROKERS", "localhost:9092"),
            consumer_group=_str("EXTRACTION_CONSUMER_GROUP", "streamscale-extraction-worker"),
            topics=Topics(
                jobs=_str("EXTRACTION_TOPIC_JOBS", "extraction.jobs"),
                retry=_str("EXTRACTION_TOPIC_RETRY", "extraction.retry"),
                documents=_str("EXTRACTION_TOPIC_DOCUMENTS", "extraction.documents"),
                documents_retry=_str("EXTRACTION_TOPIC_DOCUMENTS_RETRY", "extraction.documents.retry"),
                completed=_str("EXTRACTION_TOPIC_COMPLETED", "extraction.completed"),
                failed=_str("EXTRACTION_TOPIC_FAILED", "extraction.failed"),
                processed=_str("EXTRACTION_TOPIC_PROCESSED", "extraction.processed"),
                dlq=_str("EXTRACTION_TOPIC_DLQ", "extraction.dlq"),
            ),
            workloads=tuple(_csv("EXTRACTION_WORKLOADS", "web,documents")),
            database_url=_str("DATABASE_URL", Config.database_url),
            s3_endpoint=_str("S3_ENDPOINT", Config.s3_endpoint),
            s3_region=_str("S3_REGION", "us-east-1"),
            s3_bucket=_str("S3_BUCKET", "streamscale-extraction"),
            s3_access_key=_str("S3_ACCESS_KEY_ID", ""),
            s3_secret_key=_str("S3_SECRET_ACCESS_KEY", ""),
            redis_enabled=_bool("REDIS_ENABLED", True),
            redis_url=_str("REDIS_URL", _redis_url()),
            redis_username=_str("REDIS_USERNAME", ""),
            redis_password=os.environ.get("REDIS_PASSWORD", ""),
            redis_ca_file=_str("REDIS_TLS_CA_FILE", ""),
            egress_proxy_url=_str("EGRESS_PROXY_URL", "http://localhost:3128"),
            renderer_url=_str("RENDERER_URL", "http://extraction-renderer:8085"),
            render_timeout_ms=_int("RENDER_TIMEOUT_MS", 30_000),
            allowed_ports=ports,
            max_url_length=_int("EXTRACTION_MAX_URL_LENGTH", 2048),
            max_attempts=_int("EXTRACTION_MAX_ATTEMPTS", 3),
            retry_base_s=_int("EXTRACTION_RETRY_BASE_S", 30),
            retry_max_s=_int("EXTRACTION_RETRY_MAX_S", 600),
            lease_s=_int("EXTRACTION_LEASE_S", 300),
            fetch_timeout_s=_int("EXTRACTION_FETCH_TIMEOUT_S", 30),
            max_redirects=_int("EXTRACTION_MAX_REDIRECTS", 5),
            max_response_bytes=_int("EXTRACTION_MAX_RESPONSE_BYTES", 26_214_400),
            parse_timeout_s=_int("EXTRACTION_PARSE_TIMEOUT_S", 60),
            parse_memory_mb=_int("EXTRACTION_PARSE_MEMORY_MB", 1024),
            sandbox=_bool("EXTRACTION_SANDBOX", True),
            api_max_pages=_int("EXTRACTION_API_MAX_PAGES", 5),
            ocr_enabled=_bool("EXTRACTION_OCR_ENABLED", False),
            respect_robots=_bool("EXTRACTION_RESPECT_ROBOTS", True),
            bot_info_url=_str("EXTRACTION_BOT_INFO_URL", "https://github.com/LumeshC/streamscale"),
            health_addr=_str("WORKER_HEALTH_ADDR", ":8084"),
            contract_dir=_str("EXTRACTION_CONTRACT_DIR", _default_contract_dir()),
        )
        cfg.validate()
        return cfg

    def validate(self) -> None:
        if not self.workloads or set(self.workloads) - {"web", "documents"}:
            raise ValueError("EXTRACTION_WORKLOADS must be web, documents or both")
        if not 1 <= self.max_attempts <= 10:
            raise ValueError("EXTRACTION_MAX_ATTEMPTS must be 1..10")
        if self.retry_base_s <= 0 or self.retry_max_s < self.retry_base_s:
            raise ValueError("EXTRACTION_RETRY_BASE_S/MAX_S invalid")
        if self.max_response_bytes <= 0 or self.fetch_timeout_s <= 0 or self.lease_s <= self.fetch_timeout_s:
            raise ValueError("fetch limits invalid (lease must exceed fetch timeout)")
        if self.parse_timeout_s <= 0 or self.parse_memory_mb < 128:
            raise ValueError("EXTRACTION_PARSE_TIMEOUT_S must be > 0 and EXTRACTION_PARSE_MEMORY_MB >= 128")
        if not self.allowed_ports or any(not 1 <= p <= 65535 for p in self.allowed_ports):
            raise ValueError("EXTRACTION_ALLOWED_PORTS invalid")
