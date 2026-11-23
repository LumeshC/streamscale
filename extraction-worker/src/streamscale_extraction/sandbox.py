"""Parser isolation (spec J5). Connector work runs in a child process with
RLIMIT_AS (memory) and RLIMIT_CPU, plus a wall-clock timeout after which the
child is terminated and then killed. A hanging or memory-hungry parser on a
hostile file costs one child process, never the worker.

Uses the "forkserver" start method: the server process pre-imports the
connector modules once, so each sandboxed call is a cheap fork of a clean,
single-threaded process (no inherited Kafka/DB client threads)."""

from __future__ import annotations

import multiprocessing as mp
import resource
import traceback
from collections.abc import Callable
from dataclasses import dataclass
from multiprocessing.connection import Connection
from typing import Any

from .errors import ExtractionError

_CTX: Any = None


def _context() -> Any:
    global _CTX
    if _CTX is None:
        ctx = mp.get_context("forkserver")
        ctx.set_forkserver_preload(["streamscale_extraction.connectors", "trafilatura"])
        _CTX = ctx
    return _CTX


@dataclass(frozen=True)
class SandboxLimits:
    timeout_s: float = 60.0
    memory_mb: int = 1024


def _child(conn: Connection, fn: Callable[..., Any], args: tuple[Any, ...], limits: SandboxLimits) -> None:
    try:
        mem = limits.memory_mb * 1024 * 1024
        resource.setrlimit(resource.RLIMIT_AS, (mem, mem))
        cpu = int(limits.timeout_s) + 5
        resource.setrlimit(resource.RLIMIT_CPU, (cpu, cpu + 1))
        result = fn(*args)
        conn.send(("ok", result))
    except ExtractionError as exc:
        conn.send(("extraction_error", (exc.code, exc.message, exc.http_status, exc.retry_after_s)))
    except MemoryError:
        conn.send(("resource", "parser exceeded the memory limit"))
    except Exception as exc:  # noqa: BLE001 - report the crash class to the parent, never the payload
        conn.send(("crash", f"{type(exc).__name__}: {traceback.format_exception_only(exc)[-1].strip()[:200]}"))
    finally:
        conn.close()


def run(fn: Callable[..., Any], args: tuple[Any, ...], limits: SandboxLimits) -> Any:
    """Run fn(*args) in a sandboxed child. fn and args must be picklable
    (module-level function, plain data). Raises ExtractionError on failure."""
    ctx = _context()
    parent, child = ctx.Pipe(duplex=False)
    proc = ctx.Process(target=_child, args=(child, fn, args, limits), daemon=True)
    proc.start()
    child.close()
    try:
        if not parent.poll(limits.timeout_s):
            raise ExtractionError("parse_timeout", f"parser exceeded {limits.timeout_s:.0f}s and was killed")
        try:
            kind, payload = parent.recv()
        except (EOFError, OSError) as exc:
            proc.join(2)
            raise ExtractionError(
                "parse_resource_limit", f"parser process died (exit code {proc.exitcode}); likely a resource limit"
            ) from exc
    finally:
        parent.close()
        if proc.is_alive():
            proc.terminate()
            proc.join(2)
            if proc.is_alive():
                proc.kill()
        proc.join(2)
    if kind == "ok":
        return payload
    if kind == "extraction_error":
        code, message, http_status, retry_after = payload
        raise ExtractionError(code, message, http_status, retry_after)
    if kind == "resource":
        raise ExtractionError("parse_resource_limit", payload)
    raise ExtractionError("connector_crash", f"connector raised {payload}")
