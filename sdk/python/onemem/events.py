"""Small constructors for the events most callers send.

They exist so a caller never has to remember which block a kind requires:

    client.remember([session_start("s-1", cwd="/repo"), turn("s-1", "user", "hi")])
"""

from __future__ import annotations

import json
from typing import Any, Sequence

from .types import (
    KIND_DECISION,
    KIND_NOTE,
    KIND_SESSION_END,
    KIND_SESSION_START,
    KIND_TOOL_CALL,
    KIND_TOOL_RESULT,
    KIND_TURN,
    ROLE_ASSISTANT,
    ROLE_USER,
    Compaction,
    Decision,
    Event,
    Note,
    Session,
    Tool,
)


def session_start(
    session_id: str,
    *,
    source: str = "startup",
    parent_session_id: str | None = None,
    cwd: str | None = None,
    model: str | None = None,
    **kwargs: Any,
) -> Event:
    """Open a session. ``source="fork"`` requires the parent's hub session id."""
    if source == "fork" and not parent_session_id:
        raise ValueError("onemem: a fork session_start requires parent_session_id")
    body = Session(source=source, parent_session_id=parent_session_id, cwd=cwd, model=model)
    return Event(kind=KIND_SESSION_START, session_id=session_id, session=body, **kwargs)


def session_end(session_id: str, *, reason: str = "other", **kwargs: Any) -> Event:
    return Event(kind=KIND_SESSION_END, session_id=session_id, session=Session(reason=reason), **kwargs)


def turn(session_id: str, role: str, content: str, **kwargs: Any) -> Event:
    if role not in (ROLE_USER, ROLE_ASSISTANT):
        raise ValueError("onemem: turn role must be user or assistant")
    return Event(kind=KIND_TURN, session_id=session_id, role=role, content=content, **kwargs)


UNKNOWN_TOOL_NAME = "unknown"


def normalize_tool_input(value: Any) -> dict[str, Any] | None:
    """Coerce a host tool input to the object Event v1 requires.

    Mirrors Go ``adapter.ToolInput``: an object is kept, a JSON string holding
    an object is decoded, anything else is wrapped as ``{"raw": value}``, and
    ``None`` or an empty string means no input.
    """
    if value is None or value == "":
        return None
    if isinstance(value, dict):
        return value
    if isinstance(value, str):
        try:
            decoded = json.loads(value)
        except ValueError:
            return {"raw": value}
        if isinstance(decoded, dict):
            return decoded
        return {"raw": value}
    return {"raw": value}


def tool_call(session_id: str, call_id: str, name: str, tool_input: Any = None, **kwargs: Any) -> Event:
    if not call_id:
        raise ValueError("onemem: tool_call requires a call_id")
    tool = Tool(call_id=call_id, name=name or UNKNOWN_TOOL_NAME, input=normalize_tool_input(tool_input))
    return Event(kind=KIND_TOOL_CALL, session_id=session_id, tool=tool, **kwargs)


def tool_result(
    session_id: str,
    call_id: str,
    *,
    name: str = "",
    ok: bool = True,
    content: str = "",
    error: str | None = None,
    duration_ms: int | None = None,
    caused_by: str | None = None,
    **kwargs: Any,
) -> Event:
    """A tool result. The hub requires a name and, when ``ok`` is False, an error."""
    if not call_id:
        raise ValueError("onemem: tool_result requires a call_id")
    if not ok and not error:
        error = content or "tool failed"
    tool = Tool(call_id=call_id, name=name or UNKNOWN_TOOL_NAME, ok=ok, error=error, duration_ms=duration_ms)
    return Event(
        kind=KIND_TOOL_RESULT,
        session_id=session_id,
        tool=tool,
        content=content,
        caused_by=caused_by,
        **kwargs,
    )


def note(session_id: str, content: str, *, tags: Sequence[str] | None = None, **kwargs: Any) -> Event:
    return Event(kind=KIND_NOTE, session_id=session_id, content=content, note=Note(tags=list(tags or [])), **kwargs)


def lesson(session_id: str, statement: str, *, mistake: str = "", guard: str = "", **kwargs: Any) -> Event:
    """A note about something that went wrong and what prevents it next time."""
    if not (mistake.strip() or guard.strip()):
        raise ValueError("onemem: a lesson requires a mistake or a guard")
    extra = {**kwargs.pop("extra", {}), "x-exp.lesson": {"mistake": mistake, "guard": guard}}
    return note(session_id, statement, extra=extra, **kwargs)


def decision(
    session_id: str,
    statement: str,
    *,
    status: str = "proposed",
    rationale: str | None = None,
    alternatives: Sequence[str] | None = None,
    **kwargs: Any,
) -> Event:
    body = Decision(status=status, rationale=rationale, alternatives=list(alternatives or []))
    return Event(kind=KIND_DECISION, session_id=session_id, content=statement, decision=body, **kwargs)


def compaction_pre(session_id: str, *, covered_to_seq: int, tokens_before: int = 0, **kwargs: Any) -> Event:
    body = Compaction(
        phase="pre",
        capture="synchronous",
        trigger="unknown",
        covered_from_seq=0,
        covered_to_seq=covered_to_seq,
        tokens_before=tokens_before,
    )
    return Event(kind="compaction", session_id=session_id, compaction=body, **kwargs)


def compaction_post(session_id: str, summary: str, *, tokens_after: int = 0, **kwargs: Any) -> Event:
    body = Compaction(phase="post", capture="posthoc", summary=summary, tokens_after=tokens_after)
    return Event(kind="compaction", session_id=session_id, compaction=body, content=summary, **kwargs)
