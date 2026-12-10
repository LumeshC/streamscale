"""Error model. AIError is a classified failure of one AI run; InfraError is the
worker's own dependency (PostgreSQL, Kafka) failing, which is never charged to a run."""

from __future__ import annotations

from dataclasses import dataclass, field

PERMANENT = "permanent"
TRANSIENT = "transient"

# code -> class. Transient codes are retried with backoff up to max_attempts.
CODES: dict[str, str] = {
    "provider_unavailable": TRANSIENT,  # connection refused / DNS / reset
    "provider_timeout": TRANSIENT,
    "provider_rate_limited": TRANSIENT,  # 429, or 503 from a busy server
    "provider_error": TRANSIENT,  # other 5xx
    "provider_rejected": PERMANENT,  # other 4xx (bad request)
    "model_not_found": PERMANENT,  # the configured model is not installed
    "invalid_model_output": PERMANENT,  # still invalid after one repair request
    "output_truncated": PERMANENT,  # the model hit its output-token limit twice
    "usage_limit": PERMANENT,  # AI_DAILY_TOKEN_LIMIT reached; request again later
    "invalid_schema": PERMANENT,  # the user schema is outside the supported subset
    "embedding_dimension": PERMANENT,  # the embedding model's vectors do not fit the column
    "worker_lost": TRANSIENT,  # lease expired (worker crashed or hung)
    "internal": PERMANENT,
}


@dataclass
class Usage:
    calls: int = 0
    input_tokens: int = 0
    output_tokens: int = 0

    def add(self, other: Usage) -> None:
        self.calls += other.calls
        self.input_tokens += other.input_tokens
        self.output_tokens += other.output_tokens


@dataclass
class AIError(Exception):
    code: str
    message: str
    usage: Usage = field(default_factory=Usage)  # tokens spent before failing

    def __post_init__(self) -> None:
        super().__init__(f"{self.code}: {self.message}")

    @property
    def error_class(self) -> str:
        return CODES.get(self.code, PERMANENT)

    @property
    def retryable(self) -> bool:
        return self.error_class == TRANSIENT


class InfraError(Exception):
    def __init__(self, dependency: str, cause: BaseException) -> None:
        super().__init__(f"{dependency}: {type(cause).__name__}")
        self.dependency = dependency
        self.cause = cause


class LeaseLost(Exception):
    """The run was reclaimed by another worker (lease expired); drop our outcome."""
