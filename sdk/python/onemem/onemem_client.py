"""``OneMemClient``: the client a Python host uses to write valid events.

:class:`onemem.Client` is the raw wire client. ``OneMemClient`` adds what Event
v1 requires and a host rarely has at hand: tenant, user and agent identity,
``provenance.adapter``, UUID session ids derived from host session ids, and
optional client-side redaction.

    hub = OneMemClient("http://127.0.0.1:8080", token="om_...",
                       tenant_id=TENANT, user_id=USER)
    hub.remember([session_start("thread-42"), turn("thread-42", "user", "hi")])
"""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Iterable, Mapping, Sequence

from ._sharing import AsyncRouteTransport, Route, RouteTransport
from .async_client import AsyncClient
from .client import DEFAULT_TIMEOUT, Client
from .identity import Identity
from .ids import is_uuid
from .redact import redact, redact_entities, redact_event, redact_event_dict, redact_metadata
from .types import Event, RecallResponse, Receipt, RetainReceipt

ADAPTER_VERSION = "0.1.0"


class _Bound:
    """What both bound clients do before a request leaves.

    The methods hand over to the client behind this class, so they return its
    result: a value from the blocking client, an awaitable from the asyncio one.
    """

    _user: str | None
    _groups: tuple[str, ...]

    def __init__(
        self,
        endpoint: str,
        token: str = "",
        *,
        tenant_id: str,
        user_id: str,
        agent_id: str = "python-sdk",
        adapter: str = "python/sdk",
        adapter_version: str = ADAPTER_VERSION,
        redact: Iterable[str] = (),
        timeout: float = DEFAULT_TIMEOUT,
        transport: Any = None,
    ) -> None:
        self.identity = Identity(
            tenant_id=tenant_id,
            user_id=user_id,
            agent_id=agent_id,
            adapter=adapter,
            adapter_version=adapter_version,
        )
        self.redact_rules = tuple(redact)
        # Validate the rule names now so a typo fails at construction.
        redact_event(self.redact_rules, Event(kind="turn", session_id=""))
        super().__init__(endpoint, token, timeout=timeout, transport=transport)  # type: ignore[call-arg]

    def session_id(self, host_session_id: str) -> str:
        """The hub session UUID for a host session id.

        The UUID depends on the hub's id of the user. A client made by ``for_user``
        knows only your id, so it raises ``ValueError`` for anything but a UUID.
        """
        if self._user and host_session_id and not is_uuid(host_session_id):
            raise ValueError(
                f"onemem: the session UUID of {host_session_id!r} is not known when acting for a user; "
                "use retain, which takes your own session id, or pass the session_id of its receipt"
            )
        return self.identity.session_id(host_session_id)

    def prepare(self, event: Event) -> Event:
        """Stamp identity and provenance and redact, in place."""
        if not self._user:
            return redact_event(self.redact_rules, self.identity.stamp(event))
        for name in (event.session_id, event.session and event.session.parent_session_id):
            if name:
                self.session_id(name)
        # The identity is the service's own. The hub fills in the user it acts for.
        given = event.tenant_id, event.user_id
        self.identity.stamp(event)
        event.tenant_id, event.user_id = given
        return redact_event(self.redact_rules, event)

    def _prepare_dict(self, event: Mapping[str, Any]) -> dict[str, Any]:
        body = redact_event_dict(self.redact_rules, event)
        if not self._user:
            body.setdefault("tenant_id", self.identity.tenant_id)
            body.setdefault("user_id", self.identity.user_id)
        else:
            for name in (body.get("session_id"), (body.get("session") or {}).get("parent_session_id")):
                if name:
                    self.session_id(name)
        body.setdefault("agent_id", self.identity.agent_id)
        body.setdefault("provenance", {"adapter": self.identity.adapter})
        return body

    def remember(self, events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Any:
        """Append events, stamped and redacted. A resend of known event ids is reported as a duplicate."""
        prepared = [self.prepare(ev) if isinstance(ev, Event) else self._prepare_dict(ev) for ev in events]
        return super().remember(prepared, replay=replay)  # type: ignore[misc]

    def retain(
        self,
        content: str | None = None,
        *,
        messages: Sequence[Mapping[str, Any]] | None = None,
        agent_id: str | None = None,
        entities: Sequence[Mapping[str, Any]] | None = None,
        metadata: Mapping[str, Any] | None = None,
        **kwargs: Any,
    ) -> Any:
        """Retain plain messages under this client's agent id, redacted first."""
        if content is not None:
            content = redact(self.redact_rules, content)
        if messages is not None:
            messages = [{**m, "content": redact(self.redact_rules, str(m.get("content", "")))} for m in messages]
        if entities is not None:
            entities = redact_entities(self.redact_rules, entities)
        if metadata is not None:
            metadata = redact_metadata(self.redact_rules, metadata)
        return super().retain(  # type: ignore[misc]
            content,
            messages=messages,
            agent_id=agent_id or self.identity.agent_id,
            entities=entities,
            metadata=metadata,
            **kwargs,
        )

    def recall(self, query: str, *, session_id: str | None = None, **kwargs: Any) -> Any:
        """Recall, mapping a host ``session_id`` to its hub UUID.

        A client made by ``for_user`` sends the name instead: the hub maps it for
        the user it acts for.

        The query is redacted like what is stored: the hub keeps it in the recall
        trace, and a stored ``[redacted:email]`` can only match the same mark.
        """
        query = redact(self.redact_rules, query)
        if session_id and not is_uuid(session_id):
            if self._user:
                kwargs["agent_id"] = kwargs.get("agent_id") or self.identity.agent_id
            else:
                session_id = self.session_id(session_id)
        return super().recall(query, session_id=session_id, **kwargs)  # type: ignore[misc]

    def _twin(self, kind: Any) -> Any:
        twin = kind(
            self.base_url,  # type: ignore[attr-defined]
            self._token,  # type: ignore[attr-defined]
            tenant_id=self.identity.tenant_id,
            user_id=self.identity.user_id,
            agent_id=self.identity.agent_id,
            adapter=self.identity.adapter,
            adapter_version=self.identity.adapter_version,
            redact=self.redact_rules,
            timeout=self._timeout,  # type: ignore[attr-defined]
            transport=_route_transport(kind, self._route),  # type: ignore[attr-defined]
        )
        twin._route = self._route  # type: ignore[attr-defined]
        twin._user, twin._groups, twin._needs_user = self._user, self._groups, self._needs_user
        return twin


def _route_transport(kind: Any, route: Route | None) -> Any:
    if route is None:
        return None
    return AsyncRouteTransport(route) if issubclass(kind, AsyncClient) else RouteTransport(route)


class OneMemClient(_Bound, Client):
    """A :class:`Client` bound to one tenant, user and agent.

    Args:
        endpoint: Hub base URL, ``http(s)://host:port``.
        token: Bearer token; empty for an embedded (loopback) hub.
        tenant_id, user_id: Required UUIDs. A missing identity is refused here,
            not discovered as a 422 later.
        agent_id: Any id matching ``^[a-z][a-z0-9-]{1,31}$``; ``python-sdk`` by default.
        adapter: ``provenance.adapter`` as ``<host>/<surface>``.
        redact: Redaction rules applied to what is stored and to recall queries,
            before sending (``email``, ``phone``, ``credential``). The hub does not
            redact: it stores what it is sent and refuses text that holds a secret.
    """

    if TYPE_CHECKING:  # _Bound returns what the client behind it returns

        def remember(self, events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Receipt: ...

        def retain(self, content: str | None = None, **kwargs: Any) -> RetainReceipt: ...

        def recall(self, query: str, *, session_id: str | None = None, **kwargs: Any) -> RecallResponse: ...

    def __enter__(self) -> "OneMemClient":
        return self

    def asyncio(self) -> "AsyncOneMemClient":
        """A new asyncio client with the same settings, identity, redaction and user."""
        return self._twin(AsyncOneMemClient)


class AsyncOneMemClient(_Bound, AsyncClient):
    """The asyncio twin of :class:`OneMemClient`."""

    if TYPE_CHECKING:  # _Bound returns what the client behind it returns

        async def remember(self, events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Receipt: ...

        async def retain(self, content: str | None = None, **kwargs: Any) -> RetainReceipt: ...

        async def recall(self, query: str, *, session_id: str | None = None, **kwargs: Any) -> RecallResponse: ...

    async def __aenter__(self) -> "AsyncOneMemClient":
        return self

    def blocking(self) -> OneMemClient:
        """A new blocking client with the same settings, identity, redaction and user."""
        return self._twin(OneMemClient)
