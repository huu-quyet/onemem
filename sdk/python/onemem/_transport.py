"""What the blocking and the async client share around one HTTP request."""

from __future__ import annotations

import copy
import functools
import inspect
import json
from typing import Any, Callable, Iterable, TypeVar

import httpx

from ._calls import Call
from .errors import APIError

DEFAULT_TIMEOUT = 30.0
MAX_RESPONSE = 16 << 20

T = TypeVar("T")
Self = TypeVar("Self", bound="BaseClient")


class BaseClient:
    """Connection settings, and the user a service acts for with their groups."""

    base_url: str
    _token: str
    _timeout: float
    _user: str | None = None
    _groups: tuple[str, ...] = ()
    # Set where every request has to name a user, so that forgetting it is an error
    # and not a memory that everybody shares.
    _needs_user: bool = False
    # Finds the server that the program runs itself; None for a fixed address.
    _route: Any = None
    # A client made by for_user or with_timeout shares the pool of its parent.
    _owns_pool: bool = True

    def _configure(self, base_url: str, token: str, timeout: float) -> dict[str, Any]:
        if not base_url:
            raise ValueError("onemem: base_url is required")
        url = base_url.rstrip("/")
        if not url.startswith(("http://", "https://")):
            raise ValueError("onemem: base_url must be an http or https URL")
        self.base_url, self._token, self._timeout = url, token, timeout
        return {
            "base_url": url,
            "timeout": timeout,
            "headers": {"Authorization": f"Bearer {token}"} if token else {},
            "follow_redirects": False,
        }

    def for_user(self: Self, external_ref: str | int, *, groups: Iterable[str] = ()) -> Self:
        """Return a client that acts for one user of the tenant.

        ``external_ref`` is your own id for the user; the hub creates the user on
        first use. The token must belong to a service principal and carry the
        ``memory.delegate`` scope. Take the id from your authenticated session,
        never from model output. The connection pool is shared.

        ``groups`` are your own ids of the groups the user belongs to, at most 32.
        They give access to the skills and procedures of those groups. Take them
        from your own records as well.
        """
        if isinstance(external_ref, bool) or not isinstance(external_ref, (str, int)):
            # str(None) would give everybody without an id the same memory.
            raise ValueError("onemem: external_ref must be a string or a number")
        ref = str(external_ref)
        if not _is_ref(ref):
            raise ValueError("onemem: external_ref must be 1 to 200 printable ASCII characters without spaces")
        if isinstance(groups, str):
            raise ValueError("onemem: groups must be a list of group ids, not one string")
        members = tuple(groups)
        if not all(_is_ref(group) for group in members):
            raise ValueError("onemem: a group must be 1 to 200 printable ASCII characters without spaces")
        clone = self._derive()
        clone._user, clone._groups = ref, members
        return clone

    def with_timeout(self: Self, seconds: float) -> Self:
        """Return a client with another timeout. The connection pool is shared."""
        clone = self._derive()
        clone._timeout = seconds
        return clone

    def _derive(self: Self) -> Self:
        clone = copy.copy(self)
        clone._owns_pool = False
        return clone

    def _options(self, call: Call[Any]) -> dict[str, Any]:
        if self._needs_user and not self._user:
            raise ValueError("onemem: this client serves several users; call for_user(id) first")
        headers = dict(call.headers or {})
        if self._user:
            headers["X-OneMem-User"] = self._user
        if self._groups:
            headers["X-OneMem-Groups"] = " ".join(self._groups)
        return {"json": call.json, "params": call.params, "headers": headers, "timeout": self._timeout}


def _is_ref(ref: str) -> bool:
    return 0 < len(ref) <= 200 and all("!" <= c <= "~" for c in ref)


def document(method: Callable[..., Any], build: Callable[..., Any]) -> None:
    """Give a client method the name, docstring and signature of the call it sends."""
    functools.update_wrapper(method, build)
    del method.__wrapped__  # type: ignore[attr-defined]
    own = inspect.signature(build)
    self_param = inspect.Parameter("self", inspect.Parameter.POSITIONAL_OR_KEYWORD)
    method.__signature__ = own.replace(  # type: ignore[attr-defined]
        parameters=[self_param, *own.parameters.values()], return_annotation=inspect.Signature.empty
    )


def unreachable(call: Call[Any], err: Exception) -> APIError:
    return APIError(0, "hub_unreachable", f"{call.method} {call.path}: {err or type(err).__name__}")


def read(response: httpx.Response) -> bytes:
    """Read the body of a streamed response, up to the limit."""
    body = bytearray()
    for chunk in response.iter_bytes():
        _append(response, body, chunk)
    return bytes(body)


async def aread(response: httpx.Response) -> bytes:
    body = bytearray()
    async for chunk in response.aiter_bytes():
        _append(response, body, chunk)
    return bytes(body)


def _append(response: httpx.Response, body: bytearray, chunk: bytes) -> None:
    body += chunk
    if len(body) > MAX_RESPONSE:
        raise APIError(response.status_code, "response_too_large", f"the response exceeds {MAX_RESPONSE} bytes")


def decode(call: Call[T], response: httpx.Response, body: bytes) -> T:
    """Decode a complete answer, or raise the hub's error."""
    if not response.is_success:
        raise decode_error(response, body)
    try:
        decoded = json.loads(body)
    except ValueError as err:
        raise APIError(response.status_code, "decode_failed", str(err) if body else "the response is empty") from err
    if not isinstance(decoded, dict):
        raise APIError(response.status_code, "decode_failed", "response was not an object")
    return call.decode(decoded)


def decode_error(response: httpx.Response, body: bytes) -> APIError:
    code = "http_error"
    message = body.decode("utf-8", "replace")[:400] or response.reason_phrase
    if response.is_redirect:
        message = f"the hub redirects to {response.headers.get('Location')}; use that address as base_url"
    request_id: str | None = response.headers.get("X-Request-Id")
    details: Any = None
    try:
        payload = json.loads(body)
    except ValueError:
        payload = None
    if isinstance(payload, dict) and isinstance(payload.get("error"), dict):
        err = payload["error"]
        code = str(err.get("code") or code)
        message = str(err.get("message") or message)
        request_id = err.get("request_id") or request_id
        details = err.get("details")
    return APIError(response.status_code, code, message, request_id, details, _retry_after(response))


def _retry_after(response: httpx.Response) -> float | None:
    """The seconds of Retry-After. The hub sends no date, and a proxy's date is ignored."""
    value = response.headers.get("Retry-After", "")
    return float(value) if value.isascii() and value.isdigit() else None


def decode_record(line: str) -> dict[str, Any] | None:
    """Read one line of the ndjson export; None for a blank or unknown line."""
    line = line.strip()
    if not line:
        return None
    try:
        record = json.loads(line)
    except ValueError as err:
        raise APIError(200, "decode_failed", f"export line: {err}") from err
    return record if isinstance(record, dict) else None
