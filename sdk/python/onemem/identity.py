"""Identity and provenance stamping for events sent from Python hosts.

Event v1 requires tenant_id, user_id, agent_id, provenance and UUID session
ids. Python hosts usually know a host session id (a framework thread id, a chat
id) rather than a hub UUID, so :meth:`Identity.stamp` maps it to the stable hub
session id and records the host id in ``provenance.host_session_id`` - the same
mapping the hub uses to key sessions.
"""

from __future__ import annotations

import re
from dataclasses import dataclass

from .ids import is_uuid, session_uuid
from .types import Event, EventProvenance

# Mirrors the Event v1 schema patterns (internal/domain/event/schema/event-v1.schema.json).
AGENT_RE = re.compile(r"^[a-z][a-z0-9-]{1,31}$")
ADAPTER_RE = re.compile(r"^[a-z0-9-]+/[a-z0-9-]+$")


@dataclass(frozen=True, slots=True)
class Identity:
    """Who is writing: tenant, user, agent and the adapter surface."""

    tenant_id: str
    user_id: str
    agent_id: str = "python-sdk"
    adapter: str = "python/sdk"
    adapter_version: str = ""

    def __post_init__(self) -> None:
        if not self.tenant_id or not self.user_id:
            raise ValueError("onemem: tenant_id and user_id are required")
        if not is_uuid(self.tenant_id) or not is_uuid(self.user_id):
            raise ValueError("onemem: tenant_id and user_id must be UUIDs")
        if not AGENT_RE.match(self.agent_id):
            raise ValueError(f"onemem: agent_id {self.agent_id!r} does not match {AGENT_RE.pattern}")
        if not ADAPTER_RE.match(self.adapter) or len(self.adapter) > 64:
            raise ValueError(f"onemem: adapter {self.adapter!r} must be <host>/<surface>")

    def session_id(self, host_session_id: str) -> str:
        """The hub session id for a host session id."""
        if not host_session_id:
            raise ValueError("onemem: a session id is required")
        return session_uuid(self.tenant_id, self.user_id, self.agent_id, host_session_id)

    def stamp(self, event: Event) -> Event:
        """Fill identity and provenance in place and return the event.

        Values the event already carries are kept: the hub, not the client,
        decides whether they match the credential.
        """
        host_session = event.session_id
        event.tenant_id = event.tenant_id or self.tenant_id
        event.user_id = event.user_id or self.user_id
        event.agent_id = event.agent_id or self.agent_id
        if event.provenance is None:
            event.provenance = EventProvenance(adapter=self.adapter, adapter_version=self.adapter_version or None)
        if host_session and not is_uuid(host_session):
            event.session_id = self.session_id(host_session)
            if not event.provenance.host_session_id:
                event.provenance.host_session_id = host_session
        if event.session and event.session.parent_session_id and not is_uuid(event.session.parent_session_id):
            event.session.parent_session_id = self.session_id(event.session.parent_session_id)
        return event
