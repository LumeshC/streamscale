"""Worker main loop: poll → handle → commit, with delayed-retry pause/seek and
infrastructure back-off (offsets are never committed on infra errors)."""

from __future__ import annotations

import signal
import threading
import time
from typing import Any

import redis

from . import WORKER_VERSION, metrics, tracing
from .config import Config
from .db import DB
from .errors import InfraError, init_catalog
from .fetch import Fetcher, FetchLimits
from .health import serve
from .kafka_io import OutboundProducer, make_consumer
from .log import setup
from .loop import ConsumerLoop
from .robots import Cache, MemoryCache, RedisCache, Robots
from .storage import S3Store
from .worker import Worker


def main() -> None:
    log = setup("extraction-worker")
    metrics.install(metrics.Metrics())  # Phase 11: /metrics on the health listener
    tracing.setup("extraction-worker")  # Phase 11.3: exported only with OTEL_ENABLED=true
    cfg = Config.from_env()
    init_catalog(cfg.contract_dir)
    if not cfg.respect_robots:
        log.warning("EXTRACTION_RESPECT_ROBOTS=false: robots.txt is NOT being honored")

    db = DB(cfg.database_url)
    store = S3Store(cfg.s3_endpoint, cfg.s3_region, cfg.s3_bucket, cfg.s3_access_key, cfg.s3_secret_key)
    producer = OutboundProducer(cfg.kafka_brokers)
    fetcher = Fetcher(
        cfg.egress_proxy_url,
        cfg.user_agent,
        FetchLimits(
            total_timeout_s=cfg.fetch_timeout_s,
            connect_timeout_s=cfg.connect_timeout_s,
            read_timeout_s=cfg.read_timeout_s,
            max_redirects=cfg.max_redirects,
            max_bytes=cfg.max_response_bytes,
            allowed_ports=cfg.allowed_ports,
            max_url_length=cfg.max_url_length,
        ),
    )
    cache: Cache = MemoryCache()
    if cfg.redis_enabled:
        client = redis.Redis.from_url(
            cfg.redis_url, socket_timeout=0.3, socket_connect_timeout=0.5, **cfg.redis_options()
        )
        cache = RedisCache(client, MemoryCache())
    worker = Worker(cfg, db, store, producer, fetcher, Robots(fetcher, cache, cfg.respect_robots))

    state: dict[str, Any] = {"infra_ok": True, "last_infra_error": "", "assigned": False}

    # Readiness runs on the health server's threads, so it gets its own connection: psycopg
    # connections are not shared between threads, and sharing the worker's connection made
    # both hang (OutOfOrderTransactionNesting) once Kubernetes probed every few seconds.
    health_db = DB(cfg.database_url)
    health_lock = threading.Lock()

    def ready() -> tuple[bool, dict[str, str]]:
        checks = {"kafka_assignment": "ok" if state["assigned"] else "waiting"}
        try:
            with health_lock:
                health_db.ping()
            checks["postgres"] = "ok"
        except InfraError as exc:
            checks["postgres"] = f"error: {exc}"
            return False, checks
        if not state["infra_ok"]:
            checks["dependencies"] = f"degraded: {state['last_infra_error']}"
            return False, checks
        return True, checks

    # Liveness: the loop passes at least once per message, and one message never outlasts its
    # lease; a loop silent for two leases is stuck, and Kubernetes restarts the pod.
    state["last_loop"] = time.monotonic()
    stall_s = 2 * cfg.lease_s

    def alive() -> tuple[bool, str]:
        silent = time.monotonic() - state["last_loop"]
        return (silent < stall_s, f"work loop silent for {silent:.0f} s")

    serve(cfg.health_addr, ready, alive)

    stop = {"flag": False}

    def on_signal(*_: object) -> None:
        stop["flag"] = True

    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)

    consumer = make_consumer(cfg.kafka_brokers, cfg.consumer_group)
    loop = ConsumerLoop(consumer, worker)

    def on_assign(c: Any, parts: list[Any]) -> None:
        loop.on_assign(c, parts)
        state["assigned"] = True
        log.info("partitions assigned", extra={"partitions": [f"{p.topic}:{p.partition}" for p in parts]})

    consumer.subscribe(cfg.consume_topics, on_assign=on_assign, on_revoke=loop.on_revoke)
    log.info(
        "extraction worker started",
        extra={
            "version": WORKER_VERSION,
            "worker_id": cfg.worker_id,
            "group": cfg.consumer_group,
            "workloads": list(cfg.workloads),
            "proxy": cfg.egress_proxy_url,
        },
    )
    try:
        while not stop["flag"]:
            loop.poll_once(1.0)
            state["last_loop"] = time.monotonic()
            state["infra_ok"], state["last_infra_error"] = loop.infra_ok, loop.last_infra_error
    finally:
        log.info("shutting down")
        consumer.close()
        producer.close()
        db.close()
        health_db.close()


if __name__ == "__main__":
    main()
