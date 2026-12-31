"""Intelligence worker: one Kafka consumer thread turns triggers into queued runs; executor
threads claim and run them; a sweeper recovers runs whose lease expired."""

from __future__ import annotations

import signal
import threading
import time
from typing import Any

from confluent_kafka import KafkaError

from . import WORKER_VERSION, contract, metrics, tracing
from .config import Config
from .db import DB, Terminal
from .errors import AIError, InfraError
from .features.embeddings import EMBED_VERSION, MIN_SCORES
from .health import serve
from .kafka_io import OutboundProducer, make_consumer, tp
from .log import setup
from .providers import ollama
from .runner import RateLimiter, Runner
from .toolkit import build_toolkit
from .triggers import Incoming, TriggerHandler

SWEEP_EVERY_S = 30.0
IDLE_SLEEP_S = 1.0
INFRA_BACKOFF_S = 5.0


def main() -> None:
    log = setup("intelligence-worker")
    metrics.install(metrics.Metrics())  # Phase 11: /metrics on the health listener
    tracing.setup("intelligence-worker")  # Phase 11.3: exported only with OTEL_ENABLED=true
    cfg = Config.from_env()
    kit = build_toolkit(cfg)
    producer = OutboundProducer(cfg.kafka_brokers)
    stop = threading.Event()
    state: dict[str, Any] = {"assigned": False, "infra_ok": True, "last_error": ""}

    def publish(t: Terminal) -> None:
        # Events are for observers; the database is the source of truth, so a failed
        # publish is logged, never retried into a duplicate run.
        try:
            key, value, headers = contract.run_event(cfg.contract_dir, t)
            producer.send([(cfg.topic_events, key, value, headers)])
        except (InfraError, contract.SchemaError) as exc:
            log.warning("run event not published", extra={"run_id": t.run_id, "err": str(exc)})

    limiter = RateLimiter(cfg.provider_rps)

    def executor(n: int) -> None:
        db = DB(cfg.database_url)
        runner = Runner(
            db,
            kit,
            worker_id=f"{cfg.worker_id}-{n}",
            lease_s=cfg.lease_s,
            retry_base_s=cfg.retry_base_s,
            daily_token_limit=cfg.daily_token_limit,
            limiter=limiter,
            publish=publish,
        )
        next_sweep = 0.0
        guide_first = True
        while not stop.is_set():
            try:
                if n == 0 and time.monotonic() >= next_sweep:
                    for t in db.reclaim_expired():
                        publish(t)
                    db.reclaim_guide_expired()
                    next_sweep = time.monotonic() + SWEEP_EVERY_S
                # Turn about, so that guidance an owner waits for does not queue behind a batch of documents.
                first, second = (
                    (runner.run_guide_once, runner.run_once)
                    if guide_first
                    else (runner.run_once, runner.run_guide_once)
                )
                guide_first = not guide_first
                if not first() and not second():
                    stop.wait(IDLE_SLEEP_S)
                state["infra_ok"] = True
            except InfraError as exc:
                state["infra_ok"], state["last_error"] = False, str(exc)
                log.warning("executor dependency failed", extra={"dependency": exc.dependency, "err": str(exc)})
                stop.wait(INFRA_BACKOFF_S)
        db.close()

    threads = [
        threading.Thread(target=executor, args=(i,), name=f"executor-{i}", daemon=True) for i in range(cfg.concurrency)
    ]
    for t in threads:
        t.start()

    health_db = DB(cfg.database_url)

    def ready() -> tuple[bool, dict[str, str]]:
        checks = {"kafka_assignment": "ok" if state["assigned"] else "waiting", "provider": cfg.provider}
        if cfg.provider == "ollama":
            try:
                checks["ollama"] = "ok " + ollama.ping(cfg.ollama_url)
            except AIError as exc:  # informational: extraction and queued runs are unaffected
                checks["ollama"] = f"unavailable: {exc.code}"
        try:
            health_db.ping()
            checks["postgres"] = "ok"
        except InfraError as exc:
            checks["postgres"] = f"error: {exc}"
            return False, checks
        if not state["infra_ok"]:
            checks["dependencies"] = f"degraded: {state['last_error']}"
            return False, checks
        return True, checks

    def embed_query(text: str) -> dict[str, Any]:
        # Query embeddings are small and interactive: no queueing, but they share the rate
        # limiter with runs so searches cannot starve the model server.
        limiter.acquire()
        vec = kit.embeddings.embed_query(text)
        # Ollama names the same model with and without its default tag.
        cut = MIN_SCORES.get(kit.embed_model.removesuffix(":latest"))
        return {"model": kit.embed_model, "version": EMBED_VERSION, "dim": len(vec), "vector": vec, "min_score": cut}

    serve(cfg.health_addr, ready, embed_query)

    def on_signal(*_: object) -> None:
        stop.set()

    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)

    trigger_db = DB(cfg.database_url)
    handler = TriggerHandler(cfg, trigger_db, producer, kit.provider, kit.text_model, kit.embed_model)
    consumer = make_consumer(cfg.kafka_brokers, cfg.consumer_group)

    def on_assign(_c: Any, parts: list[Any]) -> None:
        state["assigned"] = True

    consumer.subscribe([cfg.topic_processed, cfg.topic_requests], on_assign=on_assign)
    log.info(
        "intelligence worker started",
        extra={
            "version": WORKER_VERSION,
            "provider": cfg.provider,
            "text_model": kit.text_model,
            "embed_model": kit.embed_model,
            "concurrency": cfg.concurrency,
            "worker_id": cfg.worker_id,
        },
    )
    try:
        while not stop.is_set():
            m = consumer.poll(1.0)
            if m is None:
                continue
            if m.error():
                if m.error().code() != KafkaError._PARTITION_EOF:
                    log.warning("kafka consumer error", extra={"err": str(m.error())})
                continue
            key = m.key()
            msg = Incoming(
                m.topic(),
                m.partition(),
                m.offset(),
                key.decode(errors="replace") if key else None,
                m.value() or b"",
                tracing.kafka_headers(m.headers()),
            )
            try:
                handler.handle(msg)
            except InfraError as exc:
                # Never commit: re-read the message after a back-off.
                state["infra_ok"], state["last_error"] = False, str(exc)
                log.warning("trigger dependency failed", extra={"dependency": exc.dependency, "err": str(exc)})
                consumer.seek(tp(msg.topic, msg.partition, msg.offset))
                stop.wait(INFRA_BACKOFF_S)
                continue
            consumer.commit(message=m, asynchronous=False)
    finally:
        stop.set()
        consumer.close()
        for t in threads:
            t.join(timeout=10)
        producer.close()
        trigger_db.close()
        health_db.close()


if __name__ == "__main__":
    main()
