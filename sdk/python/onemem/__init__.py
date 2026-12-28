"""OneMem Python client.

    from onemem import OneMem, OneMemClient, session_start, turn

    # A remote hub:
    with OneMemClient("http://127.0.0.1:8080", token="om_...", tenant_id=T, user_id=U) as hub:
        hub.remember([session_start("thread-1"), turn("thread-1", "user", "deploy on Friday")])
        print(hub.recall("deploy", include_context=True).context.rendered)

    # A server run by your program, from the onemem binary:
    with OneMem(db_url="postgresql://...", users=True) as memory:
        memory.for_user("alice").retain("I prefer short answers.")

``Client`` is the raw wire client and ``AsyncClient`` its asyncio twin; ``OneMemClient``
stamps identity and provenance. ``onemem.langchain`` plugs memory into a LangChain agent.
"""

from .async_client import AsyncClient
from .background import BackgroundWriter
from .client import DEFAULT_TIMEOUT, Client
from .embedded import EMBEDDED_SERVICE_ID, EMBEDDED_TENANT_ID, EMBEDDED_USER_ID, EmbeddedHubError, OneMem, find_binary
from .identity import Identity
from .ids import deterministic_id, is_uuid, session_uuid, uuid7
from .onemem_client import AsyncOneMemClient, OneMemClient
from .redact import redact, redact_event
from .settings import ChatModel, EmbeddingModel, Milvus, PgVector, Qdrant, RerankModel, Settings
from .errors import APIError, code_of, is_not_found
from .events import (
    compaction_post,
    compaction_pre,
    decision,
    lesson,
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
    CompactionJob,
    ContextBlock,
    Decision,
    Event,
    EventProvenance,
    EventRange,
    Filters,
    ForgetResult,
    ForgetSelector,
    Habit,
    LinkedFact,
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
    "AsyncClient",
    "AsyncOneMemClient",
    "BackgroundWriter",
    "ChatModel",
    "Client",
    "EMBEDDED_SERVICE_ID",
    "EMBEDDED_TENANT_ID",
    "EMBEDDED_USER_ID",
    "EmbeddedHubError",
    "EmbeddingModel",
    "EventProvenance",
    "Identity",
    "Milvus",
    "OneMem",
    "OneMemClient",
    "PgVector",
    "Qdrant",
    "RerankModel",
    "Settings",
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
    "CompactionJob",
    "ContextBlock",
    "DEFAULT_TIMEOUT",
    "Decision",
    "Event",
    "EventRange",
    "Filters",
    "ForgetResult",
    "ForgetSelector",
    "Habit",
    "LinkedFact",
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
    "lesson",
    "is_not_found",
    "note",
    "session_end",
    "session_start",
    "tool_call",
    "tool_result",
    "turn",
]

__version__ = "0.1.0"
