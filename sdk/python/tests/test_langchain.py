from __future__ import annotations

import asyncio
import re
import time
from dataclasses import dataclass

import pytest

pytest.importorskip("langchain.agents.middleware")

from langchain.agents import create_agent  # noqa: E402
from langchain_core.language_models.fake_chat_models import GenericFakeChatModel  # noqa: E402
from langchain_core.messages import AIMessage, HumanMessage  # noqa: E402
from langchain_core.tools import tool  # noqa: E402

from onemem import AsyncClient, Client, OneMemClient, session_uuid  # noqa: E402
from onemem.langchain import OneMemMiddleware, Turn  # noqa: E402


@dataclass
class Context:
    user_id: str = ""
    session_id: str = ""
    groups: tuple = ()


class Model(GenericFakeChatModel):
    seen: list = []

    def bind_tools(self, tools, **kwargs):
        return self

    def _generate(self, messages, *args, **kwargs):
        self.seen.append(messages)
        return super()._generate(messages, *args, **kwargs)


@tool
def lookup(name: str) -> str:
    """Look a person up."""
    return f"{name} is on leave"


def build(memory):
    model = Model(
        messages=iter([
            AIMessage("", tool_calls=[{"name": "lookup", "args": {"name": "Lan"}, "id": "c1"}]),
            AIMessage("Lan is on leave, ask Minh."),
        ]),
        seen=[],
    )
    return model, create_agent(model, tools=[lookup], middleware=[memory], context_schema=Context, system_prompt="Be brief.")


def remembering(hub):
    hub.respond("/v1/recall", 200, {"items": [], "context": {"rendered": "Minh covers for Lan", "tokens": 5, "blocks": []}})


QUESTION = {"messages": [HumanMessage("who can help?", id="q1")]}


@pytest.mark.parametrize("client", [Client, AsyncClient])
@pytest.mark.parametrize("use_async", [False, True])
def test_a_turn_recalls_once_and_is_stored(hub, client, use_async):
    remembering(hub)
    memory = OneMemMiddleware(
        client(hub.url, "t"), agent_id="tasks",
        entities=lambda state, runtime: [{"kind": "tool_usage", "id": "lookup"}],
    )
    model, agent = build(memory)
    context = Context("42", "chat-1")
    if use_async:
        result = asyncio.run(agent.ainvoke(QUESTION, context=context))
    else:
        result = agent.invoke(QUESTION, context=context)

    (recall,) = hub.calls("/v1/recall")  # one recall for two model calls
    assert recall.headers["x-onemem-user"] == "42" and recall.body["query"] == "who can help?"
    for messages in model.seen:
        assert messages[0].content == "Be brief."
        assert "Minh covers for Lan" in messages[1].content and messages[1].content.endswith("who can help?")
    assert result["messages"][0].content == "who can help?"  # the state does not keep the memory

    assert memory.writer.flush(timeout=5)
    (stored,) = hub.calls("/v1/memories")
    assert stored.headers["x-onemem-user"] == "42"
    assert [(m["role"], m["content"]) for m in stored.body["messages"]] == [
        ("user", "who can help?"), ("assistant", "Lan is on leave, ask Minh."),
    ]
    assert stored.body["session_id"] == "chat-1" and stored.body["turn_id"] == "q1" and stored.body["agent_id"] == "tasks"
    assert stored.body["entities"] == [{"kind": "tool_usage", "id": "lookup"}]


@pytest.mark.parametrize("use_async", [False, True])
@pytest.mark.parametrize("name", ["turn-7", "lượt 7", None])  # an id the hub takes, one it refuses, none
def test_a_recall_carries_the_ids_of_the_stored_turn(hub, use_async, name):
    remembering(hub)
    run = name and f"run of {name}"
    memory = OneMemMiddleware(Client(hub.url, "t"), identify=lambda runtime: Turn(user="42", session="chat-1", turn=name, run=run))
    _, agent = build(memory)
    if use_async:
        asyncio.run(agent.ainvoke(QUESTION, context=Context()))
    else:
        agent.invoke(QUESTION, context=Context())
    assert memory.writer.flush(timeout=5)
    (recall,), (stored,) = hub.calls("/v1/recall"), hub.calls("/v1/memories")
    assert recall.body["turn_id"] == stored.body["turn_id"]
    assert recall.body.get("run_id") == stored.body.get("run_id")
    assert ("run_id" in recall.body) == (run is not None)
    ids = [recall.body[k] for k in ("turn_id", "run_id") if k in recall.body]
    assert all(re.fullmatch(r"[A-Za-z0-9._:/-]{1,128}", i) for i in ids)
    if name != "lượt 7":
        assert recall.body["turn_id"] == (name or "q1")


def test_a_turn_without_a_user_has_no_memory(hub):
    remembering(hub)
    memory = OneMemMiddleware(Client(hub.url, "t"))
    _, agent = build(memory)
    agent.invoke(QUESTION, context=Context())
    memory.writer.flush(timeout=5)
    assert hub.recorded == []


def test_a_personal_token_needs_no_user(hub):
    remembering(hub)
    memory = OneMemMiddleware(Client(hub.url, "t"), single_user=True)
    _, agent = build(memory)
    agent.invoke(QUESTION, context=Context())
    memory.writer.flush(timeout=5)
    assert {r.path for r in hub.recorded} == {"/v1/recall", "/v1/memories"}
    assert all("x-onemem-user" not in r.headers for r in hub.recorded)


@pytest.mark.parametrize("use_async", [False, True])
def test_the_agent_answers_when_the_hub_does_not(use_async):
    import socket

    with socket.socket() as silent:  # accepts and never answers
        silent.bind(("127.0.0.1", 0))
        silent.listen()
        memory = OneMemMiddleware(Client(f"http://127.0.0.1:{silent.getsockname()[1]}", "t"), recall_timeout=0.2)
        _, agent = build(memory)
        started = time.monotonic()
        if use_async:
            result = asyncio.run(agent.ainvoke(QUESTION, context=Context("42")))
        else:
            result = agent.invoke(QUESTION, context=Context("42"))
        assert time.monotonic() - started < 2
        assert result["messages"][-1].content == "Lan is on leave, ask Minh."
        memory.writer.close(timeout=0)


def test_the_groups_of_the_runtime_context_go_with_the_recall(hub):
    remembering(hub)
    memory = OneMemMiddleware(Client(hub.url, "t"))
    for groups in (("/1/ORG1", "/1/ORG1/TEAM"), "/1/ORG1", ()):
        _, agent = build(memory)
        agent.invoke(QUESTION, context=Context("42", groups=groups))
    sent = [r.headers.get("x-onemem-groups") for r in hub.calls("/v1/recall")]
    assert sent == ["/1/ORG1 /1/ORG1/TEAM", "/1/ORG1", None]
    memory.writer.close(timeout=5)


def broken(runtime):
    raise KeyError("user")


@pytest.mark.parametrize("use_async", [False, True])
@pytest.mark.parametrize("identify", [broken, lambda runtime: None])
def test_a_broken_identify_does_not_break_the_turn(hub, use_async, identify):
    remembering(hub)
    memory = OneMemMiddleware(Client(hub.url, "t"), identify=identify)
    _, agent = build(memory)
    if use_async:
        result = asyncio.run(agent.ainvoke(QUESTION, context=Context("42")))
    else:
        result = agent.invoke(QUESTION, context=Context("42"))
    assert result["messages"][-1].content == "Lan is on leave, ask Minh."
    memory.writer.flush(timeout=5)
    assert hub.recorded == []


def test_agents_that_share_a_uuid_thread_write_to_their_own_sessions(hub):
    remembering(hub)
    thread = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c66"
    for agent_id in ("planner", "writer"):
        memory = OneMemMiddleware(Client(hub.url, "t"), agent_id=agent_id)
        _, agent = build(memory)
        agent.invoke(QUESTION, context=Context("42", thread))
        assert memory.writer.flush(timeout=5)
    assert [r.body["session_id"] for r in hub.calls("/v1/memories")] == [f"planner:{thread}", f"writer:{thread}"]


def ask(memory, context, use_async):
    _, agent = build(memory)
    if use_async:
        return asyncio.run(agent.ainvoke(QUESTION, context=context))
    return agent.invoke(QUESTION, context=context)


@pytest.mark.parametrize("use_async", [False, True])
@pytest.mark.parametrize("thread", ["chat-1", "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c66"])
def test_a_recall_names_the_session_as_the_write_does(hub, use_async, thread):
    remembering(hub)
    memory = OneMemMiddleware(Client(hub.url, "t"), agent_id="planner")
    ask(memory, Context("42", thread), use_async)
    assert memory.writer.flush(timeout=5)
    (recall,), (stored,) = hub.calls("/v1/recall"), hub.calls("/v1/memories")
    assert recall.body["scope"]["session_id"] == stored.body["session_id"]


TENANT, USER = "00000000-0000-0000-0000-000000000001", "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"


@pytest.mark.parametrize("use_async", [False, True])
def test_a_client_that_knows_its_user_recalls_with_the_session_uuid(hub, use_async):
    remembering(hub)
    client = OneMemClient(hub.url, "t", tenant_id=TENANT, user_id=USER)
    memory = OneMemMiddleware(client, agent_id="planner", single_user=True)  # not the client's agent id
    ask(memory, Context(session_id="chat-1"), use_async)
    (recall,) = hub.calls("/v1/recall")
    assert recall.body["scope"]["session_id"] == session_uuid(TENANT, USER, "planner", "chat-1")
    memory.writer.close(timeout=5)


@pytest.mark.parametrize("use_async", [False, True])
def test_a_recall_for_a_user_names_the_session_as_the_write_does(hub, use_async):
    remembering(hub)
    memory = OneMemMiddleware(OneMemClient(hub.url, "t", tenant_id=TENANT, user_id=USER))
    ask(memory, Context("42", "chat-1"), use_async)
    assert memory.writer.flush(timeout=5)
    (recall,), (stored,) = hub.calls("/v1/recall"), hub.calls("/v1/memories")
    assert recall.headers["x-onemem-user"] == "42"
    for field in ("session_id", "agent_id"):
        assert recall.body["scope"][field] == stored.body[field]
    memory.writer.close(timeout=5)
