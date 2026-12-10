"""TLS and login for Kafka from the environment (Phase 12.1), the same variables as the Go
services (pkg/conn). Everything is off by default."""

from __future__ import annotations

import os

MECHANISMS = ("PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512")


def tls_enabled(name: str) -> bool:
    raw = os.environ.get(name, "").strip().lower()
    if raw not in ("", "true", "false"):
        raise ValueError(f"{name} must be true or false")
    if raw != "true" and os.environ.get(f"{name}_CA_FILE", ""):
        raise ValueError(f"{name}_CA_FILE needs {name}=true")
    return raw == "true"


def kafka_security() -> dict[str, str]:
    """librdkafka settings."""
    tls = tls_enabled("KAFKA_TLS")
    mech = os.environ.get("KAFKA_SASL_MECHANISM", "").strip().upper()
    user, password = os.environ.get("KAFKA_SASL_USERNAME", ""), os.environ.get("KAFKA_SASL_PASSWORD", "")
    if mech:
        if mech not in MECHANISMS:
            raise ValueError("KAFKA_SASL_MECHANISM must be " + ", ".join(MECHANISMS))
        if not user or not password:
            raise ValueError("KAFKA_SASL_MECHANISM needs KAFKA_SASL_USERNAME and KAFKA_SASL_PASSWORD")
        if mech == "PLAIN" and not tls:
            raise ValueError("KAFKA_SASL_MECHANISM=PLAIN needs KAFKA_TLS=true")
    elif user or password:
        raise ValueError("KAFKA_SASL_USERNAME/PASSWORD need KAFKA_SASL_MECHANISM")
    if not tls and not mech:
        return {}
    out = {"security.protocol": ("SASL_SSL" if tls else "SASL_PLAINTEXT") if mech else "SSL"}
    ca = os.environ.get("KAFKA_TLS_CA_FILE", "").strip()
    if ca:
        out["ssl.ca.location"] = ca
    if mech:
        out |= {"sasl.mechanism": mech, "sasl.username": user, "sasl.password": password}
    return out
