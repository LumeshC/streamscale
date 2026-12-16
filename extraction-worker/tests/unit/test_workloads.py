from __future__ import annotations

import pytest

from streamscale_extraction.config import Config, Topics


def test_workloads_select_topics(monkeypatch: pytest.MonkeyPatch) -> None:
    web, docs = ["extraction.jobs", "extraction.retry"], ["extraction.documents", "extraction.documents.retry"]
    monkeypatch.delenv("EXTRACTION_WORKLOADS", raising=False)
    assert Config.from_env().consume_topics == web + docs
    monkeypatch.setenv("EXTRACTION_WORKLOADS", "documents")
    assert Config.from_env().consume_topics == docs
    monkeypatch.setenv("EXTRACTION_WORKLOADS", "browser")
    with pytest.raises(ValueError, match="EXTRACTION_WORKLOADS"):
        Config.from_env()


def test_retries_stay_with_their_workers() -> None:
    t = Topics()
    assert t.retry_for("extraction.jobs") == t.retry_for("extraction.retry") == "extraction.retry"
    assert t.retry_for("extraction.documents") == "extraction.documents.retry"
    assert t.retry_for("extraction.documents.retry") == "extraction.documents.retry"


def test_redis_login_and_tls(monkeypatch: pytest.MonkeyPatch) -> None:
    for k, v in {
        "REDIS_ADDR": "r:6380",
        "REDIS_TLS": "true",
        "REDIS_TLS_CA_FILE": "/ca",
        "REDIS_PASSWORD": "s3cret-value",
    }.items():
        monkeypatch.setenv(k, v)
    monkeypatch.delenv("REDIS_URL", raising=False)
    c = Config.from_env()
    assert c.redis_url == "rediss://r:6380/0"
    assert c.redis_options() == {"password": "s3cret-value", "ssl_ca_certs": "/ca"}
    assert "s3cret-value" not in repr(c)
