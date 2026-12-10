"""Kafka consumer/producer wrappers (confluent-kafka / librdkafka)."""

from __future__ import annotations

import logging
from typing import Any

from confluent_kafka import Consumer, KafkaException, Producer, TopicPartition

from . import metrics, tracing
from .errors import InfraError
from .kafka_security import kafka_security

log = logging.getLogger("extraction-worker.kafka")
_rdkafka_log = logging.getLogger("extraction-worker.librdkafka")


def make_consumer(brokers: str, group: str) -> Consumer:
    return Consumer(
        {
            "bootstrap.servers": brokers,
            **kafka_security(),
            "group.id": group,
            "enable.auto.commit": False,
            "auto.offset.reset": "earliest",
            # One message can take fetch (30 s) + parse (60 s) + render; stay in the group.
            "max.poll.interval.ms": 600_000,
            "session.timeout.ms": 45_000,
            "client.id": "extraction-worker",
            "logger": _rdkafka_log,  # JSON logs instead of librdkafka's raw stderr lines
        }
    )


class OutboundProducer:
    """acks=all, idempotent producer; send() blocks until every message is acknowledged."""

    def __init__(self, brokers: str) -> None:
        self._p = Producer(
            {
                "bootstrap.servers": brokers,
                **kafka_security(),
                "enable.idempotence": True,
                "acks": "all",
                "linger.ms": 5,
                "message.timeout.ms": 15_000,
                "client.id": "extraction-worker",
                "logger": _rdkafka_log,
            }
        )

    def send(self, messages: list[tuple[str, str, bytes, dict[str, str]]]) -> None:
        errors: list[str] = []

        def cb(err: Any, _msg: Any) -> None:
            if err is not None:
                errors.append(str(err))

        try:
            for topic, key, value, headers in messages:
                hdrs = tracing.inject(dict(headers))  # Phase 11.3: outcome events stay in the trace
                self._p.produce(
                    topic,
                    key=key.encode(),
                    value=value,
                    headers=[(k, v.encode()) for k, v in hdrs.items()],
                    on_delivery=cb,
                )
            remaining = self._p.flush(20)
        except (KafkaException, BufferError) as exc:
            _count(messages, ok=False)
            raise InfraError("kafka", exc) from exc
        if remaining or errors:
            _count(messages, ok=False)
            raise InfraError("kafka", RuntimeError(f"{remaining} undelivered, errors={errors[:3]}"))
        _count(messages, ok=True)

    def close(self) -> None:
        self._p.flush(10)


def _count(messages: list[tuple[str, str, bytes, dict[str, str]]], ok: bool) -> None:
    m = metrics.active()
    if m is None:
        return
    for topic, *_ in messages:
        t = metrics.bounded(topic, metrics.TOPICS)
        (m.produced if ok else m.produce_errors).labels(t).inc()


def tp(topic: str, partition: int, offset: int | None = None) -> TopicPartition:
    if offset is None:
        return TopicPartition(topic, partition)
    return TopicPartition(topic, partition, offset)
