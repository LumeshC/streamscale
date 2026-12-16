"""Consumer loop mechanics, separated from main() so commit/seek behavior is testable:
commit only after a fully handled message; on worker infrastructure errors never commit
(seek back and back off); delayed retries pause the partition until due."""

from __future__ import annotations

import logging
import time
from collections.abc import Callable
from datetime import UTC, datetime
from typing import Any, Protocol

from . import metrics, tracing
from .errors import InfraError
from .kafka_io import tp
from .worker import Delay, Incoming

log = logging.getLogger("extraction-worker")

INFRA_RETRIES = (0.5, 1.0, 2.0)
INFRA_BACKOFF_S = 10.0


class Handler(Protocol):
    def handle(self, msg: Incoming) -> None: ...


class ConsumerLoop:
    def __init__(
        self,
        consumer: Any,
        worker: Handler,
        *,
        sleep: Callable[[float], None] = time.sleep,
        now: Callable[[], datetime] = lambda: datetime.now(UTC),
    ) -> None:
        self.consumer = consumer
        self.worker = worker
        self.sleep = sleep
        self.now = now
        self.paused: dict[tuple[str, int], datetime] = {}
        self.infra_ok = True
        self.last_infra_error = ""

    def on_assign(self, _c: Any, parts: list[Any]) -> None:
        """librdkafka keeps a partition paused when a rebalance hands it back to the same consumer,
        but on_revoke already forgot it: resume every assigned partition. A message that is not
        due yet pauses its partition again when it is read (seen with KEDA scaling, 2026-12-11)."""
        if parts:
            self.consumer.resume([tp(p.topic, p.partition) for p in parts])

    def on_revoke(self, _c: Any, parts: list[Any]) -> None:
        for p in parts:
            self.paused.pop((p.topic, p.partition), None)

    def resume_due(self) -> None:
        now = self.now()
        due = [k for k, until in self.paused.items() if until <= now]
        if due:
            self.consumer.resume([tp(t, p) for t, p in due])
            for k in due:
                self.paused.pop(k, None)

    def poll_once(self, timeout: float = 1.0) -> None:
        self.resume_due()
        m = self.consumer.poll(timeout)
        if m is None:
            return
        if m.error():
            log.warning("kafka consumer error", extra={"err": str(m.error())})
            return
        self.process(m)

    def process(self, m: Any) -> None:
        key = m.key()
        msg = Incoming(
            m.topic(),
            m.partition(),
            m.offset(),
            key.decode(errors="replace") if key else None,
            m.value() or b"",
            tracing.kafka_headers(m.headers() if hasattr(m, "headers") else None),
        )
        err: InfraError | None = None
        mx = metrics.active()
        topic = metrics.bounded(msg.topic, metrics.TOPICS)
        if mx is not None:
            mx.busy.set(1)
        try:
            for i, wait in enumerate((0.0, *INFRA_RETRIES)):
                if wait:
                    self.sleep(wait)
                try:
                    self.worker.handle(msg)
                    err = None
                    break
                except Delay as d:
                    # Not due: rewind and pause this partition only; other partitions keep flowing.
                    self.consumer.pause([tp(msg.topic, msg.partition)])
                    self.consumer.seek(tp(msg.topic, msg.partition, msg.offset))
                    self.paused[(msg.topic, msg.partition)] = d.until
                    if mx is not None:
                        mx.messages.labels(topic, "delayed").inc()
                    return
                except InfraError as exc:
                    err = exc
                    log.warning(
                        "worker dependency failed",
                        extra={"dependency": exc.dependency, "try": i + 1, "err": str(exc)},
                    )
        finally:
            if mx is not None:
                mx.busy.set(0)
        if err is not None:
            if mx is not None:
                mx.messages.labels(topic, "infra_error").inc()
            # Never commit: the message is re-read after the back-off; no attempt is charged.
            self.infra_ok, self.last_infra_error = False, str(err)
            self.consumer.seek(tp(msg.topic, msg.partition, msg.offset))
            self.sleep(INFRA_BACKOFF_S)
            return
        if mx is not None:
            mx.messages.labels(topic, "processed").inc()
        self.infra_ok = True
        self.consumer.commit(message=m, asynchronous=False)
