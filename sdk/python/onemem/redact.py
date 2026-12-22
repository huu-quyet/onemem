"""Client-side redaction, the same rules as Go ``internal/adapter/redact.go``.

The hub redacts again at ingest; this pass keeps secrets out of anything the
host writes locally and out of the request body.
"""

from __future__ import annotations

import re
from typing import Any, Iterable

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
        return redact(enabled, value)
    if isinstance(value, dict):
        return {k: _redact_value(enabled, v) for k, v in value.items()}
    if isinstance(value, list):
        return [_redact_value(enabled, v) for v in value]
    return value


def redact_event(enabled: Iterable[str], event: Event) -> Event:
    """Redact every free-text field of ``event`` in place and return it.

    Covers content, tool input strings, tool error, and the compaction summary.
    """
    want = frozenset(n.strip().lower() for n in enabled)
    if not want:
        return event
    unknown = want - KNOWN
    if unknown:
        raise ValueError(f"onemem: unknown redaction rules {sorted(unknown)} (known: {sorted(KNOWN)})")
    if event.content:
        event.content = redact(want, event.content)
    if event.tool:
        if event.tool.input is not None:
            event.tool.input = _redact_value(want, event.tool.input)
        if event.tool.error:
            event.tool.error = redact(want, event.tool.error)
    if event.compaction and event.compaction.summary:
        event.compaction.summary = redact(want, event.compaction.summary)
    return event
