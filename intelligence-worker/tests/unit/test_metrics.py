"""Phase 11: AI worker metrics (increments, label policy), /metrics on the health server."""

from __future__ import annotations

import json
import re
import urllib.error
import urllib.request

from prometheus_client import CollectorRegistry

from streamscale_intelligence import metrics
from streamscale_intelligence.errors import AIError
from streamscale_intelligence.health import serve
from streamscale_intelligence.metrics import Metrics

from .helpers import ScriptedModel
from .test_runner import Store, run, runner
from .test_triggers import Store as TriggerStore
from .test_triggers import handler, msg


def fresh() -> Metrics:
    return metrics.install(Metrics(CollectorRegistry()))


def val(m: Metrics, name: str, **labels: str) -> float:
    return m.registry.get_sample_value(name, labels) or 0.0


def test_run_outcomes_tokens_and_errors() -> None:
    m = fresh()
    r, _, _ = runner(Store(run()), ScriptedModel({"summary": "StreamScale processes events and stores results."}))
    r.run_once()
    assert val(m, "streamscale_ai_runs_total", feature="summary", status="succeeded") == 1
    assert val(m, "streamscale_ai_run_seconds_count", feature="summary") == 1
    assert (
        sum(
            val(m, "streamscale_ai_tokens_total", feature="summary", model=mod, kind=k)
            for mod in ("scripted-1", "other")
            for k in ("input", "output")
        )
        > 0
    )

    r, _, _ = runner(Store(run(attempts=1)), ScriptedModel(AIError("provider_unavailable", "down")))
    r.run_once()
    assert val(m, "streamscale_ai_runs_total", feature="summary", status="retry") == 1
    assert val(m, "streamscale_ai_errors_total", feature="summary", error_code="provider_unavailable") == 1

    r, _, _ = runner(Store(run(), job_status="deleting"), ScriptedModel())  # type: ignore[arg-type]
    r.run_once()
    assert val(m, "streamscale_ai_runs_total", feature="summary", status="skipped") == 1

    text = m.text().decode()
    for line in text.splitlines():
        if line.startswith("streamscale_"):
            for k, v in re.findall(r'(\w+)="([^"]*)"', line):
                assert k in {"feature", "status", "error_code", "model", "kind", "outcome", "reason", "le"}, line
                assert "://" not in v and len(v) <= 64, line


def test_dlq_counted() -> None:
    m = fresh()
    h, _ = handler(TriggerStore({"version": 1, "features": ["summary"]}))
    h.handle(msg(b"not json"))
    assert val(m, "streamscale_ai_dlq_total", reason="malformed_message") == 1


def test_health_serves_metrics_and_counts_query_embeddings() -> None:
    m = fresh()

    def embed(text: str) -> dict[str, object]:
        if text == "fail":
            raise AIError("provider_unavailable", "down")
        return {"vector": [0.1]}

    srv = serve("127.0.0.1:0", lambda: (True, {}), embed)
    base = f"http://127.0.0.1:{srv.server_address[1]}"
    try:
        for t in ("ok", "fail"):
            req = urllib.request.Request(base + "/internal/embed", data=json.dumps({"text": t}).encode(), method="POST")
            try:
                urllib.request.urlopen(req, timeout=5).read()
            except urllib.error.HTTPError:
                pass
        body = urllib.request.urlopen(base + "/metrics", timeout=5).read().decode()
    finally:
        srv.shutdown()
    assert 'streamscale_ai_query_embeddings_total{outcome="ok"} 1.0' in body
    assert 'streamscale_ai_query_embeddings_total{outcome="provider_unavailable"} 1.0' in body
    assert val(m, "streamscale_ai_query_embeddings_total", outcome="ok") == 1
