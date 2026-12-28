"""Request and response types for the OneMem wire protocol.

The types mirror the JSON in ``api/openapi.yaml``. They are plain dataclasses so
they stay usable without a validation framework: build them, call the client,
read the fields.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import Any

from .ids import uuid7

ZERO_BRANCH_ID = "00000000-0000-0000-0000-000000000000"

# Event kinds accepted by the hub.
KIND_SESSION_START = "session_start"
KIND_SESSION_END = "session_end"
KIND_TURN = "turn"
KIND_TOOL_CALL = "tool_call"
KIND_TOOL_RESULT = "tool_result"
KIND_COMPACTION = "compaction"
KIND_NOTE = "note"
KIND_DECISION = "decision"

ROLE_USER = "user"
ROLE_ASSISTANT = "assistant"


def _uuid7() -> str:
    return uuid7()


def _now() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def _clean(value: Any) -> Any:
    """Drop None values so the hub never sees nulls it did not ask for."""
    if isinstance(value, dict):
        return {k: _clean(v) for k, v in value.items() if v is not None}
    if isinstance(value, list):
        return [_clean(v) for v in value]
    return value


@dataclass(slots=True)
class Tool:
    call_id: str
    name: str = ""
    input: Any = None
    ok: bool | None = None
    error: str | None = None
    duration_ms: int | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "call_id": self.call_id,
                "name": self.name,
                "input": self.input,
                "ok": self.ok,
                "error": self.error,
                "duration_ms": self.duration_ms,
            }
        )


@dataclass(slots=True)
class Session:
    source: str | None = None
    reason: str | None = None
    cwd: str | None = None
    model: str | None = None
    parent_session_id: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "source": self.source,
                "reason": self.reason,
                "cwd": self.cwd,
                "model": self.model,
                "parent_session_id": self.parent_session_id,
            }
        )


@dataclass(slots=True)
class Compaction:
    phase: str
    actor: str = "host"
    trigger: str = "unknown"
    capture: str = "posthoc"
    strategy: str = "host"
    summary: str | None = None
    covered_from_seq: int | None = None
    covered_to_seq: int | None = None
    tokens_before: int | None = None
    tokens_after: int | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "phase": self.phase,
                "actor": self.actor,
                "trigger": self.trigger,
                "capture": self.capture,
                "strategy": self.strategy,
                "summary": self.summary,
                "covered_from_seq": self.covered_from_seq,
                "covered_to_seq": self.covered_to_seq,
                "tokens_before": self.tokens_before,
                "tokens_after": self.tokens_after,
            }
        )


@dataclass(slots=True)
class Note:
    tags: list[str] = field(default_factory=list)
    visibility: str = "private"
    expires_at: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean({"tags": self.tags, "visibility": self.visibility, "expires_at": self.expires_at})


@dataclass(slots=True)
class Decision:
    status: str = "proposed"
    rationale: str | None = None
    alternatives: list[str] = field(default_factory=list)
    scope: str | None = None
    supersedes_event_id: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "status": self.status,
                "rationale": self.rationale,
                "alternatives": self.alternatives,
                "scope": self.scope,
                "supersedes_event_id": self.supersedes_event_id,
            }
        )


@dataclass(slots=True)
class EventProvenance:
    """Where an event came from. ``adapter`` is ``<host>/<surface>``, e.g. ``python/sdk``."""

    adapter: str
    adapter_version: str | None = None
    host_version: str | None = None
    host_event_id: str | None = None
    host_session_id: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "adapter": self.adapter,
                "adapter_version": self.adapter_version,
                "host_version": self.host_version,
                "host_event_id": self.host_event_id,
                "host_session_id": self.host_session_id,
            }
        )


@dataclass(slots=True)
class Event:
    """One v1 event envelope.

    The hub requires ``tenant_id``, ``user_id``, ``agent_id`` and ``provenance``
    and rejects an event whose identity disagrees with the credential. A plain
    :class:`onemem.Client` sends what the event carries; :class:`OneMemClient`
    stamps the missing identity and provenance before sending.
    """

    kind: str
    session_id: str
    event_id: str = field(default_factory=_uuid7)
    content: str | None = None
    role: str | None = None
    tool: Tool | None = None
    session: Session | None = None
    compaction: Compaction | None = None
    note: Note | None = None
    decision: Decision | None = None
    caused_by: str | None = None
    turn_id: str | None = None
    run_id: str | None = None
    parent_run_id: str | None = None
    ts: str = field(default_factory=_now)
    tenant_id: str | None = None
    user_id: str | None = None
    agent_id: str | None = None
    branch_id: str = ZERO_BRANCH_ID
    provenance: EventProvenance | None = None
    extra: dict[str, Any] = field(default_factory=dict)

    def to_dict(self) -> dict[str, Any]:
        body: dict[str, Any] = {
            "schema_version": 1,
            "event_id": self.event_id,
            "tenant_id": self.tenant_id,
            "user_id": self.user_id,
            "agent_id": self.agent_id,
            "session_id": self.session_id,
            "branch_id": self.branch_id,
            "turn_id": self.turn_id,
            "run_id": self.run_id,
            "parent_run_id": self.parent_run_id,
            "ts": self.ts,
            "kind": self.kind,
            "role": self.role,
            "content": self.content,
            "tool": self.tool.to_dict() if self.tool else None,
            "session": self.session.to_dict() if self.session else None,
            "compaction": self.compaction.to_dict() if self.compaction else None,
            "note": self.note.to_dict() if self.note else None,
            "decision": self.decision.to_dict() if self.decision else None,
            "caused_by": self.caused_by,
            "provenance": self.provenance.to_dict() if self.provenance else None,
        }
        if self.extra:
            body["extra"] = self.extra
        return _clean(body)


@dataclass(slots=True)
class Accepted:
    event_id: str
    seq: int


@dataclass(slots=True)
class Rejected:
    index: int
    code: str
    message: str


@dataclass(slots=True)
class RetainReceipt:
    """Receipt of ``POST /v1/memories``; ``session_id`` is the hub session UUID."""

    session_id: str
    agent_id: str
    accepted: list[Accepted] = field(default_factory=list)
    duplicates: list[Accepted] = field(default_factory=list)
    rejected: list[Rejected] = field(default_factory=list)
    received_at: str | None = None
    request_id: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "RetainReceipt":
        base = Receipt.from_dict(raw)
        return cls(
            session_id=str(raw.get("session_id", "")),
            agent_id=str(raw.get("agent_id", "")),
            accepted=base.accepted,
            duplicates=base.duplicates,
            rejected=base.rejected,
            received_at=base.received_at,
            request_id=base.request_id,
        )


@dataclass(slots=True)
class Receipt:
    accepted: list[Accepted] = field(default_factory=list)
    duplicates: list[Accepted] = field(default_factory=list)
    rejected: list[Rejected] = field(default_factory=list)
    received_at: str | None = None
    request_id: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "Receipt":
        return cls(
            accepted=[Accepted(item["event_id"], int(item["seq"])) for item in raw.get("accepted") or []],
            duplicates=[Accepted(item["event_id"], int(item["seq"])) for item in raw.get("duplicates") or []],
            rejected=[
                Rejected(int(item.get("index", 0)), str(item.get("code", "")), str(item.get("message", "")))
                for item in raw.get("rejected") or []
            ],
            received_at=raw.get("received_at"),
            request_id=raw.get("request_id"),
        )


@dataclass(slots=True)
class Filters:
    min_confidence: float | None = None
    valid_at: str | None = None
    tags: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "min_confidence": self.min_confidence,
                "valid_at": self.valid_at,
                "tags": self.tags or None,
            }
        )


@dataclass(slots=True)
class Provenance:
    event_ids: list[str] = field(default_factory=list)


@dataclass(slots=True)
class RecallItem:
    id: str
    kind: str
    content: str
    score: float = 0.0
    confidence: float = 0.0
    valid_from: str | None = None
    valid_to: str | None = None
    tokens: int = 0
    event_ids: list[str] = field(default_factory=list)
    status: str | None = None  # decisions only

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "RecallItem":
        provenance = raw.get("provenance") or {}
        return cls(
            id=str(raw.get("id", "")),
            kind=str(raw.get("kind", "")),
            content=str(raw.get("content", "")),
            score=float(raw.get("score") or 0.0),
            confidence=float(raw.get("confidence") or 0.0),
            valid_from=raw.get("valid_from"),
            valid_to=raw.get("valid_to"),
            tokens=int(raw.get("tokens") or 0),
            event_ids=list(provenance.get("event_ids") or []),
            status=raw.get("status"),
        )


@dataclass(slots=True)
class ContextBlock:
    id: str
    tokens: int


@dataclass(slots=True)
class RecallContext:
    rendered: str = ""
    tokens: int = 0
    blocks: list[ContextBlock] = field(default_factory=list)

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "RecallContext":
        return cls(
            rendered=str(raw.get("rendered", "")),
            tokens=int(raw.get("tokens") or 0),
            blocks=[
                ContextBlock(str(b.get("id", "")), int(b.get("tokens") or 0))
                for b in raw.get("blocks") or []
            ],
        )


@dataclass(slots=True)
class RecallResponse:
    items: list[RecallItem] = field(default_factory=list)
    context: RecallContext | None = None
    degraded: Any = None
    request_id: str | None = None
    # The raw ``cache`` object; ``cache["hint"]`` marks where the stable prompt prefix ends.
    cache: dict[str, Any] = field(default_factory=dict)
    # Names this recall in ``feedback``; None when the hub keeps no traces.
    trace_id: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "RecallResponse":
        context = raw.get("context")
        cache = raw.get("cache")
        return cls(
            items=[RecallItem.from_dict(item) for item in raw.get("items") or []],
            context=RecallContext.from_dict(context) if context else None,
            degraded=raw.get("degraded"),
            request_id=raw.get("request_id"),
            cache=cache if isinstance(cache, dict) else {},
            trace_id=raw.get("trace_id"),
        )


@dataclass(slots=True)
class ForgetSelector:
    event_ids: list[str] = field(default_factory=list)
    fact_ids: list[str] = field(default_factory=list)
    session_id: str | None = None
    # Forgets what matches a text.
    query: str | None = None
    # RFC 3339. Forgets what was stored before this time.
    before: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return _clean(
            {
                "event_ids": self.event_ids or None,
                "fact_ids": self.fact_ids or None,
                "session_id": self.session_id or None,
                "query": self.query or None,
                "before": self.before or None,
            }
        )


@dataclass(slots=True)
class ForgetResult:
    receipt_id: str = ""
    tombstones: int = 0
    facts_closed: int = 0
    cache_purged: bool = False
    purge_pending: bool = False
    request_id: str | None = None
    # True when nothing was changed: the counts say what would be forgotten.
    dry_run: bool = False
    candidates: int = 0

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "ForgetResult":
        return cls(
            receipt_id=str(raw.get("receipt_id", "")),
            tombstones=int(raw.get("tombstones") or 0),
            facts_closed=int(raw.get("facts_closed") or 0),
            cache_purged=bool(raw.get("cache_purged")),
            purge_pending=bool(raw.get("purge_pending")),
            request_id=raw.get("request_id"),
            dry_run=bool(raw.get("dry_run")),
            candidates=int(raw.get("candidates") or 0),
        )


@dataclass(slots=True)
class EventRange:
    from_seq: int = 0
    to_seq: int = 0


@dataclass(slots=True)
class CompactResult:
    """The outcome of a compaction.

    With a ``job_id`` the compaction still runs in the background: ``status`` is
    ``running``, there is no summary yet, and ``compaction_job`` has the outcome.
    """

    summary: str = ""
    generation: int = 0
    tokens: int = 0
    strategy: str = ""
    degraded: list[str] = field(default_factory=list)
    event_range: EventRange | None = None
    request_id: str | None = None
    job_id: str | None = None
    status: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "CompactResult":
        rng = raw.get("event_range")
        return cls(
            summary=str(raw.get("summary") or ""),
            generation=int(raw.get("generation") or 0),
            tokens=int(raw.get("tokens") or 0),
            strategy=str(raw.get("strategy", "")),
            degraded=list(raw.get("degraded") or []),
            event_range=EventRange(int(rng.get("from_seq") or 0), int(rng.get("to_seq") or 0)) if rng else None,
            request_id=raw.get("request_id"),
            job_id=raw.get("job_id"),
            status=raw.get("status"),
        )


@dataclass(slots=True)
class CompactionJob:
    """A background compaction; ``status`` is ``running``, ``done`` or ``failed``."""

    job_id: str = ""
    session_id: str = ""
    status: str = ""
    created_at: str | None = None
    generation: int = 0
    tokens: int = 0
    strategy: str = ""
    model: str = ""
    prompt_version: str = ""
    degraded: list[str] = field(default_factory=list)
    error: str | None = None
    request_id: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "CompactionJob":
        return cls(
            job_id=str(raw.get("job_id", "")),
            session_id=str(raw.get("session_id", "")),
            status=str(raw.get("status", "")),
            created_at=raw.get("created_at"),
            generation=int(raw.get("generation") or 0),
            tokens=int(raw.get("tokens") or 0),
            strategy=str(raw.get("strategy") or ""),
            model=str(raw.get("model") or ""),
            prompt_version=str(raw.get("prompt_version") or ""),
            degraded=list(raw.get("degraded") or []),
            error=raw.get("error"),
            request_id=raw.get("request_id"),
        )


@dataclass(slots=True)
class LinkedFact:
    """A fact that ``explore`` reached. ``via`` is the name it was reached through."""

    id: str = ""
    kind: str = ""
    content: str = ""
    subject: str = ""
    relation: str = ""
    object: str = ""
    step: int = 0
    via: str = ""
    replaces: str = ""
    confidence: float = 0.0
    valid_from: str | None = None
    event_ids: list[str] = field(default_factory=list)

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "LinkedFact":
        text = {k: str(raw.get(k) or "") for k in ("id", "kind", "content", "subject", "relation", "object", "via", "replaces")}
        return cls(
            **text,
            step=int(raw.get("step") or 0),
            confidence=float(raw.get("confidence") or 0),
            valid_from=raw.get("valid_from"),
            event_ids=list(raw.get("event_ids") or []),
        )


@dataclass(slots=True)
class Habit:
    """An entity the user keeps working with; ``count`` is a number of turns."""

    kind: str = ""
    type: str = ""
    id: str = ""
    name: str = ""
    aliases: list[str] = field(default_factory=list)
    count: int = 0
    last_seen: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any]) -> "Habit":
        return cls(
            kind=str(raw.get("kind", "")),
            type=str(raw.get("type") or ""),
            id=str(raw.get("id", "")),
            name=str(raw.get("name", "")),
            aliases=list(raw.get("aliases") or []),
            count=int(raw.get("count") or 0),
            last_seen=raw.get("last_seen"),
        )


@dataclass(slots=True)
class Profile:
    id: str = ""
    version: int = 0
    rendered: str = ""
    token_count: int = 0
    source_event_ids: list[str] = field(default_factory=list)
    request_id: str | None = None
    content: dict[str, Any] = field(default_factory=dict)
    updated_at: str | None = None

    @classmethod
    def from_dict(cls, raw: dict[str, Any], request_id: str | None = None) -> "Profile":
        content = raw.get("content")
        return cls(
            id=str(raw.get("id", "")),
            version=int(raw.get("version") or 0),
            rendered=str(raw.get("rendered", "")),
            token_count=int(raw.get("token_count") or 0),
            source_event_ids=list(raw.get("source_event_ids") or []),
            request_id=request_id,
            content=content if isinstance(content, dict) else {},
            updated_at=raw.get("updated_at"),
        )
