"""The hub's operations as data, shared by the blocking and the async client.

Each function checks its arguments and returns a :class:`Call`: what to send and
how to read the answer. Neither client describes a request itself, so the two
cannot drift apart.
"""

from __future__ import annotations

import uuid
from dataclasses import dataclass
from typing import Any, Callable, Generic, Mapping, Sequence, TypeVar
from urllib.parse import quote

from .errors import APIError
from .types import (
    CompactionJob,
    CompactResult,
    Event,
    Filters,
    ForgetResult,
    ForgetSelector,
    Habit,
    LinkedFact,
    Profile,
    RecallResponse,
    Receipt,
    RetainReceipt,
)

T = TypeVar("T")

REPLAY = {"X-OneMem-Replay": "true"}


@dataclass(slots=True)
class Call(Generic[T]):
    method: str
    path: str
    decode: Callable[[dict[str, Any]], T]
    json: Any = None
    params: Mapping[str, str] | None = None
    headers: Mapping[str, str] | None = None


def remember(events: Sequence[Event | Mapping[str, Any]], *, replay: bool = False) -> Call[Receipt]:
    """Append events. A resend of known event ids is reported as a duplicate."""
    body = {"events": [ev.to_dict() if isinstance(ev, Event) else dict(ev) for ev in events]}
    return Call("POST", "/v1/events", Receipt.from_dict, json=body, headers=REPLAY if replay else None)


def retain(
    content: str | None = None,
    *,
    messages: Sequence[Mapping[str, Any]] | None = None,
    session_id: str | None = None,
    agent_id: str | None = None,
    turn_id: str | None = None,
    run_id: str | None = None,
    parent_run_id: str | None = None,
    entities: Sequence[Mapping[str, Any]] | None = None,
    metadata: Mapping[str, Any] | None = None,
    replay: bool = False,
) -> Call[RetainReceipt]:
    """Store plain messages through ``POST /v1/memories``.

    The hub builds the event envelopes, so any agent loop can call this
    after a model turn: ``hub.retain(messages=[{"role": "user", "content": q},
    {"role": "assistant", "content": a}], session_id="thread-1")``. A message
    ``id`` makes a repeated call idempotent; one without gets a new id. Send ``content`` or ``messages``.
    ``turn_id``, ``run_id`` and ``parent_run_id`` are your own ids for the user
    request and the agent execution; they group the messages in the timeline.
    ``entities`` are what the turn really worked with, as
    ``{"kind": "collaborator", "type": "user", "id": "42", "name": "Lan"}``; they
    are counted once per ``turn_id`` and feed ``habits``.
    """
    if (content is None) == (messages is None):
        raise ValueError("onemem: pass content or messages, not both")
    if messages is None:
        messages = [{"role": "user", "content": content}]
    # With an id on every message, sending this call again cannot store it twice.
    body: dict[str, Any] = {"messages": [{**m, "id": m.get("id") or str(uuid.uuid4())} for m in messages]}
    body.update(
        _given(session_id=session_id, agent_id=agent_id, turn_id=turn_id, run_id=run_id, parent_run_id=parent_run_id)
    )
    if entities:
        body["entities"] = [dict(e) for e in entities]
    if metadata:
        body["metadata"] = dict(metadata)
    return Call("POST", "/v1/memories", RetainReceipt.from_dict, json=body, headers=REPLAY if replay else None)


def recall(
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
    scope_key: str | None = None,
    turn_id: str | None = None,
    run_id: str | None = None,
) -> Call[RecallResponse]:
    """Return the memories that match ``query``.

    ``kinds`` defaults to facts, the profile, lessons and the decisions in force; name
    ``habit``, ``skill`` or ``procedure`` to get those too. ``include_context`` also
    returns a block of text ready for a prompt. ``turn_id`` and ``run_id`` are the ids
    you give ``retain`` for this turn; they show what the turn was answered with and
    do not change the answer.
    """
    body: dict[str, Any] = {"query": query, **_given(turn_id=turn_id, run_id=run_id)}
    if scope := _given(agent_id=agent_id, session_id=session_id, scope_key=scope_key):
        body["scope"] = scope
    if kinds:
        body["kinds"] = list(kinds)
    if top_k is not None:
        body["top_k"] = top_k
    if budget_tokens is not None:
        body["budget_tokens"] = budget_tokens
    if include_context:
        body["include_context"] = True
    if filters := Filters(min_confidence=min_confidence, valid_at=valid_at, tags=list(tags or [])).to_dict():
        body["filters"] = filters
    return Call("POST", "/v1/recall", RecallResponse.from_dict, json=body)


def forget(
    selector: ForgetSelector | None = None,
    *,
    event_ids: Sequence[str] | None = None,
    fact_ids: Sequence[str] | None = None,
    session_id: str | None = None,
    query: str | None = None,
    before: str | None = None,
    reason: str = "",
    dry_run: bool | None = True,
) -> Call[ForgetResult]:
    """Forget memory by exactly one selector.

    It only previews, for every selector, unless ``dry_run`` is False.
    """
    sel = selector or ForgetSelector(
        event_ids=list(event_ids or []), fact_ids=list(fact_ids or []), session_id=session_id, query=query, before=before
    )
    if not sel.to_dict():
        raise ValueError("onemem: forget needs event_ids, fact_ids, session_id, query or before")
    body = {"selector": sel.to_dict(), "reason": reason, "dry_run": dry_run is not False}
    return Call("POST", "/v1/forget", ForgetResult.from_dict, json=body)


def compact(session_id: str, *, target_tokens: int = 0, mode: str = "") -> Call[CompactResult]:
    """Summarize or truncate a session. ``mode`` is ``summary`` or ``truncate``.

    A hub that summarizes with a model answers before it is done: the result then
    has a ``job_id`` for ``compaction_job`` and no summary yet.
    """
    body: dict[str, Any] = {"session_id": session_id}
    if target_tokens:
        body["target_tokens"] = target_tokens
    if mode:
        body["mode"] = mode
    return Call("POST", "/v1/compact", CompactResult.from_dict, json=body)


def compaction_job(job_id: str) -> Call[CompactionJob]:
    """Read a compaction that ``compact`` left running (GET /v1/compact/jobs/{id}).

    Poll until ``status`` is ``done`` or ``failed``. The hub keeps a finished job for
    some minutes; :func:`onemem.is_not_found` is True for the error of an unknown one.
    """
    return Call("GET", f"/v1/compact/jobs/{quote(job_id, safe='')}", CompactionJob.from_dict)


def profile(agent_id: str | None = None) -> Call[Profile]:
    """Return the active profile (GET /v1/profile).

    Raises ``APIError`` with code ``profile_not_found`` when the user has none;
    :func:`onemem.is_not_found` is True for it.
    """

    def decode(raw: dict[str, Any]) -> Profile:
        body = raw.get("profile")
        if not isinstance(body, dict):
            raise APIError(200, "decode_failed", "profile response has no profile object", raw.get("request_id"))
        return Profile.from_dict(body, raw.get("request_id"))

    return Call("GET", "/v1/profile", decode, params=_given(agent_id=agent_id) or None)


def explore(
    about: str,
    *,
    depth: int | None = None,
    limit: int | None = None,
    min_confidence: float | None = None,
    valid_at: str | None = None,
    scope_key: str | None = None,
) -> Call[list[LinkedFact]]:
    """Follow the connections between facts (POST /v1/explore).

    Starts at the names in ``about`` and looks up to ``depth`` facts away (1 to 3, 2 by
    default). The nearest facts come first.
    """
    values = {
        "depth": depth, "limit": limit, "min_confidence": min_confidence, "valid_at": valid_at, "scope_key": scope_key,
    }
    body = {"about": about, **{k: v for k, v in values.items() if v is not None}}
    return Call("POST", "/v1/explore", lambda raw: [LinkedFact.from_dict(f) for f in raw.get("facts") or []], json=body)


def habits(
    *,
    kind: str | None = None,
    type: str | None = None,
    agent_id: str | None = None,
    scope_key: str | None = None,
    since: str | None = None,
    min_count: int | None = None,
    limit: int | None = None,
) -> Call[list[Habit]]:
    """Return how many turns the user worked with each entity (GET /v1/habits).

    The most used come first within each kind, and ``limit`` applies per kind.
    Use the counts to order your own candidates.
    """
    values = {
        "kind": kind, "type": type, "agent_id": agent_id, "scope_key": scope_key,
        "since": since, "min_count": min_count, "limit": limit,
    }
    params = {k: str(v) for k, v in values.items() if v is not None}
    return Call(
        "GET", "/v1/habits", lambda raw: [Habit.from_dict(h) for h in raw.get("habits") or []], params=params or None
    )


def feedback(trace_id: str, verdict: str, *, item_ids: Sequence[str] | None = None) -> Call[None]:
    """Judge what a recall returned (POST /v1/feedback).

    ``verdict`` is ``useful``, ``irrelevant``, ``wrong`` or ``outdated``. Without
    ``item_ids`` it judges the whole answer. A second verdict replaces the first.
    """
    body: dict[str, Any] = {"trace_id": trace_id, "verdict": verdict}
    if item_ids is not None:
        if not item_ids:
            raise ValueError("onemem: item_ids is empty; leave it out to judge the whole answer")
        body["item_ids"] = list(item_ids)
    return Call("POST", "/v1/feedback", lambda raw: None, json=body)


def _given(**values: str | None) -> dict[str, str]:
    return {k: v for k, v in values.items() if v}
