"""The Python SDK against a real hub.

The hub is the real ``onemem`` binary, started by :class:`onemem.OneMem` in
embedded mode on a free loopback port. The binary is ``$ONEMEM_BIN`` or is
built from this checkout with ``go build``; without Go, or without a PostgreSQL
server in ``$ONEMEM_TEST_PG_DSN``, the module is skipped. Every test gets its own
thread ids, because they share one database.
"""

from __future__ import annotations

import asyncio
import os
import uuid

import pytest

from hub_binary import REPO
from onemem import (
    EMBEDDED_TENANT_ID,
    EMBEDDED_USER_ID,
    APIError,
    AsyncClient,
    BackgroundWriter,
    OneMem,
    code_of,
    is_not_found,
    note,
    session_start,
    session_uuid,
    tool_call,
    tool_result,
    turn,
)

# The database outlives a test run, so the thread ids must not repeat.
RUN = uuid.uuid4().hex[:8]
THREAD_A = f"thread-a-{RUN}"
THREAD_RETAIN = f"thread-retain-{RUN}"


@pytest.fixture()
def hub(onemem_binary, tmp_path):
    with OneMem(
        db_url=os.environ["ONEMEM_TEST_PG_DSN"], binary=onemem_binary, data_dir=tmp_path / "hub", inherit_hub_env=False
    ) as running:
        yield running


def export(hub) -> list[dict]:
    return list(hub.client.export_records())


def events_of(records: list[dict], session_id: str) -> list[dict]:
    evs = [r["event"] for r in records if r.get("type") == "event" and r["event"]["session_id"] == session_id]
    return sorted(evs, key=lambda e: e["seq"])


def test_onemem_client_round_trip(hub):
    client = hub.client
    events = [
        session_start(THREAD_A),
        turn(THREAD_A, "user", "we deploy on Fridays at 4pm", turn_id="t-1", run_id="r-1"),
        tool_call(THREAD_A, "call-1", "bash", "go test ./..."),
        tool_result(THREAD_A, "call-1", name="bash", ok=False, content="exit 1"),
        note(THREAD_A, "the release checklist lives in docs/release.md", tags=["release"]),
    ]
    receipt = client.remember(events)
    assert not receipt.rejected, receipt.rejected
    assert len(receipt.accepted) == len(events)

    again = client.remember(events)
    assert len(again.duplicates) == len(events) and not again.accepted

    sid = session_uuid(EMBEDDED_TENANT_ID, EMBEDDED_USER_ID, "python-sdk", THREAD_A)
    stored = events_of(export(hub), sid)
    assert [e["kind"] for e in stored] == ["session_start", "turn", "tool_call", "tool_result", "note"]
    assert (stored[1]["turn_id"], stored[1]["run_id"]) == ("t-1", "r-1")
    assert stored[2]["tool"]["input"] == {"raw": "go test ./..."}
    assert all(e["provenance"]["host_session_id"] == THREAD_A for e in stored)

    hits = client.recall("release checklist", kinds=["fact"])
    assert any("release checklist" in item.content for item in hits.items)

    with pytest.raises(APIError) as info:
        client.profile()
    assert is_not_found(info.value)

    preview = client.forget(event_ids=[events[1].event_id])
    assert preview.tombstones in (0, 1)  # dry run reports, never deletes
    done = client.forget(event_ids=[events[1].event_id], dry_run=False, reason="sdk test")
    assert done.tombstones == 1


def test_wrong_identity_is_refused_by_the_hub(hub):
    from onemem import OneMemClient

    other = OneMemClient(hub.url, tenant_id="11111111-1111-1111-1111-111111111111", user_id=EMBEDDED_USER_ID)
    with pytest.raises(APIError) as info:
        other.remember([session_start(f"thread-x-{RUN}")])
    assert info.value.status in (403, 422), info.value
    other.close()


def test_event_of_an_unstarted_session_is_refused(hub):
    # The hub keeps a session's events behind its session_start, which is why
    # the observer holds capture until a start was durable.
    with pytest.raises(APIError) as info:
        hub.client.remember([turn(f"never-started-{RUN}", "user", "hello")])
    assert code_of(info.value) == "session_mismatch"


def test_retain_lands_in_the_sdk_session_and_is_recalled(hub):
    receipt = hub.client.retain(
        messages=[{"id": "m-1", "role": "user", "content": "the billing service deploys on Fridays"}],
        session_id=THREAD_RETAIN,
        turn_id="t-1",
        run_id="r-1",
    )
    # The hub derives the same session UUID the SDK computes for this agent.
    assert receipt.session_id == session_uuid(EMBEDDED_TENANT_ID, EMBEDDED_USER_ID, hub.client.identity.agent_id, THREAD_RETAIN)
    assert len(receipt.accepted) == 2
    hits = hub.client.recall("billing Fridays", session_id=THREAD_RETAIN, turn_id="t-1", run_id="r-1")
    assert any("Fridays" in item.content for item in hits.items)


def test_habits_count_turns_and_reach_the_context(hub):
    kind = f"collaborator_{RUN}"
    lan = {"kind": kind, "type": "user", "id": "42", "name": "Lan"}
    for turn_id in ("h-1", "h-1", "h-2"):  # h-1 is retried
        hub.client.retain("please follow up", session_id=f"thread-habit-{RUN}", turn_id=turn_id, entities=[lan])
    (habit,) = hub.client.habits(kind=kind)
    assert (habit.id, habit.name, habit.count) == ("42", "Lan", 2)
    assert hub.client.habits(kind=kind, min_count=3) == []
    result = hub.client.recall("who helps?", kinds=["habit"], include_context=True)
    assert "Lan" in result.context.rendered


def test_feedback_names_the_recall_and_its_items(hub):
    hub.client.retain("the archive bucket lives in Hanoi", session_id=f"thread-feedback-{RUN}")
    result = hub.client.recall("archive bucket Hanoi")
    hub.client.feedback(result.trace_id, "useful", item_ids=[result.items[0].id])
    hub.client.feedback(result.trace_id, "irrelevant")
    with pytest.raises(APIError):
        hub.client.feedback(result.trace_id, "useful", item_ids=["not-returned"])


def test_async_client_and_background_writer_against_the_hub(hub):
    async def run():
        async with AsyncClient(hub.url) as client:
            writer = BackgroundWriter(client)
            assert writer.retain("the invoice service is written in Kotlin", session_id=f"thread-async-{RUN}")
            assert await asyncio.to_thread(writer.close)
            result = await client.recall("invoice Kotlin")
            assert any("Kotlin" in item.content for item in result.items)
            # An embedded hub has no service principal, so it refuses to act for a user.
            with pytest.raises(APIError) as info:
                await client.for_user("42").recall("invoice")
            assert code_of(info.value) == "insufficient_scope"

    asyncio.run(run())


def test_the_quick_start_of_the_readme_runs(hub, capsys):
    readme = (REPO / "sdk/python/README.md").read_text(encoding="utf-8")
    code = readme.split("## Client", 1)[1].split("```python\n", 1)[1].split("```", 1)[0]
    for placeholder, value in {
        "http://127.0.0.1:8080": hub.url,
        "om_...": "",
        "<tenant uuid>": EMBEDDED_TENANT_ID,
        "<user uuid>": EMBEDDED_USER_ID,
        '"s-1"': f'"readme-{RUN}"',
    }.items():
        assert placeholder in code
        code = code.replace(placeholder, value)
    exec(compile(code, "README.md", "exec"), {})
    assert "we deploy on Fridays" in capsys.readouterr().out


def test_agents_that_share_a_uuid_thread_do_not_conflict(hub):
    pytest.importorskip("langchain")
    from onemem.langchain import OneMemMiddleware

    thread = str(uuid.uuid4())
    sessions = set()
    for agent_id in ("planner", "writer"):
        memory = OneMemMiddleware(hub.client, agent_id=agent_id, single_user=True)
        receipt = hub.client.retain("hello", agent_id=agent_id, session_id=memory._session(thread))
        assert receipt.accepted
        sessions.add(receipt.session_id)
    assert len(sessions) == 2


def test_explore_answers_and_checks_its_input(hub):
    assert hub.client.explore("a name that nobody stored") == []
    for wrong in ({"about": " "}, {"about": "x", "depth": 4}, {"about": "x", "limit": 51}, {"about": "x", "scope_key": "mine"}):
        with pytest.raises(APIError) as info:
            hub.client.explore(**wrong)
        assert info.value.code == "invalid_request"


def test_a_recall_of_the_middleware_is_listed_under_the_session_of_its_turn(hub):
    pytest.importorskip("langchain")
    from langchain.agents import create_agent
    from langchain_core.language_models.fake_chat_models import GenericFakeChatModel
    from langchain_core.messages import AIMessage, HumanMessage

    from onemem.langchain import OneMemMiddleware, Turn

    thread = f"thread-listed-{RUN}"
    memory = OneMemMiddleware(
        hub.client, agent_id="planner", single_user=True, recall_timeout=10,
        identify=lambda runtime: Turn(session=thread),
    )
    agent = create_agent(GenericFakeChatModel(messages=iter([AIMessage("noted")])), middleware=[memory])
    agent.invoke({"messages": [HumanMessage("we deploy on Fridays")]})
    assert memory.writer.flush(timeout=30)

    sid = session_uuid(EMBEDDED_TENANT_ID, EMBEDDED_USER_ID, "planner", thread)
    assert events_of(export(hub), sid), "the turn is not stored in this session"
    listed = hub.client._http.get("/v1/recalls", params={"session_id": sid})  # no method lists traces
    assert [r["agent_id"] for r in listed.json()["recalls"]] == ["planner"]
