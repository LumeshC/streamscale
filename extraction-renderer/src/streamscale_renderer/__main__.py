"""Renderer entry point."""

from __future__ import annotations

import json
import logging
import sys
from datetime import UTC, datetime

from . import RENDERER_VERSION, tracing
from .browser import Pool
from .config import Config
from .measure import Measurer
from .metrics import Metrics
from .server import serve


class JSONFormatter(logging.Formatter):
    _reserved = set(logging.LogRecord("", 0, "", 0, "", (), None).__dict__) | {"message"}

    def format(self, record: logging.LogRecord) -> str:
        out = {
            "time": datetime.fromtimestamp(record.created, UTC).isoformat().replace("+00:00", "Z"),
            "level": record.levelname.replace("WARNING", "WARN"),
            "msg": record.getMessage(),
            "service": "extraction-renderer",
            **tracing.ids(),
        }
        out.update({k: v for k, v in record.__dict__.items() if k not in self._reserved})
        return json.dumps(out, default=str)


def main() -> None:
    h = logging.StreamHandler(sys.stdout)
    h.setFormatter(JSONFormatter())
    logging.basicConfig(level=logging.INFO, handlers=[h])
    log = logging.getLogger("extraction-renderer")
    cfg = Config.from_env()
    metrics = Metrics()  # Phase 11: /metrics on the internal port
    tracing.setup("extraction-renderer")  # Phase 11.3
    pool = Pool(cfg, metrics)
    pool.start()
    measurer = Measurer(cfg)
    measurer.start()
    srv = serve(pool, cfg, metrics, measurer)
    log.info(
        "renderer listening",
        extra={
            "addr": cfg.listen_addr,
            "version": RENDERER_VERSION,
            "concurrency": cfg.concurrency,
            "proxy": cfg.proxy_url,
        },
    )
    srv.serve_forever()


if __name__ == "__main__":
    main()
