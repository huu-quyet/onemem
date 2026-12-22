"""The Python SDK against a real hub.

The hub is the real ``onemem`` binary, started by :class:`onemem.OneMem` in
embedded mode on a free loopback port. The binary is ``$ONEMEM_BIN`` or is
built from this checkout with ``go build``; without Go, or without a PostgreSQL
server in ``$ONEMEM_TEST_PG_DSN``, the module is skipped. Every test gets its own
thread ids, because they share one database.
"""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
import uuid
from pathlib import Path

import pytest

from onemem import (
    EMBEDDED_TENANT_ID,
    EMBEDDED_USER_ID,
    APIError,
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

REPO = Path(__file__).resolve().parents[3]
# The database outlives a test run, so the thread ids must not repeat.
RUN = uuid.uuid4().hex[:8]
THREAD_A = f"thread-a-{RUN}"
THREAD_RETAIN = f"thread-retain-{RUN}"


@pytest.fixture(scope="session")
def onemem_binary(tmp_path_factory) -> str:
    if not os.environ.get("ONEMEM_TEST_PG_DSN"):
        if os.environ.get("CI"):
            pytest.fail("ONEMEM_TEST_PG_DSN is not set in CI")
        pytest.skip("real-hub tests need ONEMEM_TEST_PG_DSN")
    configured = os.environ.get("ONEMEM_BIN")
    if configured:
        return configured
    go = shutil.which("go")
    if not go or not (REPO / "go.mod").is_file():
        pytest.skip("real-hub tests need Go and the repository checkout (or ONEMEM_BIN)")
    out = tmp_path_factory.mktemp("bin") / ("onemem.exe" if sys.platform == "win32" else "onemem")
    env = {**os.environ, "CGO_ENABLED": "0"}
    build = subprocess.run(
        [go, "build", "-o", str(out), "./cmd/onemem"], cwd=REPO, env=env, capture_output=True, timeout=600, check=False
    )
    if build.returncode != 0:
        pytest.fail(f"go build ./cmd/onemem failed:\n{build.stderr.decode('utf-8', 'replace')[-3000:]}")
    return str(out)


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
    hits = hub.client.recall("billing Fridays", session_id=THREAD_RETAIN)
    assert any("Fridays" in item.content for item in hits.items)
