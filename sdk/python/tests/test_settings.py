"""The connections of a server that the program runs."""

from __future__ import annotations

import json

import pytest

from onemem import ChatModel, EmbeddingModel, Milvus, OneMem, PgVector, Qdrant, RerankModel, Settings


def test_every_connection_becomes_the_environment_of_the_server():
    assert PgVector().env() == {"ONEMEM_VECTOR_BACKEND": "pgvector"}
    assert Qdrant("http://q:6333", "k", timeout=0.5).env() == {
        "ONEMEM_VECTOR_BACKEND": "qdrant",
        "ONEMEM_VECTOR_URL": "http://q:6333",
        "ONEMEM_VECTOR_API_KEY": "k",
        "ONEMEM_VECTOR_TIMEOUT": "500ms",
    }
    assert Milvus("http://m:19530").env() == {"ONEMEM_VECTOR_BACKEND": "milvus", "ONEMEM_VECTOR_URL": "http://m:19530"}

    chat = ChatModel("http://llm/v1", "qwen", "k", headers={"X-Org": "a"}, timeout=60, temperature=0.0, extra_body={"a": {"b": False}})
    env = chat.env()
    assert json.loads(env.pop("ONEMEM_LLM_HEADERS")) == {"X-Org": "a"}
    assert json.loads(env.pop("ONEMEM_LLM_EXTRA_BODY")) == {"a": {"b": False}}
    assert env == {
        "ONEMEM_LLM_BASE_URL": "http://llm/v1",
        "ONEMEM_LLM_MODEL": "qwen",
        "ONEMEM_LLM_API_KEY": "k",
        "ONEMEM_LLM_TIMEOUT_MS": "60000",
        "ONEMEM_LLM_TEMPERATURE": "0.0",
    }
    assert EmbeddingModel("http://e", "bge", dim=768, format="batch", query_prefix="query: ", send_dimensions=False).env() == {
        "ONEMEM_EMBEDDING_BASE_URL": "http://e",
        "ONEMEM_EMBEDDING_MODEL": "bge",
        "ONEMEM_EMBEDDING_DIM": "768",
        "ONEMEM_EMBEDDING_FORMAT": "batch",
        "ONEMEM_EMBEDDING_QUERY_PREFIX": "query: ",
        "ONEMEM_EMBEDDING_SEND_DIMENSIONS": "false",
    }
    assert RerankModel("http://r", "bge-reranker", format="tei").env() == {
        "ONEMEM_RERANK_BASE_URL": "http://r",
        "ONEMEM_RERANK_MODEL": "bge-reranker",
        "ONEMEM_RERANK_FORMAT": "tei",
    }


@pytest.mark.parametrize(
    "settings",
    [
        Qdrant("http://q", "hidden-key"),
        ChatModel("http://l", "m", "hidden-key"),
        EmbeddingModel("http://e", "m", "hidden-key", dim=8),
        RerankModel("http://r", "m", "hidden-key"),
    ],
)
def test_a_printed_connection_hides_its_key(settings):
    assert isinstance(settings, Settings)
    assert "hidden-key" not in repr(settings)


def test_an_object_replaces_the_inherited_variables_of_its_kind(monkeypatch, tmp_path):
    monkeypatch.setenv("ONEMEM_EMBEDDING_FORMAT", "batch")
    monkeypatch.setenv("ONEMEM_LLM_MODEL", "inherited")
    monkeypatch.setenv("ONEMEM_ADMIN_DB_URL", "postgres://elsewhere/other")
    memory = OneMem.__new__(OneMem)
    memory._users, memory.data_dir, memory._db_url = False, tmp_path, "postgres://here/db"
    env = memory._environment(None, True, {"ONEMEM_EMBEDDING_": EmbeddingModel("http://e", "m", dim=8), "ONEMEM_LLM_": None})
    assert "ONEMEM_EMBEDDING_FORMAT" not in env and env["ONEMEM_EMBEDDING_MODEL"] == "m"
    assert env["ONEMEM_LLM_MODEL"] == "inherited"
    assert "ONEMEM_ADMIN_DB_URL" not in env and env["ONEMEM_DB_URL"] == "postgres://here/db"
