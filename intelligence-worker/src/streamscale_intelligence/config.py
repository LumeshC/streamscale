"""Configuration from environment variables (defaults: docs/specs/phase-9-spec.md §6)."""

from __future__ import annotations

import os
import socket
from dataclasses import dataclass, field
from pathlib import Path


def _int(name: str, default: int) -> int:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError as exc:
        raise ValueError(f"{name} must be an integer") from exc


def _float(name: str, default: float) -> float:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError as exc:
        raise ValueError(f"{name} must be a number") from exc


def _str(name: str, default: str) -> str:
    return os.environ.get(name, "").strip() or default


def default_contract_dir() -> str:
    """Directory holding intelligence/ and extraction/ schema folders.

    In the image they are copied to /app/contract; in the repository they live
    under pkg/*/contract/schemas/v1, which this returns as a mapping root."""
    here = Path(__file__).resolve()
    for parent in here.parents:
        if (parent / "pkg" / "intelligence" / "contract" / "schemas" / "v1").is_dir():
            return str(parent / "pkg")
    return "/app/contract"


def schema_dir(contract_dir: str, which: str) -> Path:
    """`which` is "intelligence" or "extraction"."""
    root = Path(contract_dir)
    if (root / which / "contract" / "schemas" / "v1").is_dir():  # repository layout
        return root / which / "contract" / "schemas" / "v1"
    return root / which  # image layout


@dataclass(frozen=True)
class Config:
    kafka_brokers: str = "localhost:9092"
    consumer_group: str = "streamscale-intelligence"
    topic_processed: str = "extraction.processed"
    topic_requests: str = "intelligence.requests"
    topic_events: str = "intelligence.events"
    topic_dlq: str = "intelligence.dlq"
    database_url: str = "postgresql://streamscale:streamscale@localhost:5432/streamscale"
    health_addr: str = ":8086"
    contract_dir: str = field(default_factory=default_contract_dir)
    worker_id: str = field(default_factory=lambda: f"{socket.gethostname()}-{os.getpid()}")

    provider: str = "ollama"  # ollama | fake
    ollama_url: str = "http://host.docker.internal:11434"
    text_model: str = "llama3.2:3b"
    embed_model: str = "nomic-embed-text"
    embed_dim: int = 768
    max_input_tokens: int = 6000
    max_output_tokens: int = 1024
    request_timeout_s: float = 120.0
    max_attempts: int = 3
    retry_base_s: float = 10.0
    lease_s: int = 600
    provider_rps: float = 2.0
    concurrency: int = 1
    daily_token_limit: int = 2_000_000  # 0 = unlimited

    @classmethod
    def from_env(cls) -> Config:
        c = cls(
            kafka_brokers=_str("KAFKA_BROKERS", cls.kafka_brokers),
            consumer_group=_str("AI_CONSUMER_GROUP", cls.consumer_group),
            database_url=_str("DATABASE_URL", cls.database_url),
            health_addr=_str("AI_HEALTH_ADDR", cls.health_addr),
            contract_dir=_str("AI_CONTRACT_DIR", default_contract_dir()),
            provider=_str("AI_PROVIDER", cls.provider).lower(),
            ollama_url=_str("AI_OLLAMA_URL", cls.ollama_url).rstrip("/"),
            text_model=_str("AI_TEXT_MODEL", cls.text_model),
            embed_model=_str("AI_EMBED_MODEL", cls.embed_model),
            embed_dim=_int("AI_EMBED_DIM", cls.embed_dim),
            max_input_tokens=_int("AI_MAX_INPUT_TOKENS", cls.max_input_tokens),
            max_output_tokens=_int("AI_MAX_OUTPUT_TOKENS", cls.max_output_tokens),
            request_timeout_s=_float("AI_REQUEST_TIMEOUT_S", cls.request_timeout_s),
            max_attempts=_int("AI_MAX_ATTEMPTS", cls.max_attempts),
            retry_base_s=_float("AI_RETRY_BASE_S", cls.retry_base_s),
            lease_s=_int("AI_LEASE_S", cls.lease_s),
            provider_rps=_float("AI_PROVIDER_RPS", cls.provider_rps),
            concurrency=_int("AI_CONCURRENCY", cls.concurrency),
            daily_token_limit=_int("AI_DAILY_TOKEN_LIMIT", cls.daily_token_limit),
        )
        c.check()
        return c

    def check(self) -> None:
        if self.provider not in {"ollama", "fake"}:
            raise ValueError("AI_PROVIDER must be ollama or fake")
        if not 1 <= self.max_attempts <= 10:
            raise ValueError("AI_MAX_ATTEMPTS must be 1-10")
        if not 1 <= self.concurrency <= 16:
            raise ValueError("AI_CONCURRENCY must be 1-16")
        if self.max_input_tokens < 500 or self.max_output_tokens < 128:
            raise ValueError("AI_MAX_INPUT_TOKENS >= 500 and AI_MAX_OUTPUT_TOKENS >= 128")
        if self.lease_s <= self.request_timeout_s * 2:
            raise ValueError("AI_LEASE_S must exceed twice AI_REQUEST_TIMEOUT_S (a run can make a repair call)")
        if self.embed_dim != 768:
            raise ValueError("AI_EMBED_DIM must be 768 (the ai_chunks column width; another width needs a migration)")
