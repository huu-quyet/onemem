"""The asyncio HTTP client for a OneMem server.

    async with AsyncClient("http://127.0.0.1:8080", token="om_...") as hub:
        hits = await hub.recall("deploy policy", kinds=["fact"])
"""

from __future__ import annotations

from typing import Any, AsyncIterator, Awaitable, Callable, Concatenate, ParamSpec, TypeVar

import httpx

from . import _calls
from ._calls import Call
from ._transport import DEFAULT_TIMEOUT, BaseClient, aread, decode, decode_error, decode_record, document, unreachable
from .client import Client

P = ParamSpec("P")
T = TypeVar("T")


def _operation(build: Callable[P, Call[T]]) -> Callable[Concatenate["AsyncClient", P], Awaitable[T]]:
    async def method(self: "AsyncClient", *args: P.args, **kwargs: P.kwargs) -> T:
        return await self._send(build(*args, **kwargs))

    document(method, build)
    return method


class AsyncClient(BaseClient):
    """An asyncio OneMem client with the operations of :class:`onemem.Client`.

    Create one per process and share it between tasks. Its connections belong to
    the event loop that first used them.
    """

    def __init__(
        self,
        base_url: str,
        token: str = "",
        *,
        timeout: float = DEFAULT_TIMEOUT,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        self._http = httpx.AsyncClient(transport=transport, **self._configure(base_url, token, timeout))

    async def aclose(self) -> None:
        if self._owns_pool:
            await self._http.aclose()

    async def __aenter__(self) -> "AsyncClient":
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.aclose()

    def blocking(self) -> Client:
        """A new blocking client with the same server, token, timeout, user and groups."""
        client = Client(self.base_url, self._token, timeout=self._timeout)
        client._user, client._groups, client._needs_user = self._user, self._groups, self._needs_user
        return client

    remember = _operation(_calls.remember)
    retain = _operation(_calls.retain)
    recall = _operation(_calls.recall)
    forget = _operation(_calls.forget)
    compact = _operation(_calls.compact)
    compaction_job = _operation(_calls.compaction_job)
    profile = _operation(_calls.profile)
    explore = _operation(_calls.explore)
    habits = _operation(_calls.habits)
    feedback = _operation(_calls.feedback)

    async def export_records(self) -> AsyncIterator[dict[str, Any]]:
        """Stream the caller's memory (GET /v1/export?format=ndjson), one record per line."""
        call = Call("GET", "/v1/export", dict, params={"format": "ndjson"})
        try:
            async with self._http.stream(call.method, call.path, **self._options(call)) as response:
                if not response.is_success:
                    raise decode_error(response, await aread(response))
                async for line in response.aiter_lines():
                    if (record := decode_record(line)) is not None:
                        yield record
        except httpx.HTTPError as err:
            raise unreachable(call, err) from err

    async def _send(self, call: Call[T]) -> T:
        try:
            async with self._http.stream(call.method, call.path, **self._options(call)) as response:
                body = await aread(response)
        except httpx.HTTPError as err:
            raise unreachable(call, err) from err
        return decode(call, response, body)
