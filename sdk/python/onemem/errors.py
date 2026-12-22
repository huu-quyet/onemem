"""Typed errors raised by the OneMem client."""

from __future__ import annotations

from typing import Any


class APIError(Exception):
    """A failure returned by the hub, or a failure reaching it.

    ``code`` is the hub's error code when the hub answered (``insufficient_scope``,
    ``seq_conflict``, ...) and a client-side code otherwise (``hub_unreachable``,
    ``decode_failed``). Callers should branch on the code, not on the message.
    """

    def __init__(
        self,
        status: int,
        code: str,
        message: str,
        request_id: str | None = None,
        details: Any = None,
    ) -> None:
        super().__init__(f"hub {status} {code}: {message}" if status else f"{code}: {message}")
        self.status = status
        self.code = code
        self.message = message
        self.request_id = request_id
        self.details = details

    def __str__(self) -> str:  # pragma: no cover - inherited formatting is enough
        return super().__str__()


def code_of(err: BaseException) -> str:
    """Return the hub error code carried by ``err``, if any."""
    return getattr(err, "code", "")


def is_not_found(err: BaseException) -> bool:
    """True for ``not_found`` and the specific ``*_not_found`` codes (``profile_not_found``)."""
    code = code_of(err)
    return code == "not_found" or code.endswith("_not_found")
