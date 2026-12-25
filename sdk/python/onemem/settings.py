"""What a server run by :class:`onemem.OneMem` connects to.

Each class is one connection. ``OneMem`` turns it into the environment of the
server, which does the work: this package needs no vector database client.

    OneMem(
        db_url="postgresql://owner:...@db/onemem",
        vectors=Qdrant("http://qdrant:6333", api_key="..."),
        llm=ChatModel("https://models.example.com/v1", "qwen", api_key="..."),
        embedding=EmbeddingModel("https://models.example.com/v1", "bge-m3", dim=1024),
    )

Your own class works as well: give it a method ``env()`` that returns ``ONEMEM_*``
variables.
"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from typing import Any, Mapping, Protocol, runtime_checkable


@runtime_checkable
class Settings(Protocol):
    """Anything that can say how the server reaches it."""

    def env(self) -> Mapping[str, str]:
        """The ``ONEMEM_*`` variables of this connection."""


def _env(prefix: str, values: Mapping[str, Any]) -> dict[str, str]:
    env = {}
    for name, value in values.items():
        if value is None or value == "" or value == {}:
            continue
        if isinstance(value, bool):
            value = "true" if value else "false"
        elif isinstance(value, Mapping):
            value = json.dumps(value)
        env[prefix + name] = str(value)
    return env


def _ms(seconds: float | None) -> int | None:
    return None if seconds is None else round(seconds * 1000)


@dataclass(frozen=True)
class PgVector:
    """Vector search in PostgreSQL itself, the default."""

    def env(self) -> dict[str, str]:
        return {"ONEMEM_VECTOR_BACKEND": "pgvector"}


@dataclass(frozen=True)
class _VectorIndex:
    url: str
    api_key: str = field(default="", repr=False)
    collection_prefix: str = ""
    timeout: float | None = None

    _backend = ""

    def env(self) -> dict[str, str]:
        return {
            "ONEMEM_VECTOR_BACKEND": self._backend,
            **_env(
                "ONEMEM_VECTOR_",
                {
                    "URL": self.url,
                    "API_KEY": self.api_key,
                    "COLLECTION_PREFIX": self.collection_prefix,
                    "TIMEOUT": f"{_ms(self.timeout)}ms" if self.timeout else None,
                },
            ),
        }


@dataclass(frozen=True)
class Qdrant(_VectorIndex):
    """A copy of the fact vectors in Qdrant, through its HTTP port."""

    _backend = "qdrant"


@dataclass(frozen=True)
class Milvus(_VectorIndex):
    """A copy of the fact vectors in Milvus. ``api_key`` is a token or ``user:password``."""

    _backend = "milvus"


@dataclass(frozen=True)
class _Model:
    base_url: str
    model: str
    api_key: str = field(default="", repr=False)
    #: The header that carries the key as it is. Empty means ``Authorization: Bearer``.
    auth_header: str = ""
    #: Sent with every request, for a gateway. Not a place for a key.
    headers: Mapping[str, str] = field(default_factory=dict)
    timeout: float | None = None

    _prefix = ""

    def _values(self) -> dict[str, Any]:
        return {}

    def env(self) -> dict[str, str]:
        common = {
            "BASE_URL": self.base_url,
            "MODEL": self.model,
            "API_KEY": self.api_key,
            "AUTH_HEADER": self.auth_header,
            "HEADERS": dict(self.headers),
            "TIMEOUT_MS": _ms(self.timeout),
        }
        return _env(self._prefix, {**common, **self._values()})


@dataclass(frozen=True)
class ChatModel(_Model):
    """An OpenAI-compatible chat model, for facts, summaries and query rewriting."""

    max_tokens: int | None = None
    temperature: float | None = None
    max_retries: int | None = None
    #: Merged into every request body, for switches of one server.
    extra_body: Mapping[str, Any] = field(default_factory=dict)

    _prefix = "ONEMEM_LLM_"

    def _values(self) -> dict[str, Any]:
        return {
            "MAX_TOKENS": self.max_tokens,
            "TEMPERATURE": self.temperature,
            "MAX_RETRIES": self.max_retries,
            "EXTRA_BODY": dict(self.extra_body),
        }


@dataclass(frozen=True, kw_only=True)
class EmbeddingModel(_Model):
    """An embedding model. ``dim`` is the width of its vectors.

    A new database is set to this model and width. One that already holds vectors of
    another model is left alone and ``OneMem`` raises, because changing it deletes them.
    """

    dim: int
    #: ``openai``, or ``batch`` for a route that takes a list of texts.
    format: str = ""
    path: str = ""
    max_batch: int | None = None
    max_retries: int | None = None
    #: The longest wait for the vector of a query, in seconds, at most 5.
    query_timeout: float | None = None
    query_prefix: str = ""
    document_prefix: str = ""
    send_dimensions: bool | None = None

    _prefix = "ONEMEM_EMBEDDING_"

    def _values(self) -> dict[str, Any]:
        return {
            "DIM": self.dim,
            "FORMAT": self.format,
            "PATH": self.path,
            "MAX_BATCH": self.max_batch,
            "MAX_RETRIES": self.max_retries,
            "QUERY_TIMEOUT_MS": _ms(self.query_timeout),
            "QUERY_PREFIX": self.query_prefix,
            "DOCUMENT_PREFIX": self.document_prefix,
            "SEND_DIMENSIONS": self.send_dimensions,
        }


@dataclass(frozen=True)
class RerankModel(_Model):
    """A rerank model. The policy decides whether recall uses it."""

    #: ``cohere`` or ``tei``.
    format: str = ""
    path: str = ""

    _prefix = "ONEMEM_RERANK_"

    def _values(self) -> dict[str, Any]:
        return {"FORMAT": self.format, "PATH": self.path}
