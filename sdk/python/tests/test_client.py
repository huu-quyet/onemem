from __future__ import annotations

import pytest

import onemem
from onemem import APIError, Client, ForgetSelector, code_of
from onemem.events import lesson, session_start, tool_call, tool_result, turn


def test_remember_sends_bearer_token_and_events(hub):
    client = Client(hub.url, token="om_test")
    receipt = client.remember([session_start("s-1"), turn("s-1", "user", "deploy policy")])
    call = hub.calls("/v1/events")[0]
    assert call.headers["authorization"] == "Bearer om_test"
    assert [e["kind"] for e in call.body["events"]] == ["session_start", "turn"]
    assert call.body["events"][1]["role"] == "user"
    assert isinstance(receipt, onemem.Receipt)


def test_remember_replay_sets_header(hub):
    client = Client(hub.url, token="om_test")
    client.remember([turn("s-1", "user", "x")], replay=True)
    assert hub.calls("/v1/events")[0].headers["x-onemem-replay"] == "true"


def test_receipt_decodes_counts(hub):
    hub.respond("/v1/events", 200, {
        "accepted": [{"event_id": "e1", "seq": 1}],
        "duplicates": [{"event_id": "e0", "seq": 1}],
        "rejected": [{"index": 1, "code": "timestamp_skew", "message": "old"}],
        "request_id": "req-9",
    })
    receipt = Client(hub.url, token="t").remember([turn("s-1", "user", "x")])
    assert receipt.accepted[0].seq == 1
    assert receipt.duplicates[0].event_id == "e0"
    assert receipt.rejected[0].code == "timestamp_skew"
    assert receipt.request_id == "req-9"


def test_recall_decodes_items_and_context(hub):
    hub.respond("/v1/recall", 200, {
        "items": [{"id": "f1", "kind": "fact", "content": "deploys happen on Friday", "score": 0.9,
                   "provenance": {"event_ids": ["e1"]}, "tokens": 12}],
        "context": {"rendered": "- deploy Friday", "tokens": 4, "blocks": [{"id": "f1", "tokens": 4}]},
        "request_id": "req-2",
    })
    response = Client(hub.url, token="t").recall("deploy", kinds=["fact"], top_k=3, include_context=True)
    body = hub.calls("/v1/recall")[0].body
    assert body == {"query": "deploy", "kinds": ["fact"], "top_k": 3, "include_context": True}
    assert response.items[0].content == "deploys happen on Friday"
    assert response.items[0].event_ids == ["e1"]
    assert response.context.rendered == "- deploy Friday"


def test_error_carries_hub_code(hub):
    hub.respond("/v1/recall", 403, {"error": {"code": "insufficient_scope", "message": "missing scope memory.read"}})
    with pytest.raises(APIError) as info:
        Client(hub.url, token="t").recall("x")
    assert info.value.status == 403
    assert code_of(info.value) == "insufficient_scope"
    assert "memory.read" in str(info.value)


def test_unreachable_hub_raises_hub_unreachable():
    with pytest.raises(APIError) as info:
        Client("http://127.0.0.1:1", token="t", timeout=1).recall("x")
    assert code_of(info.value) == "hub_unreachable"
    assert info.value.status == 0


def test_forget_defaults_to_dry_run(hub):
    result = Client(hub.url, token="t").forget(ForgetSelector(fact_ids=["f1"]), reason="test")
    body = hub.calls("/v1/forget")[0].body
    assert body["dry_run"] is True
    assert body["selector"]["fact_ids"] == ["f1"]
    assert isinstance(result.tombstones, int)


@pytest.mark.parametrize(
    "selector",
    [{"event_ids": ["e"]}, {"fact_ids": ["f"]}, {"session_id": "s"}, {"query": "q"}, {"before": "2026-01-01T00:00:00Z"}],
)
def test_forget_previews_every_selector_unless_dry_run_is_false(hub, selector):
    hub.respond("/v1/forget", 200, {"receipt_id": "r", "tombstones": 0, "facts_closed": 1, "candidates": 3, "dry_run": True})
    client = Client(hub.url, token="t")
    result = client.forget(**selector)
    client.forget(**selector, dry_run=None)
    client.forget(**selector, dry_run=False)
    assert [r.body["dry_run"] for r in hub.calls("/v1/forget")] == [True, True, False]
    assert result.dry_run is True and result.candidates == 3


def test_forget_requires_a_selector(hub):
    with pytest.raises(ValueError):
        Client(hub.url, token="t").forget()


def test_compact_and_profile(hub):
    hub.respond("/v1/compact", 200, {"summary": "we chose PostgreSQL", "generation": 2, "degraded": ["summary_timeout"], "tokens": 120,
                                    "strategy": "host", "event_range": {"from_seq": 1, "to_seq": 8}})
    hub.respond("/v1/profile", 200, {"profile": {"id": "p1", "version": 3, "content": {"lang": "go"},
                                                "rendered": "profile text", "token_count": 20,
                                                "source_event_ids": ["e1"]}, "request_id": "req-3"})
    client = Client(hub.url, token="t")
    compacted = client.compact("s-1", target_tokens=120, mode="summary")
    assert compacted.generation == 2
    assert compacted.summary == "we chose PostgreSQL" and compacted.degraded == ["summary_timeout"]
    assert compacted.job_id is None
    assert compacted.event_range.to_seq == 8

    profile = client.profile()
    assert profile.rendered == "profile text"
    assert profile.version == 3 and profile.content == {"lang": "go"} and profile.source_event_ids == ["e1"]
    call = hub.calls("/v1/profile")[0]
    assert call.method == "GET"


def test_profile_missing_raises_not_found(hub):
    hub.respond("/v1/profile", 404, {"error": {"code": "profile_not_found", "message": "no active profile"}})
    with pytest.raises(APIError) as info:
        Client(hub.url, token="t").profile()
    assert code_of(info.value) == "profile_not_found"
    assert onemem.is_not_found(info.value)


def test_bad_base_url_is_rejected():
    with pytest.raises(ValueError):
        Client("127.0.0.1:8080", token="t")


def test_tool_events_round_trip():
    call = tool_call("s-1", "call-1", "bash", {"cmd": "ls"})
    result = tool_result("s-1", "call-1", ok=False, error="exit 1", caused_by=call.event_id)
    body = result.to_dict()
    assert body["tool"]["ok"] is False
    assert body["tool"]["error"] == "exit 1"
    assert body["caused_by"] == call.event_id


def test_lesson_is_a_note_with_a_guard():
    body = lesson("s-1", "import failed", mistake="no quota", guard="check the quota").to_dict()
    assert body["kind"] == "note"
    assert body["extra"]["x-exp.lesson"] == {"mistake": "no quota", "guard": "check the quota"}
    with pytest.raises(ValueError):
        lesson("s-1", "import failed")


def test_turn_rejects_unknown_role():
    with pytest.raises(ValueError):
        turn("s-1", "system", "x")


def test_retain_posts_plain_messages(hub):
    hub.respond("/v1/memories", 200, {"session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02", "agent_id": "my-agent",
                                      "accepted": [{"event_id": "e1", "seq": 0}], "duplicates": []})
    client = Client(hub.url, token="om_test")
    receipt = client.retain(messages=[{"id": "m1", "role": "user", "content": "hi"}], session_id="t-1",
                            agent_id="my-agent", metadata={"framework": "custom"})
    body = hub.calls("/v1/memories")[0].body
    assert body == {"messages": [{"id": "m1", "role": "user", "content": "hi"}], "session_id": "t-1",
                    "agent_id": "my-agent", "metadata": {"framework": "custom"}}
    assert isinstance(receipt, onemem.RetainReceipt) and receipt.agent_id == "my-agent"
    assert receipt.accepted[0].event_id == "e1"
    with pytest.raises(ValueError):
        client.retain("a", messages=[{"role": "user", "content": "b"}])


def test_bound_client_retain_stamps_agent_and_redacts(hub):
    from onemem import OneMemClient

    client = OneMemClient(hub.url, "t", tenant_id="00000000-0000-0000-0000-000000000001",
                          user_id="0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02", agent_id="my-agent", redact=["email"])
    client.retain("mail dev@example.com")
    body = hub.calls("/v1/memories")[0].body
    (message,) = body["messages"]
    assert (message["role"], message["content"]) == ("user", "mail [redacted:email]")
    assert body["agent_id"] == "my-agent" and "content" not in body
