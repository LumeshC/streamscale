from __future__ import annotations

from datetime import UTC, datetime, timedelta
from typing import Any

from streamscale_extraction.errors import InfraError
from streamscale_extraction.loop import INFRA_RETRIES, ConsumerLoop
from streamscale_extraction.worker import Delay, Incoming

T0 = datetime(2026, 11, 22, 12, 0, tzinfo=UTC)


class Msg:
    def __init__(self, offset: int, partition: int = 1, topic: str = "extraction.jobs") -> None:
        self._o, self._p, self._t = offset, partition, topic

    def error(self) -> None:
        return None

    def key(self) -> bytes:
        return b"src"

    def value(self) -> bytes:
        return b"{}"

    def topic(self) -> str:
        return self._t

    def partition(self) -> int:
        return self._p

    def offset(self) -> int:
        return self._o


class FakeConsumer:
    def __init__(self, msgs: list[Msg]) -> None:
        self.msgs = msgs
        self.calls: list[tuple[str, Any]] = []

    def poll(self, _timeout: float) -> Msg | None:
        return self.msgs.pop(0) if self.msgs else None

    def commit(self, message: Msg, asynchronous: bool) -> None:
        assert asynchronous is False
        self.calls.append(("commit", message.offset()))

    def seek(self, tp: Any) -> None:
        self.calls.append(("seek", (tp.topic, tp.partition, tp.offset)))

    def pause(self, tps: list[Any]) -> None:
        self.calls.append(("pause", [(t.topic, t.partition) for t in tps]))

    def resume(self, tps: list[Any]) -> None:
        self.calls.append(("resume", [(t.topic, t.partition) for t in tps]))


class ScriptedWorker:
    def __init__(self, outcomes: list[BaseException | None]) -> None:
        self.outcomes = outcomes
        self.handled: list[int] = []

    def handle(self, msg: Incoming) -> None:
        self.handled.append(msg.offset)
        out = self.outcomes.pop(0) if self.outcomes else None
        if out is not None:
            raise out


def make(msgs: list[Msg], outcomes: list[BaseException | None]) -> tuple[ConsumerLoop, FakeConsumer, list[float]]:
    sleeps: list[float] = []
    c = FakeConsumer(msgs)
    loop = ConsumerLoop(c, ScriptedWorker(outcomes), sleep=sleeps.append, now=lambda: T0)
    return loop, c, sleeps


def test_commit_only_after_success() -> None:
    loop, c, _ = make([Msg(7)], [None])
    loop.poll_once()
    assert c.calls == [("commit", 7)] and loop.infra_ok


def test_transient_infra_error_retried_in_process_then_committed() -> None:
    err = InfraError("postgres", ConnectionError("x"))
    loop, c, sleeps = make([Msg(8)], [err, err, None])
    loop.poll_once()
    assert sleeps == [0.5, 1.0] and c.calls == [("commit", 8)]


def test_persistent_infra_error_never_commits_and_seeks_back() -> None:
    err = InfraError("s3", ConnectionError("down"))
    loop, c, sleeps = make([Msg(9, partition=2)], [err] * (len(INFRA_RETRIES) + 1))
    loop.poll_once()
    assert ("commit", 9) not in c.calls
    assert c.calls == [("seek", ("extraction.jobs", 2, 9))]
    assert sleeps == [*INFRA_RETRIES, 10.0] and not loop.infra_ok and "s3" in loop.last_infra_error


def test_delay_pauses_partition_and_resumes_when_due() -> None:
    until = T0 + timedelta(seconds=30)
    loop, c, _ = make([Msg(3, topic="extraction.retry")], [Delay(until)])
    loop.poll_once()
    assert c.calls == [("pause", [("extraction.retry", 1)]), ("seek", ("extraction.retry", 1, 3))]
    assert ("extraction.retry", 1) in loop.paused

    loop.now = lambda: T0 + timedelta(seconds=10)
    loop.poll_once()
    assert ("resume", [("extraction.retry", 1)]) not in c.calls
    loop.now = lambda: T0 + timedelta(seconds=31)
    loop.poll_once()
    assert ("resume", [("extraction.retry", 1)]) in c.calls and not loop.paused


def test_revoke_forgets_paused_partitions() -> None:
    loop, _, _ = make([], [])
    loop.paused[("extraction.retry", 4)] = T0

    class P:
        topic, partition = "extraction.retry", 4

    loop.on_revoke(None, [P()])
    assert loop.paused == {}


def test_assign_resumes_partitions_paused_before_a_rebalance() -> None:
    # librdkafka keeps the pause when the same partition comes back; the loop forgot it on revoke.
    loop, c, _ = make([], [])
    loop.paused[("extraction.retry", 4)] = T0 + timedelta(hours=1)

    class P:
        topic, partition = "extraction.retry", 4

    loop.on_revoke(None, [P()])
    loop.on_assign(None, [P()])
    assert ("resume", [("extraction.retry", 4)]) in c.calls
    loop.on_assign(None, [])
    assert c.calls.count(("resume", [("extraction.retry", 4)])) == 1
