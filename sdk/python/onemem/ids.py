"""Identifiers shared with the Go side of OneMem.

``deterministic_id`` is byte-for-byte the Go ``event.DeterministicID``: the same
UUIDv5 namespace and the same NUL-joined parts, so a Python host and a Go
adapter derive the same id for the same host object and a retry is a duplicate
on the hub, never a second event.
"""

from __future__ import annotations

import os
import re
import time
import uuid

# Fixed forever in internal/domain/event/uuid.go; changing it breaks dedupe keys.
EVENT_NAMESPACE = uuid.UUID("5f0c9a52-3b7e-4d61-9c8a-2e4b6d8f0a13")

_UUID_RE = re.compile(r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")


def uuid7() -> str:
    """Return a time-ordered UUIDv7 (RFC 9562).

    Python before 3.14 has no ``uuid.uuid7``; this follows the RFC layout: 48
    bits of Unix milliseconds, version 7, 74 random bits, variant 10.
    """
    ms = time.time_ns() // 1_000_000
    rand = int.from_bytes(os.urandom(10), "big")
    value = (ms & ((1 << 48) - 1)) << 80
    value |= 0x7 << 76
    value |= ((rand >> 62) & 0xFFF) << 64
    value |= 0b10 << 62
    value |= rand & ((1 << 62) - 1)
    return str(uuid.UUID(int=value))


def deterministic_id(*parts: str) -> str:
    """Stable UUIDv5 from host parts, identical to Go ``event.DeterministicID``."""
    return str(uuid.uuid5(EVENT_NAMESPACE, "\x00".join(parts)))


def is_uuid(value: str) -> bool:
    return bool(value) and bool(_UUID_RE.match(value))


def session_uuid(tenant_id: str, user_id: str, agent_id: str, host_session_id: str) -> str:
    """Hub session id for a host session.

    The hub keys a session by (tenant, user, agent, host_session_id) and refuses a
    session_start whose id differs from the stored one, so the id must be a
    pure function of that key. A host session id that is already a UUID is
    used as is.
    """
    if is_uuid(host_session_id):
        return host_session_id.lower()
    return deterministic_id("session", tenant_id, user_id, agent_id, host_session_id)
