"""OneMem Python client.

    from onemem import OneMem, OneMemClient, session_start, turn

    # A remote hub:
    with OneMemClient("http://127.0.0.1:8080", token="om_...", tenant_id=T, user_id=U) as hub:
        hub.remember([session_start("thread-1"), turn("thread-1", "user", "deploy on Friday")])
        print(hub.recall("deploy", include_context=True).context.rendered)

    # An embedded hub run from the onemem binary:
    with OneMem() as hub:
        hub.client.remember([...])

``Client`` is the raw wire client; ``OneMemClient`` stamps identity and provenance.
"""

from .client import DEFAULT_TIMEOUT, Client
from .embedded import EMBEDDED_TENANT_ID, EMBEDDED_USER_ID, EmbeddedHubError, OneMem, find_binary
from .identity import Identity
from .ids import deterministic_id, is_uuid, session_uuid, uuid7
from .onemem_client import OneMemClient
from .redact import redact, redact_event
from .errors import APIError, code_of, is_not_found
from .events import (
    compaction_post,
    compaction_pre,
    decision,
    normalize_tool_input,
    note,
    session_end,
    session_start,
    tool_call,
    tool_result,
    turn,
)
from .types import (
    Accepted,
    CompactResult,
    Compaction,
    ContextBlock,
    Decision,
    Event,
    EventProvenance,
    EventRange,
    Filters,
    ForgetResult,
    ForgetSelector,
    Note,
    Profile,
    RecallContext,
    RecallItem,
    RecallResponse,
    Receipt,
    Rejected,
    RetainReceipt,
    Session,
    Tool,
)

__all__ = [
    "APIError",
    "Accepted",
    "Client",
    "EMBEDDED_TENANT_ID",
    "EMBEDDED_USER_ID",
    "EmbeddedHubError",
    "EventProvenance",
    "Identity",
    "OneMem",
    "OneMemClient",
    "deterministic_id",
    "find_binary",
    "is_uuid",
    "normalize_tool_input",
    "redact",
    "redact_event",
    "session_uuid",
    "uuid7",
    "CompactResult",
    "Compaction",
    "ContextBlock",
    "DEFAULT_TIMEOUT",
    "Decision",
    "Event",
    "EventRange",
    "Filters",
    "ForgetResult",
    "ForgetSelector",
    "Note",
    "Profile",
    "RecallContext",
    "RecallItem",
    "RecallResponse",
    "Receipt",
    "Rejected",
    "RetainReceipt",
    "Session",
    "Tool",
    "code_of",
    "compaction_post",
    "compaction_pre",
    "decision",
    "is_not_found",
    "note",
    "session_end",
    "session_start",
    "tool_call",
    "tool_result",
    "turn",
]

__version__ = "0.1.0"
