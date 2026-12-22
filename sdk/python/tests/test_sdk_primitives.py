"""Identity, ids, redaction and event constructors."""

from __future__ import annotations

import json
import uuid

import pytest

from onemem import (
    Identity,
    OneMemClient,
    deterministic_id,
    is_uuid,
    normalize_tool_input,
    redact,
    redact_event,
    session_start,
    session_uuid,
    tool_result,
    turn,
    uuid7,
)

TENANT = "00000000-0000-0000-0000-000000000001"
USER = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"


def test_uuid7_layout_and_order():
    ids = [uuid7() for _ in range(200)]
    for value in ids:
        parsed = uuid.UUID(value)
        assert parsed.version == 7
        assert parsed.variant == uuid.RFC_4122
    # The 48-bit millisecond prefix never goes backwards.
    stamps = [uuid.UUID(v).int >> 80 for v in ids]
    assert stamps == sorted(stamps)
    assert len(set(ids)) == len(ids)


def test_deterministic_id_matches_go():
    # Values printed by Go event.DeterministicID for the same parts.
    assert deterministic_id("a", "b") == "d366d7ff-34e4-55d5-b16d-267bd668e306"
    assert session_uuid(TENANT, USER, "langgraph", "thread-42") == "f64da681-00b8-5559-a018-630f4c275297"
    hub_id = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c66"
    assert session_uuid(TENANT, USER, "langgraph", hub_id) == hub_id


@pytest.mark.parametrize(
    "kwargs",
    [
        {"tenant_id": "", "user_id": USER},
        {"tenant_id": TENANT, "user_id": ""},
        {"tenant_id": "acme", "user_id": USER},
        {"tenant_id": TENANT, "user_id": USER, "agent_id": "My_Agent"},
        {"tenant_id": TENANT, "user_id": USER, "adapter": "python"},
    ],
)
def test_identity_refuses_what_the_hub_would_reject(kwargs):
    with pytest.raises(ValueError):
        Identity(**kwargs)


def test_stamp_fills_identity_provenance_and_session():
    ident = Identity(TENANT, USER, agent_id="my-agent", adapter="my-agent/sdk", adapter_version="1.2.3")
    ev = ident.stamp(session_start("thread-42", source="fork", parent_session_id="thread-41"))
    assert ev.tenant_id == TENANT and ev.user_id == USER and ev.agent_id == "my-agent"
    assert ev.session_id == session_uuid(TENANT, USER, "my-agent", "thread-42")
    assert ev.session.parent_session_id == session_uuid(TENANT, USER, "my-agent", "thread-41")
    body = ev.to_dict()
    assert body["provenance"] == {
        "adapter": "my-agent/sdk",
        "adapter_version": "1.2.3",
        "host_session_id": "thread-42",
    }


def test_onemem_client_requires_identity():
    with pytest.raises(TypeError):
        OneMemClient("http://127.0.0.1:1")  # type: ignore[call-arg]
    with pytest.raises(ValueError):
        OneMemClient("http://127.0.0.1:1", tenant_id="", user_id=USER)
    with pytest.raises(ValueError):
        OneMemClient("http://127.0.0.1:1", tenant_id=TENANT, user_id=USER, redact=["ssn"])


def test_onemem_client_stamps_before_sending(hub):
    client = OneMemClient(hub.url, "t", tenant_id=TENANT, user_id=USER, redact=["email"])
    client.remember([session_start("thread-1"), turn("thread-1", "user", "mail dev@example.com")])
    events = hub.calls("/v1/events")[0].body["events"]
    sid = session_uuid(TENANT, USER, "python-sdk", "thread-1")
    assert {e["session_id"] for e in events} == {sid}
    assert all(e["tenant_id"] == TENANT and e["user_id"] == USER for e in events)
    assert all(e["provenance"]["adapter"] == "python/sdk" for e in events)
    assert events[1]["content"] == "mail [redacted:email]"
    client.recall("deploy", session_id="thread-1")
    assert hub.calls("/v1/recall")[0].body["scope"]["session_id"] == sid


@pytest.mark.parametrize(
    "rule,text,want",
    [
        ("email", "mail dev@example.com now", "mail [redacted:email] now"),
        ("credential", "key sk-abcdefghijklmnopqrstu", "key [redacted:credential]"),
        ("credential", "token ghp_abcdefghijklmnopqrstuv", "token [redacted:credential]"),
        ("phone", "call +1 415 555 0100", "call [redacted:phone]"),
    ],
)
def test_redact_rules(rule, text, want):
    assert redact([rule], text) == want
    assert redact([], text) == text


def test_redact_event_covers_tool_input_error_and_summary():
    ev = tool_result("s", "c1", name="bash", ok=False, error="denied for dev@example.com")
    ev.tool.input = {"args": ["dev@example.com"], "n": 1}
    redact_event(["email"], ev)
    assert ev.tool.error == "denied for [redacted:email]"
    assert ev.tool.input == {"args": ["[redacted:email]"], "n": 1}
    with pytest.raises(ValueError):
        redact_event(["nope"], ev)


def test_tool_events_satisfy_the_hub_rules():
    assert normalize_tool_input({"a": 1}) == {"a": 1}
    assert normalize_tool_input('{"a": 1}') == {"a": 1}
    assert normalize_tool_input("ls -la") == {"raw": "ls -la"}
    assert normalize_tool_input([1, 2]) == {"raw": [1, 2]}
    assert normalize_tool_input(None) is None
    failed = tool_result("s", "c1", ok=False).to_dict()
    assert failed["tool"]["name"] == "unknown"
    assert failed["tool"]["error"] == "tool failed"
    assert failed["content"] == ""
    with pytest.raises(ValueError):
        tool_result("s", "")
    with pytest.raises(ValueError):
        session_start("s", source="fork")


def test_is_uuid():
    assert is_uuid(uuid7())
    assert not is_uuid("thread-1")
    assert not is_uuid("")
