from __future__ import annotations

import pytest

from streamscale_intelligence.kafka_security import kafka_security

LOGIN = {"KAFKA_SASL_USERNAME": "u", "KAFKA_SASL_PASSWORD": "s3cret-value"}


@pytest.fixture(autouse=True)
def clean(monkeypatch: pytest.MonkeyPatch) -> None:
    for k in ("KAFKA_TLS", "KAFKA_TLS_CA_FILE", "KAFKA_SASL_MECHANISM", *LOGIN):
        monkeypatch.delenv(k, raising=False)


@pytest.mark.parametrize(
    ("env", "want"),
    [
        ({}, {}),
        ({"KAFKA_TLS": "false"}, {}),
        ({"KAFKA_TLS": "true", "KAFKA_TLS_CA_FILE": "/ca"}, {"security.protocol": "SSL", "ssl.ca.location": "/ca"}),
        (
            {"KAFKA_TLS": "true", "KAFKA_SASL_MECHANISM": "scram-sha-512", **LOGIN},
            {
                "security.protocol": "SASL_SSL",
                "sasl.mechanism": "SCRAM-SHA-512",
                "sasl.username": "u",
                "sasl.password": "s3cret-value",
            },
        ),
    ],
)
def test_settings(monkeypatch: pytest.MonkeyPatch, env: dict[str, str], want: dict[str, str]) -> None:
    for k, v in env.items():
        monkeypatch.setenv(k, v)
    assert kafka_security() == want


@pytest.mark.parametrize(
    "env",
    [
        {"KAFKA_TLS": "yes"},
        {"KAFKA_TLS_CA_FILE": "/ca"},
        {"KAFKA_SASL_MECHANISM": "PLAIN", **LOGIN},
        {"KAFKA_SASL_MECHANISM": "X", **LOGIN},
        {"KAFKA_SASL_MECHANISM": "SCRAM-SHA-256"},
        LOGIN,
    ],
)
def test_wrong_settings_stop_the_worker(monkeypatch: pytest.MonkeyPatch, env: dict[str, str]) -> None:
    for k, v in env.items():
        monkeypatch.setenv(k, v)
    with pytest.raises(ValueError) as e:
        kafka_security()
    assert "s3cret-value" not in str(e.value)
