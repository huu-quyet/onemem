from __future__ import annotations

import asyncio
import inspect

import pytest

from onemem import APIError, AsyncClient, Client, code_of


def test_both_clients_send_the_same_requests(hub):
    calls = [
        ("retain", (), {"messages": [{"id": "m", "role": "user", "content": "hi"}], "session_id": "s", "turn_id": "t", "entities": [{"kind": "tool_usage", "id": "x"}]}),
        ("recall", ("q",), {"kinds": ["habit"], "scope_key": "prj_0123456789abcdef", "include_context": True, "turn_id": "t", "run_id": "r"}),
        ("forget", (), {"query": "secret", "dry_run": False}),
        ("compact", ("s-1",), {"mode": "summary"}),
        ("compaction_job", ("cmp_1",), {}),
        ("explore", ("Atlas",), {"depth": 3, "limit": 5}),
        ("habits", (), {"kind": "tool_usage", "min_count": 2}),
        ("feedback", ("t-1", "wrong"), {"item_ids": ["i-1"]}),
    ]
    blocking = Client(hub.url, "om_t").for_user(42)
    for name, args, kwargs in calls:
        getattr(blocking, name)(*args, **kwargs)
    sent = [(r.method, r.path, r.body, r.headers["x-onemem-user"]) for r in hub.recorded]
    hub.recorded.clear()

    async def run():
        async with AsyncClient(hub.url, "om_t") as client:
            for name, args, kwargs in calls:
                await getattr(client.for_user(42), name)(*args, **kwargs)

    asyncio.run(run())
    assert [(r.method, r.path, r.body, r.headers["x-onemem-user"]) for r in hub.recorded] == sent
    assert (sent[1][2]["turn_id"], sent[1][2]["run_id"]) == ("t", "r")
    assert sent[2][2] == {"selector": {"query": "secret"}, "reason": "", "dry_run": False}


def test_async_errors_carry_the_hub_code(hub):
    hub.respond("/v1/recall", 403, {"error": {"code": "insufficient_scope", "message": "no"}})

    async def run():
        async with AsyncClient(hub.url, "t") as client:
            await client.recall("x")

    with pytest.raises(APIError) as info:
        asyncio.run(run())
    assert code_of(info.value) == "insufficient_scope"


def test_for_user_does_not_change_the_client_it_came_from(hub):
    client = Client(hub.url, "t")
    client.for_user("a").recall("x")
    with client.for_user("b") as derived:
        derived.recall("x")
    client.recall("x")  # closing a derived client leaves the pool open
    assert [r.headers.get("x-onemem-user") for r in hub.recorded] == ["a", "b", None]
    for bad in ("", "a b", "é", "x" * 201):
        with pytest.raises(ValueError):
            client.for_user(bad)


def test_groups_go_with_the_user_they_were_given_for(hub):
    client = Client(hub.url, "t")
    alice = client.for_user("alice", groups=["/1/ORG1", "/1/ORG1/TEAM"])
    alice.with_timeout(3).recall("x")
    asyncio.run(alice.asyncio().recall("x"))
    AsyncClient(hub.url, "t").for_user("alice", groups=["/2"]).blocking().recall("x")
    alice.for_user("bob").recall("x")
    client.recall("x")
    sent = [r.headers.get("x-onemem-groups") for r in hub.recorded]
    assert sent == ["/1/ORG1 /1/ORG1/TEAM", "/1/ORG1 /1/ORG1/TEAM", "/2", None, None]
    for bad in (["ok", "a b"], [""], "/1/ORG1"):
        with pytest.raises(ValueError):
            client.for_user("alice", groups=bad)


def test_methods_keep_their_signature_and_docs(hub):
    for client in (Client, AsyncClient):
        assert list(inspect.signature(client.recall).parameters)[:3] == ["self", "query", "kinds"]
        assert "match" in client.recall.__doc__
    assert list(inspect.signature(Client(hub.url).recall).parameters)[0] == "query"
