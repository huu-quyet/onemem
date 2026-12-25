"""Client-side redaction.

The hub stores what it is sent and only refuses text that holds a secret, so
personal data has to be masked here, before it leaves the process.
"""

from __future__ import annotations

import copy
import re
from typing import Any, Iterable, Mapping

from .ids import is_uuid
from .types import Event

REDACTORS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("email", re.compile(r"[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}")),
    ("phone", re.compile(r"(?:\+?\d{1,3}[\s.\-]?)?\(?\d{2,4}\)?[\s.\-]\d{2,4}[\s.\-]\d{2,4}")),
    (
        "credential",
        re.compile(
            r"(sk-[A-Za-z0-9_\-]{16,}|ghp_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}"
            r"|eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+|-----BEGIN [A-Z ]*PRIVATE KEY-----)"
        ),
    ),
)
KNOWN = frozenset(name for name, _ in REDACTORS)

# The free text of an event. Ids and times stay as they are: a phone rule matches some of them.
_FREE_TEXT = (
    ("content",),
    ("tool", "input"),
    ("tool", "error"),
    ("compaction", "summary"),
    ("decision", "rationale"),
    ("decision", "alternatives"),
    ("extra",),
)
_ENTITIES_KEY = "x-exp.entities"


def redact(enabled: Iterable[str], text: str) -> str:
    """Replace each enabled pattern with ``[redacted:<name>]``."""
    want = {n.strip().lower() for n in enabled}
    if not text or not want:
        return text
    for name, pattern in REDACTORS:
        if name in want:
            text = pattern.sub(f"[redacted:{name}]", text)
    return text


def _redact_value(enabled: frozenset[str], value: Any) -> Any:
    if isinstance(value, str):
        return value if is_uuid(value) else redact(enabled, value)
    if isinstance(value, dict):
        return {
            k: redact_entities(enabled, v) if k == _ENTITIES_KEY and isinstance(v, (list, tuple)) else _redact_value(enabled, v)
            for k, v in value.items()
        }
    if isinstance(value, (list, tuple)):
        return [_redact_value(enabled, v) for v in value]
    return value


def redact_entities(enabled: Iterable[str], entities: Iterable[Any]) -> list[Any]:
    """Redact the names of entities. Their ids stay: they say who or what was counted."""
    return [
        {k: redact(enabled, v) if k in ("name", "alias") and isinstance(v, str) else v for k, v in e.items()}
        if isinstance(e, Mapping) else e
        for e in entities
    ]


def redact_metadata(enabled: Iterable[str], metadata: Mapping[str, Any]) -> dict[str, Any]:
    """A redacted copy of the metadata of ``retain``, which the hub keeps in ``extra``."""
    return _redact_value(frozenset(enabled), dict(metadata))


def redact_event(enabled: Iterable[str], event: Event) -> Event:
    """Redact every free-text field of ``event`` in place and return it.

    Covers content, tool input and error, the compaction summary, the rationale and
    alternatives of a decision, and the strings in ``extra``.
    """
    _redact_fields(enabled, event)
    return event


def redact_event_dict(enabled: Iterable[str], event: Mapping[str, Any]) -> dict[str, Any]:
    """:func:`redact_event` for an event in wire form. Returns a copy."""
    body = copy.deepcopy(dict(event))
    _redact_fields(enabled, body)
    return body


def _redact_fields(enabled: Iterable[str], event: Any) -> None:
    want = frozenset(n.strip().lower() for n in enabled)
    if not want:
        return
    unknown = want - KNOWN
    if unknown:
        raise ValueError(f"onemem: unknown redaction rules {sorted(unknown)} (known: {sorted(KNOWN)})")
    for *blocks, name in _FREE_TEXT:
        holder = event
        for block in blocks:
            holder = _get(holder, block)
        value = _redact_value(want, _get(holder, name))
        if not value:
            continue
        if isinstance(holder, dict):
            holder[name] = value
        else:
            setattr(holder, name, value)


def _get(holder: Any, name: str) -> Any:
    return holder.get(name) if isinstance(holder, dict) else getattr(holder, name, None)
