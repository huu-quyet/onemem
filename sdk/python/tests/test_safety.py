"""What must hold when the hub, the network or the caller does something unexpected."""

from __future__ import annotations

import asyncio
import socket
import threading
import time

import pytest

from onemem import (
    APIError,
    AsyncClient,
    BackgroundWriter,
    Client,
    OneMemClient,
    code_of,
    decision,
    note,
    session_start,
    turn,
)
from onemem import _transport

TENANT = "00000000-0000-0000-0000-000000000001"
USER = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
SESSION = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c66"
MAIL = "dev@example.com"


def bound(hub, **kwargs) -> OneMemClient:
    return OneMemClient(hub.url, "t", tenant_id=TENANT, user_id=USER, **{"redact": ["email"], **kwargs})


def call(client, name, *args, **kwargs):
    """Call a method of a blocking or an asyncio client."""
    result = getattr(client, name)(*args, **kwargs)
    if not isinstance(client, AsyncClient):
        return result

    async def run():
        try:
            return await result
        finally:
            await client.aclose()

    return asyncio.run(run())


# -- answers that are no success ------------------------------------------


@pytest.mark.parametrize("kind", [Client, AsyncClient])
@pytest.mark.parametrize(
    "status,body,code",
    [
        (302, b"", "http_error"),
        (307, {"accepted": []}, "http_error"),
        (304, b"", "http_error"),
        (200, b"", "decode_failed"),
        (204, b"", "decode_failed"),
        (200, [], "decode_failed"),
        (200, None, "decode_failed"),
        (200, b"<html>", "decode_failed"),
    ],
)
def test_only_an_object_with_status_2xx_is_an_answer(hub, kind, status, body, code):
    hub.respond("/v1/events", status, body, {"Location": "http://elsewhere.test/"} if status in (302, 307) else None)
    with pytest.raises(APIError) as info:
        call(kind(hub.url, "t"), "remember", [turn(SESSION, "user", "x")])
    assert (info.value.status, code_of(info.value)) == (status, code)
    if status in (302, 307):
        assert "elsewhere.test" in str(info.value)


def test_a_redirected_export_is_an_error(hub):
    hub.respond("/v1/export", 302, b"", {"Location": "/login"})
    with pytest.raises(APIError):
        list(Client(hub.url, "t").export_records())

    async def run():
        async with AsyncClient(hub.url, "t") as client:
            return [record async for record in client.export_records()]

    with pytest.raises(APIError):
        asyncio.run(run())


@pytest.mark.parametrize("kind", [Client, AsyncClient])
def test_a_body_over_the_limit_is_not_read_to_the_end(monkeypatch, kind):
    monkeypatch.setattr(_transport, "MAX_RESPONSE", 1 << 20)
    sent = []

    def serve():
        conn, _ = server.accept()
        with conn:
            conn.recv(65536)
            conn.sendall(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n")
            try:
                for _ in range(200):
                    conn.sendall(b"a" * (1 << 20))
                    sent.append(1)
            except OSError:
                pass  # the client hung up, as it should

    with socket.create_server(("127.0.0.1", 0)) as server:
        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        with pytest.raises(APIError) as info:
            call(kind(f"http://127.0.0.1:{server.getsockname()[1]}", timeout=10), "recall", "x")
        thread.join(10)
    assert code_of(info.value) == "response_too_large"
    assert len(sent) < 100


# -- messages have ids ------------------------------------------------------


@pytest.mark.parametrize("kind", [Client, AsyncClient])
def test_retain_gives_every_message_an_id(hub, kind):
    mine = [{"id": "m-1", "role": "user", "content": "a"}, {"role": "assistant", "content": "b"}]
    call(kind(hub.url, "t"), "retain", "hello")
    call(kind(hub.url, "t"), "retain", messages=mine)
    single, several = (r.body for r in hub.calls("/v1/memories"))
    assert single["messages"][0]["id"] and single["messages"][0]["content"] == "hello" and "content" not in single
    assert several["messages"][0]["id"] == "m-1" and several["messages"][1]["id"]
    assert "id" not in mine[1]


# -- redaction ---------------------------------------------------------------


def test_the_asyncio_and_the_background_client_keep_identity_and_redaction(hub):
    client = bound(hub, agent_id="my-agent").asyncio()

    async def run():
        async with client:
            await client.remember([turn("thread-1", "user", f"mail {MAIL}")])
            await client.retain(f"mail {MAIL}", metadata={"from": MAIL})

    asyncio.run(run())
    writer = BackgroundWriter(bound(hub, agent_id="my-agent").asyncio())
    writer.retain(f"mail {MAIL}")
    assert writer.close()
    assert len(hub.recorded) == 3
    assert MAIL not in str([r.body for r in hub.recorded])
    event = hub.calls("/v1/events")[0].body["events"][0]
    assert (event["tenant_id"], event["agent_id"]) == (TENANT, "my-agent")
    assert event["session_id"] == client.session_id("thread-1")
    assert {r.body["agent_id"] for r in hub.calls("/v1/memories")} == {"my-agent"}


def test_a_recall_query_is_redacted_like_what_is_stored(hub):
    bound(hub).recall("what did lan@example.com ask?")
    assert hub.calls("/v1/recall")[0].body["query"] == "what did [redacted:email] ask?"


def test_every_free_text_field_is_redacted_in_both_forms_of_an_event(hub):
    events = [
        decision(SESSION, f"ask {MAIL}", rationale=f"{MAIL} said so", alternatives=[f"skip {MAIL}"]),
        note(SESSION, "x", extra={"x-app.data": {"owner": MAIL, "all": [MAIL, 7]}, "x-app.ref": SESSION}),
    ]
    raw = [ev.to_dict() for ev in events]
    client = bound(hub, redact=["email", "phone"])
    client.remember(raw)
    client.remember(events)
    assert MAIL in str(raw), "the caller's dict must not change"
    for call_ in hub.calls("/v1/events"):
        first, second = call_.body["events"]
        assert MAIL not in str(call_.body)
        assert first["decision"]["rationale"] == "[redacted:email] said so"
        assert second["extra"] == {
            "x-app.data": {"owner": "[redacted:email]", "all": ["[redacted:email]", 7]}, "x-app.ref": SESSION,
        }
        for got, want in zip((first, second), raw):
            assert [got[k] for k in ("event_id", "session_id", "ts")] == [want[k] for k in ("event_id", "session_id", "ts")]


# -- acting for a user -------------------------------------------------------


@pytest.mark.parametrize("wire_form", [False, True])
def test_for_user_leaves_the_service_identity_out(hub, wire_form):
    events = [session_start(SESSION), turn(SESSION, "user", "hi")]
    if wire_form:
        events = [ev.to_dict() for ev in events]
    bound(hub, agent_id="my-agent").for_user(42).remember(events)
    (sent,) = hub.calls("/v1/events")
    assert sent.headers["x-onemem-user"] == "42"
    for event in sent.body["events"]:
        assert "tenant_id" not in event and "user_id" not in event
        assert event["agent_id"] == "my-agent" and event["session_id"] == SESSION


def test_for_user_refuses_a_session_name_it_cannot_map(hub):
    client = bound(hub).for_user(42)
    fork = session_start(SESSION, source="fork", parent_session_id="thread-0")
    for attempt in (
        lambda: client.remember([turn("thread-1", "user", "hi")]),
        lambda: client.remember([turn("thread-1", "user", "hi").to_dict()]),
        lambda: client.remember([fork]),
        lambda: client.remember([fork.to_dict()]),
        lambda: client.asyncio().session_id("thread-1"),
    ):
        with pytest.raises(ValueError, match="acting for a user"):
            attempt()
    assert hub.recorded == []
    client.recall("q", session_id=SESSION)
    client.retain("hi", session_id="thread-1")  # the hub maps it for the right user
    assert hub.calls("/v1/memories")[0].body["session_id"] == "thread-1"
    client.recall("q", session_id="thread-1")  # and on recall, under the same agent id
    scope = hub.calls("/v1/recall")[-1].body["scope"]
    assert scope == {"session_id": "thread-1", "agent_id": client.identity.agent_id}


# -- compaction --------------------------------------------------------------


@pytest.mark.parametrize("kind", [Client, AsyncClient])
def test_a_background_compaction_can_be_followed(hub, kind):
    hub.respond("/v1/compact", 202, {"job_id": "cmp_a/b", "status": "running", "strategy": "hub"})
    hub.respond("/v1/compact/jobs/cmp_a%2Fb", 200, {
        "job_id": "cmp_a/b", "session_id": SESSION, "status": "failed", "error": "model down", "degraded": None,
    })
    started = call(kind(hub.url, "t"), "compact", SESSION)
    assert (started.job_id, started.status, started.summary) == ("cmp_a/b", "running", "")
    job = call(kind(hub.url, "t"), "compaction_job", started.job_id)
    assert (job.status, job.error, job.session_id, job.degraded) == ("failed", "model down", SESSION, [])


# -- shutdown ----------------------------------------------------------------


def test_close_stops_the_thread_when_a_call_outlives_it():
    with socket.create_server(("127.0.0.1", 0)) as silent:  # accepts and never answers
        client = AsyncClient(f"http://127.0.0.1:{silent.getsockname()[1]}", timeout=0.6)
        writer = BackgroundWriter(client, max_pending=2)
        writer.retain("in flight")
        while writer._jobs.qsize():
            time.sleep(0.01)
        writer.retain("queued")
        writer.retain("queued")
        assert not writer.close(timeout=0.1)
        writer._thread.join(3)
        assert not writer._thread.is_alive()
        assert writer.dropped >= 2 and writer.pending == 0
        assert writer._client._http.is_closed
