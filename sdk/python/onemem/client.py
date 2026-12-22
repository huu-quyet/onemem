"""HTTP client for a OneMem server.

The surface mirrors the Go SDK in ``pkg/onemem``: remember, recall, forget,
compact, and profile. Every call is explicit about its context and timeout, and
every failure surfaces as :class:`onemem.errors.APIError` carrying the hub's
error code.

    client = onemem.Client("http://127.0.0.1:8080", token="om_...")
    client.remember([onemem.turn("s-1", "user", "we deploy on Fridays")])
    hits = client.recall("deploy policy", kinds=["fact"])
"""

from __future__ import annotations

import json as json_lib
from typing import Any, Iterable, Iterator, Mapping, Sequence

import httpx

from .errors import APIError
from .types import (
    CompactResult,
    Event,
    Filters,
    ForgetResult,
    ForgetSelector,
    Profile,
    RecallItem,
    RecallResponse,
    Receipt,
    RetainReceipt,
)

DEFAULT_TIMEOUT = 30.0
MAX_RESPONSE = 16 << 20


def _as_dict(event: Event | Mapping[str, Any]) -> dict[str, Any]:
    return event.to_dict() if isinstance(event, Event) else dict(event)


class Client:
    """A blocking OneMem client.

    The client is safe to share between threads: it owns one ``httpx.Client``
    with a connection pool and no per-call state.
    """

    def __init__(
        self,
        base_url: str,
        token: str,
        *,
        timeout: float = DEFAULT_TIMEOUT,
        transport: httpx.BaseTransport | None = None,
    ) -> None:
        if not base_url:
            raise ValueError("onemem: base_url is required")
        url = base_url.rstrip("/")
        if not (url.startswith("http://") or url.startswith("https://")):
            raise ValueError("onemem: base_url must be an http or https URL")
        self.base_url = url
        self._http = httpx.Client(
            base_url=url,
            timeout=timeout,
            transport=transport,
            headers={"Authorization": f"Bearer {token}"} if token else {},
            follow_redirects=False,
        )

    # -- lifecycle ---------------------------------------------------------

    def close(self) -> None:
        self._http.close()

    def __enter__(self) -> "Client":
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    # -- operations --------------------------------------------------------

    def remember(self, events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Receipt:
        """Append events. A resend of known event ids is reported as a duplicate."""
        body = {"events": [_as_dict(ev) for ev in events]}
        headers = {"X-OneMem-Replay": "true"} if replay else None
        raw = self._request("POST", "/v1/events", json=body, headers=headers)
        return Receipt.from_dict(raw)

    def retain(
        self,
        content: str | None = None,
        *,
        messages: Sequence[Mapping[str, Any]] | None = None,
        session_id: str | None = None,
        agent_id: str | None = None,
        turn_id: str | None = None,
        run_id: str | None = None,
        parent_run_id: str | None = None,
        metadata: Mapping[str, Any] | None = None,
        replay: bool = False,
    ) -> RetainReceipt:
        """Store plain messages through ``POST /v1/memories``.

        The hub builds the event envelopes, so any agent loop can call this
        after a model turn: ``hub.retain(messages=[{"role": "user", "content": q},
        {"role": "assistant", "content": a}], session_id="thread-1")``. A message
        ``id`` makes a retry idempotent. Send ``content`` or ``messages``.
        ``turn_id``, ``run_id`` and ``parent_run_id`` are your own ids for the user
        request and the agent execution; they group the messages in the timeline.
        """
        if (content is None) == (messages is None):
            raise ValueError("onemem: pass content or messages, not both")
        body: dict[str, Any] = {}
        if content is not None:
            body["content"] = content
        else:
            body["messages"] = [dict(m) for m in messages or []]
        if session_id:
            body["session_id"] = session_id
        if agent_id:
            body["agent_id"] = agent_id
        for key, value in (("turn_id", turn_id), ("run_id", run_id), ("parent_run_id", parent_run_id)):
            if value:
                body[key] = value
        if metadata:
            body["metadata"] = dict(metadata)
        headers = {"X-OneMem-Replay": "true"} if replay else None
        return RetainReceipt.from_dict(self._request("POST", "/v1/memories", json=body, headers=headers))

    def recall(
        self,
        query: str,
        *,
        kinds: Sequence[str] | None = None,
        top_k: int | None = None,
        budget_tokens: int | None = None,
        include_context: bool = False,
        min_confidence: float | None = None,
        valid_at: str | None = None,
        tags: Sequence[str] | None = None,
        agent_id: str | None = None,
        session_id: str | None = None,
    ) -> RecallResponse:
        """Return facts, notes, or the rendered profile matching ``query``."""
        body: dict[str, Any] = {"query": query}
        scope: dict[str, Any] = {}
        if agent_id:
            scope["agent_id"] = agent_id
        if session_id:
            scope["session_id"] = session_id
        if scope:
            body["scope"] = scope
        if kinds:
            body["kinds"] = list(kinds)
        if top_k is not None:
            body["top_k"] = top_k
        if budget_tokens is not None:
            body["budget_tokens"] = budget_tokens
        if include_context:
            body["include_context"] = True
        filters = Filters(min_confidence=min_confidence, valid_at=valid_at, tags=list(tags or [])).to_dict()
        if filters:
            body["filters"] = filters
        raw = self._request("POST", "/v1/recall", json=body)
        return RecallResponse.from_dict(raw)

    def forget(
        self,
        selector: ForgetSelector | None = None,
        *,
        event_ids: Sequence[str] | None = None,
        fact_ids: Sequence[str] | None = None,
        session_id: str | None = None,
        reason: str = "",
        dry_run: bool = True,
    ) -> ForgetResult:
        """Tombstone memory. ``dry_run`` defaults to True: forgetting is opt-in."""
        sel = selector or ForgetSelector(
            event_ids=list(event_ids or []), fact_ids=list(fact_ids or []), session_id=session_id
        )
        if not (sel.event_ids or sel.fact_ids or sel.session_id):
            raise ValueError("onemem: forget needs at least one of event_ids, fact_ids, or session_id")
        body = {"selector": sel.to_dict(), "reason": reason, "dry_run": dry_run}
        raw = self._request("POST", "/v1/forget", json=body)
        return ForgetResult.from_dict(raw)

    def compact(
        self,
        session_id: str,
        *,
        target_tokens: int = 0,
        mode: str = "",
    ) -> CompactResult:
        """Summarize or truncate a session. ``mode`` is ``summary`` or ``truncate``."""
        body: dict[str, Any] = {"session_id": session_id}
        if target_tokens:
            body["target_tokens"] = target_tokens
        if mode:
            body["mode"] = mode
        raw = self._request("POST", "/v1/compact", json=body)
        return CompactResult.from_dict(raw)

    def profile(self, agent_id: str | None = None) -> Profile:
        """Return the active profile (GET /v1/profile).

        Raises ``APIError`` with code ``profile_not_found`` when the user has
        none; :func:`onemem.is_not_found` is True for it.
        """
        params = {"agent_id": agent_id} if agent_id else None
        raw = self._request("GET", "/v1/profile", params=params)
        body = raw.get("profile")
        if not isinstance(body, dict):
            raise APIError(200, "decode_failed", "profile response has no profile object", raw.get("request_id"))
        return Profile.from_dict(body, raw.get("request_id"))

    def export_records(self) -> Iterator[dict[str, Any]]:
        """Stream the caller's memory (GET /v1/export?format=ndjson), one record per line.

        Records are ``{"type": "session"|"event"|"fact"|..., ...}``. The hub
        scopes the export to the credential's tenant and user.
        """
        try:
            with self._http.stream("GET", "/v1/export", params={"format": "ndjson"}) as response:
                if response.status_code >= 400:
                    body = response.read()
                    raise _decode_error(response, body)
                for line in response.iter_lines():
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        record = json_lib.loads(line)
                    except ValueError as err:
                        raise APIError(response.status_code, "decode_failed", f"export line: {err}") from err
                    if isinstance(record, dict):
                        yield record
        except httpx.HTTPError as err:
            raise APIError(0, "hub_unreachable", f"GET /v1/export: {err}") from err

    def items(self, response: RecallResponse) -> Iterable[RecallItem]:
        """Convenience pass-through so callers can iterate hits without a helper import."""
        return response.items

    # -- transport ---------------------------------------------------------

    def _request(
        self,
        method: str,
        path: str,
        *,
        json: Any = None,
        headers: Mapping[str, str] | None = None,
        params: Mapping[str, str] | None = None,
    ) -> dict[str, Any]:
        try:
            response = self._http.request(method, path, json=json, headers=headers, params=params)
        except httpx.HTTPError as err:
            raise APIError(0, "hub_unreachable", f"{method} {path}: {err}") from err

        body = response.content
        if len(body) > MAX_RESPONSE:
            raise APIError(response.status_code, "response_too_large", f"{len(body)} bytes", None)
        if response.status_code >= 400:
            raise _decode_error(response, body)
        if not body:
            return {}
        try:
            decoded = response.json()
        except ValueError as err:
            raise APIError(response.status_code, "decode_failed", str(err)) from err
        if not isinstance(decoded, dict):
            raise APIError(response.status_code, "decode_failed", "response was not an object")
        return decoded


def _decode_error(response: httpx.Response, body: bytes) -> APIError:
    code = "http_error"
    message = body.decode("utf-8", "replace")[:400]
    request_id: str | None = response.headers.get("X-Request-Id")
    details: Any = None
    try:
        payload = response.json()
    except ValueError:
        payload = None
    if isinstance(payload, dict) and isinstance(payload.get("error"), dict):
        err = payload["error"]
        code = str(err.get("code") or code)
        message = str(err.get("message") or message)
        request_id = err.get("request_id") or request_id
        details = err.get("details")
    return APIError(response.status_code, code, message, request_id, details)
