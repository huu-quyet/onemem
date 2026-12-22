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

from typing import Any, Iterable, Mapping, Sequence

import httpx

from .client import DEFAULT_TIMEOUT, Client
from .identity import Identity
from .ids import is_uuid
from .redact import redact, redact_event
from .types import Event, RecallResponse, Receipt, RetainReceipt

ADAPTER_VERSION = "0.1.0"


class OneMemClient(Client):
    """A :class:`Client` bound to one tenant, user and agent.

    Args:
        endpoint: Hub base URL, ``http(s)://host:port``.
        token: Bearer token; empty for an embedded (loopback) hub.
        tenant_id, user_id: Required UUIDs. A missing identity is refused here,
            not discovered as a 422 later.
        agent_id: Any id matching ``^[a-z][a-z0-9-]{1,31}$``; ``python-sdk`` by default.
        adapter: ``provenance.adapter`` as ``<host>/<surface>``.
        redact: Redaction rules applied before sending (``email``, ``phone``,
            ``credential``). The hub redacts again at ingest.
    """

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
        transport: httpx.BaseTransport | None = None,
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
        super().__init__(endpoint, token, timeout=timeout, transport=transport)

    def __enter__(self) -> "OneMemClient":
        return self

    def session_id(self, host_session_id: str) -> str:
        """The hub session UUID for a host session id."""
        return self.identity.session_id(host_session_id)

    def prepare(self, event: Event) -> Event:
        """Stamp identity and provenance and redact, in place."""
        return redact_event(self.redact_rules, self.identity.stamp(event))

    def remember(self, events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Receipt:
        prepared: list[Event | Mapping[str, Any]] = []
        for ev in events:
            if isinstance(ev, Event):
                prepared.append(self.prepare(ev))
            else:
                body = dict(ev)
                body.setdefault("tenant_id", self.identity.tenant_id)
                body.setdefault("user_id", self.identity.user_id)
                body.setdefault("agent_id", self.identity.agent_id)
                body.setdefault("provenance", {"adapter": self.identity.adapter})
                prepared.append(body)
        return super().remember(prepared, replay=replay)

    def retain(
        self,
        content: str | None = None,
        *,
        messages: Sequence[Mapping[str, Any]] | None = None,
        agent_id: str | None = None,
        **kwargs: Any,
    ) -> RetainReceipt:
        """Retain plain messages under this client's agent id, redacted first."""
        if content is not None:
            content = redact(self.redact_rules, content)
        if messages is not None:
            messages = [{**m, "content": redact(self.redact_rules, str(m.get("content", "")))} for m in messages]
        return super().retain(content, messages=messages, agent_id=agent_id or self.identity.agent_id, **kwargs)

    def recall(self, query: str, *, session_id: str | None = None, **kwargs: Any) -> RecallResponse:
        """Recall, mapping a host ``session_id`` to its hub UUID."""
        if session_id and not is_uuid(session_id):
            session_id = self.session_id(session_id)
        return super().recall(query, session_id=session_id, **kwargs)
