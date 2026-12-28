"""The blocking HTTP client for a OneMem server.

Every call is explicit about its timeout, and every failure surfaces as
:class:`onemem.errors.APIError` carrying the hub's error code.

    client = onemem.Client("http://127.0.0.1:8080", token="om_...")
    client.retain("we deploy on Fridays", session_id="chat-1")
    hits = client.recall("deploy policy")
"""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Callable, Concatenate, Iterator, ParamSpec, TypeVar

import httpx

from . import _calls
from ._calls import Call
from ._transport import DEFAULT_TIMEOUT, BaseClient, decode, decode_error, decode_record, document, read, unreachable

if TYPE_CHECKING:
    from .async_client import AsyncClient

P = ParamSpec("P")
T = TypeVar("T")


def _operation(build: Callable[P, Call[T]]) -> Callable[Concatenate["Client", P], T]:
    def method(self: "Client", *args: P.args, **kwargs: P.kwargs) -> T:
        return self._send(build(*args, **kwargs))

    document(method, build)
    return method


class Client(BaseClient):
    """A blocking OneMem client.

    The client is safe to share between threads: it owns one ``httpx.Client``
    with a connection pool and no per-call state.
    """

    def __init__(
        self,
        base_url: str,
        token: str = "",
        *,
        timeout: float = DEFAULT_TIMEOUT,
        transport: httpx.BaseTransport | None = None,
    ) -> None:
        self._http = httpx.Client(transport=transport, **self._configure(base_url, token, timeout))

    def close(self) -> None:
        if self._owns_pool:
            self._http.close()

    def __enter__(self) -> "Client":
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    def asyncio(self) -> "AsyncClient":
        """A new asyncio client with the same server, token, timeout, user and groups."""
        from .async_client import AsyncClient

        client = AsyncClient(self.base_url, self._token, timeout=self._timeout)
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

    def export_records(self) -> Iterator[dict[str, Any]]:
        """Stream the caller's memory (GET /v1/export?format=ndjson), one record per line.

        Records are ``{"type": "session"|"event"|"fact"|..., ...}``. The hub
        scopes the export to the tenant and user of the request.
        """
        call = Call("GET", "/v1/export", dict, params={"format": "ndjson"})
        try:
            with self._http.stream(call.method, call.path, **self._options(call)) as response:
                if not response.is_success:
                    raise decode_error(response, read(response))
                for line in response.iter_lines():
                    if (record := decode_record(line)) is not None:
                        yield record
        except httpx.HTTPError as err:
            raise unreachable(call, err) from err

    def _send(self, call: Call[T]) -> T:
        try:
            with self._http.stream(call.method, call.path, **self._options(call)) as response:
                body = read(response)
        except httpx.HTTPError as err:
            raise unreachable(call, err) from err
        return decode(call, response, body)
