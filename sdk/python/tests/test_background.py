from __future__ import annotations

import socket
import threading
import time

import pytest

from onemem import AsyncClient, BackgroundWriter, Client


def test_retain_does_not_wait_for_a_hub_that_hangs():
    # The kernel accepts the connection and nobody answers it.
    silent = socket.create_server(("127.0.0.1", 0))
    url = f"http://127.0.0.1:{silent.getsockname()[1]}"
    writer = BackgroundWriter(Client(url, timeout=1), max_pending=2)
    started = time.monotonic()
    accepted = [writer.retain("x") for _ in range(10)]
    assert time.monotonic() - started < 0.5
    # Two wait and one may be on its way, whenever the thread took it.
    assert accepted[0] and sum(accepted) <= 3
    writer.close(timeout=0.2)
    assert writer.dropped >= 7
    assert not writer.retain("late")
    silent.close()


def test_a_retry_repeats_the_same_message_ids(hub):
    hub.respond("/v1/memories", 503, {"error": {"code": "unavailable", "message": "later"}})
    writer = BackgroundWriter(AsyncClient(hub.url, "t"))
    writer.retain("first", user=7)
    writer.retain(messages=[{"id": "m2", "role": "user", "content": "second"}])
    while len(hub.calls("/v1/memories")) < 2:
        time.sleep(0.01)
    hub.respond("/v1/memories", 200, {})
    assert writer.flush(timeout=5)
    sent = hub.calls("/v1/memories")
    first = [r for r in sent if r.body["messages"][0]["content"] == "first"]
    assert len(first) == len(sent) - 1 >= 2
    assert len({r.body["messages"][0]["id"] for r in first}) == 1
    assert first[0].headers["x-onemem-user"] == "7"
    assert sent[-1].body["messages"][0]["id"] == "m2" and "x-onemem-user" not in sent[-1].headers
    assert (writer.failed, writer.dropped, writer.pending) == (0, 0, 0)
    assert writer.close()


def test_a_refused_write_is_not_retried(hub):
    hub.respond("/v1/memories", 422, {"error": {"code": "unprocessable_event", "message": "bad"}})
    writer = BackgroundWriter(Client(hub.url, "t"))
    writer.retain("x")
    assert writer.flush(timeout=5)
    assert writer.failed == 1 and len(hub.calls("/v1/memories")) == 1


def test_a_call_that_cannot_be_right_fails_at_once(hub):
    with pytest.raises(ValueError):
        BackgroundWriter(Client(hub.url, "t")).retain()


def answer(hub, *statuses, retry_after=None):
    """Make the hub give these answers to /v1/memories in turn, then 200."""
    left = list(statuses)
    seen = []

    class Answers(dict):
        def get(self, path, default=None):
            if path != "/v1/memories":
                return default
            seen.append(time.monotonic())
            if not left:
                return 200, {}, {}
            headers = {} if retry_after is None else {"Retry-After": str(retry_after)}
            return left.pop(0), {"error": {"code": "x", "message": "x"}}, headers

    hub.responses = Answers()
    return seen


def test_a_write_outlives_an_outage_of_many_attempts(hub, monkeypatch):
    seen = answer(hub, *[503] * 12)
    writer = BackgroundWriter(Client(hub.url, "t"))
    monkeypatch.setattr(writer, "_pause", lambda seconds, interruptible: False)
    writer.retain("x")
    assert writer.flush(timeout=5)
    assert len(seen) == 13 and (writer.failed, writer.dropped) == (0, 0)


def test_one_write_the_hub_cannot_store_does_not_block_the_queue(hub, monkeypatch):
    seen = answer(hub, *[500] * 3)
    writer = BackgroundWriter(Client(hub.url, "t"), max_attempts=3)
    monkeypatch.setattr(writer, "_pause", lambda seconds, interruptible: False)
    writer.retain("bad")
    writer.retain("good")
    assert writer.flush(timeout=5)
    assert len(seen) == 4 and writer.failed == 1


def test_an_outage_longer_than_retry_for_gives_up():
    writer = BackgroundWriter(Client("http://127.0.0.1:1", timeout=1), retry_for=0)
    writer.retain("x")
    assert writer.flush(timeout=10)
    assert writer.failed == 1


def test_the_writer_waits_as_long_as_the_hub_asks(hub):
    seen = answer(hub, 429, retry_after=1)
    writer = BackgroundWriter(Client(hub.url, "t"))
    writer.retain("x")
    while not seen:
        time.sleep(0.01)
    assert writer.close(timeout=5)
    assert len(seen) == 2 and seen[1] - seen[0] >= 0.95


def test_a_long_retry_after_does_not_hold_the_queue_past_retry_for(hub):
    seen = answer(hub, 503, 503, retry_after=3600)
    writer = BackgroundWriter(Client(hub.url, "t"), retry_for=1)
    writer.retain("x")
    writer.retain("behind it")
    assert writer.flush(timeout=15)
    assert len(seen) == 3 and writer.failed == 1


def test_close_keeps_a_pause_between_attempts(hub):
    seen = answer(hub, *[503] * 1000)
    writer = BackgroundWriter(Client(hub.url, "t"))
    writer.retain("x")
    assert not writer.close(timeout=1)
    assert 2 <= len(seen) <= 6
    assert writer.dropped + writer.failed <= 1


def test_close_ends_a_long_backoff(hub):
    seen = answer(hub, 503)
    writer = BackgroundWriter(Client(hub.url, "t"))
    paused = threading.Event()
    pause = writer._pause

    def long_pause(seconds, interruptible):
        paused.set()
        return pause(30, interruptible=interruptible)

    writer._pause = long_pause
    writer.retain("x")
    assert paused.wait(5)
    started = time.monotonic()
    assert writer.close(timeout=5)
    assert time.monotonic() - started < 2 and len(seen) == 2
