"""Writes that do not make the caller wait."""

from __future__ import annotations

import atexit
import logging
import queue
import threading
import time
import uuid
import weakref
from typing import Any, Callable, Mapping, Sequence

from .async_client import AsyncClient
from .client import Client
from .errors import APIError

log = logging.getLogger("onemem")

_EXIT_TIMEOUT = 2.0
_MAX_BACKOFF = 30.0


class BackgroundWriter:
    """Sends ``retain`` calls from one daemon thread, in the order given.

    ``retain`` returns at once and never raises for a hub problem, so it is safe
    in a request handler or an event loop. Every message gets an id first, so a
    retry cannot store it twice.

    While the hub cannot be reached or asks to wait (429, 502, 503, 504), a write
    is retried for ``retry_for`` seconds and the ones behind it wait in the queue.
    Another server error may be the fault of that one write, so it gets
    ``max_attempts``. A refused write is not retried. When ``max_pending`` writes
    wait, new ones are dropped and counted: a long outage costs memories, not the
    host's RAM.

    Call :meth:`close` at shutdown. At interpreter exit the writer gets two more
    seconds; what is still queued then is lost.
    """

    def __init__(
        self,
        client: Client | AsyncClient,
        *,
        max_pending: int = 1000,
        max_attempts: int = 5,
        retry_for: float = 600.0,
    ) -> None:
        self._owns_client = isinstance(client, AsyncClient)
        self._client = client.blocking() if isinstance(client, AsyncClient) else client
        self._max_attempts = max_attempts
        self._retry_for = retry_for
        self._jobs: queue.Queue[Callable[[], Any] | None] = queue.Queue(maxsize=max_pending)
        self._lock = threading.Lock()
        self._thread: threading.Thread | None = None
        self._deadline: float | None = None
        self._closing = threading.Event()
        self._ran_out = False
        self.dropped = 0
        self.failed = 0
        ref = weakref.ref(self)
        atexit.register(lambda: (writer := ref()) and writer.close(_EXIT_TIMEOUT))

    @property
    def pending(self) -> int:
        return self._jobs.unfinished_tasks

    def retain(
        self,
        content: str | None = None,
        *,
        messages: Sequence[Mapping[str, Any]] | None = None,
        user: str | int | None = None,
        **kwargs: Any,
    ) -> bool:
        """Queue ``Client.retain`` with the same arguments. False means it was dropped.

        ``user`` names the person a service acts for, as in ``Client.for_user``.
        """
        if (content is None) == (messages is None):
            raise ValueError("onemem: pass content or messages, not both")
        if messages is None:
            messages = [{"role": "user", "content": content}]
        batch = [{**m, "id": m.get("id") or uuid.uuid4().hex} for m in messages]
        if user is None and self._client._needs_user and not self._client._user:
            raise ValueError("onemem: this client serves several users; pass user=")
        client = self._client if user is None else self._client.for_user(user)
        return self._submit(lambda: client.retain(messages=batch, **kwargs))

    def flush(self, timeout: float | None = None) -> bool:
        """Wait until everything queued was sent or given up. False on timeout."""
        with self._jobs.all_tasks_done:
            return self._jobs.all_tasks_done.wait_for(lambda: self._jobs.unfinished_tasks == 0, timeout)

    def close(self, timeout: float = 5.0) -> bool:
        """Stop accepting writes and send what is queued within ``timeout`` seconds.

        False means that time ran out: what was still queued is dropped, and the
        thread ends when the call it is waiting for does. In asyncio, use
        ``await asyncio.to_thread(writer.close)``.
        """
        with self._lock:
            already = self._deadline is not None
            self._deadline = self._deadline or time.monotonic() + timeout
        self._closing.set()  # ends a long wait between attempts
        done = self._thread is None or (self.flush(timeout) and not self._ran_out)
        if not already:
            self._drop_queued()
            self._jobs.put_nowait(None)
            if done and self._thread is not None:
                self._thread.join(_EXIT_TIMEOUT)
            if self._thread is None and self._owns_client:
                self._client.close()
        if self.dropped or self.failed:
            log.warning("onemem: %d memory writes dropped, %d failed", self.dropped, self.failed)
        return done

    def _submit(self, job: Callable[[], Any]) -> bool:
        with self._lock:
            if self._deadline is None:
                if self._thread is None or not self._thread.is_alive():  # also after a fork
                    self._thread = threading.Thread(target=self._run, name="onemem-writer", daemon=True)
                    self._thread.start()
                try:
                    self._jobs.put_nowait(job)
                    return True
                except queue.Full:
                    pass
            self.dropped += 1
        if self.dropped == 1:
            log.warning("onemem: the write queue is full or closed; memories are being dropped")
        return False

    def _drop_queued(self) -> None:
        while True:
            try:
                self._jobs.get_nowait()
            except queue.Empty:
                return
            with self._lock:
                self.dropped += 1
            self._jobs.task_done()

    def _run(self) -> None:
        while (job := self._jobs.get()) is not None:
            try:
                self._deliver(job)
            finally:
                self._jobs.task_done()
        self._jobs.task_done()
        # Here and not in close, which may give up while a call still uses the client.
        if self._owns_client:
            self._client.close()

    def _deliver(self, job: Callable[[], Any]) -> None:
        give_up = time.monotonic() + self._retry_for
        attempts, errors, backoff = 0, 0, 0.25
        while True:
            if self._deadline is not None and time.monotonic() > self._deadline:
                self._ran_out = True
                with self._lock:
                    self.dropped += 1
                return
            try:
                job()
                return
            except Exception as err:  # noqa: BLE001 - a write must never stop the thread
                failure = err
            attempts += 1
            waiting = _hub_unavailable(failure)
            errors += not waiting
            if not (waiting or _server_error(failure)) or errors >= self._max_attempts or time.monotonic() >= give_up:
                break
            if attempts == 5:
                log.warning("onemem: the hub does not take writes yet, still trying: %s", failure)
            asked = getattr(failure, "retry_after", None)
            wait = min(max(asked or 0.0, backoff), max(give_up - time.monotonic(), 0.0))
            if self._pause(wait, interruptible=asked is None):
                backoff = 0.25
            else:
                backoff = min(backoff * 2, _MAX_BACKOFF)
        self.failed += 1
        log.warning("onemem: a memory write failed: %s", failure)

    def _pause(self, seconds: float, *, interruptible: bool) -> bool:
        """Wait before the next attempt, not past the deadline of ``close``.

        ``close`` cuts a backoff short once, which returns True. It does not cut
        the time the hub asked for.
        """
        until = time.monotonic() + seconds
        if not self._closing.is_set() and self._closing.wait(seconds) and interruptible:
            return True
        while (left := min(until, self._deadline or until) - time.monotonic()) > 0:
            time.sleep(left)
        return False


def _hub_unavailable(err: Exception) -> bool:
    return isinstance(err, APIError) and err.status in (0, 429, 502, 503, 504)


def _server_error(err: Exception) -> bool:
    return isinstance(err, APIError) and err.status >= 500
