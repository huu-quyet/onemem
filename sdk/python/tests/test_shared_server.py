"""One server for the processes and the users of an application, with the real binary."""

from __future__ import annotations

import asyncio
import gc
import json
import os
import shutil
import subprocess
import sys
import time
import uuid
from pathlib import Path

import httpx
import pytest

from onemem import APIError, BackgroundWriter, EmbeddingModel, EmbeddedHubError, OneMem, _sharing, code_of, embedded
from onemem._calls import Call
from onemem.embedded import _ready

SDK = Path(__file__).resolve().parents[1]
RUN = uuid.uuid4().hex[:8]

# Joins or runs the server, says which, and stays until its input ends.
WORKER = """
import json, os, sys
from onemem import OneMem
memory = OneMem(users=True, data_dir=sys.argv[1], inherit_hub_env=False, db_url=os.environ["WORKER_DSN"])
print(json.dumps({"runs": memory.running, "url": memory.url}), flush=True)
for line in sys.stdin:
    try:
        memory.for_user("alice").retain(line.strip())
        print(json.dumps({"runs": memory.running, "ok": True}), flush=True)
    except Exception as err:
        print(json.dumps({"runs": memory.running, "ok": False, "error": str(err)}), flush=True)
memory.close()
"""


@pytest.fixture()
def options(onemem_binary, tmp_path):
    return {
        "db_url": os.environ["ONEMEM_TEST_PG_DSN"],
        "binary": onemem_binary,
        "data_dir": tmp_path / "hub",
        "inherit_hub_env": False,
    }


class Worker:
    def __init__(self, options):
        env = {**os.environ, "PYTHONPATH": str(SDK), "WORKER_DSN": options["db_url"], "ONEMEM_BIN": options["binary"]}
        self.process = subprocess.Popen(
            [sys.executable, "-c", WORKER, str(options["data_dir"])],
            env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
        )
        self.hello = self.read()

    def read(self):
        return json.loads(self.process.stdout.readline())

    def say(self, text):
        self.process.stdin.write(text + "\n")
        self.process.stdin.flush()
        return self.read()

    def end(self):
        self.process.stdin.close()
        self.process.wait(timeout=60)


def contents(client, query):
    return [item.content for item in client.recall(query).items]


def test_users_of_one_application_do_not_share_memory(options):
    alice, bob = f"alice-{RUN}", f"bob-{RUN}"
    with OneMem(users=True, **options) as memory:
        memory.for_user(alice).retain("my locker code word is heron")
        assert any("heron" in text for text in contents(memory.for_user(alice), "locker code word"))
        assert contents(memory.for_user(bob), "locker code word") == []

        with pytest.raises(ValueError, match="for_user"):
            memory.client.retain("whose memory is this?")
        with pytest.raises(ValueError, match="for_user"):
            memory.client.asyncio().blocking().recall("locker")
        # Another program on this machine has no token.
        answer = httpx.post(f"{memory.url}/v1/recall", json={"query": "locker"}, headers={"X-OneMem-User": alice})
        assert answer.status_code == 401


def test_one_user_mode_refuses_for_user(options):
    with OneMem(**options) as memory:
        with pytest.raises(ValueError, match="users=True"):
            memory.for_user("alice")
        with pytest.raises(APIError) as info:
            memory.client.for_user("alice").recall("anything")
        assert code_of(info.value) == "insufficient_scope"
        assert {"db", "schema"} <= {check["name"] for check in memory.check() if check["status"] == "ok"}


def test_processes_share_a_server_and_survive_its_owner(options):
    first, second = Worker(options), Worker(options)
    try:
        assert first.hello["runs"] and not second.hello["runs"]
        assert second.hello["url"] == first.hello["url"]
        assert second.say("the owner is alive")["ok"]

        # Killed, not closed: nothing in the process gets to clean up.
        first.process.kill()
        first.process.wait(timeout=30)
        deadline = time.monotonic() + 60
        while not (state := second.say("the owner is gone"))["ok"]:
            assert time.monotonic() < deadline, state
            time.sleep(0.5)
        assert state["runs"]

        third = Worker(options)
        assert not third.hello["runs"] and third.say("the new server is found")["ok"]
        third.end()
    finally:
        first.process.kill()
        second.end()
    with pytest.raises(httpx.HTTPError):
        httpx.get(first.hello["url"] + "/readyz", timeout=2)


def test_a_second_object_in_the_same_process_joins(options):
    with OneMem(users=True, **options) as one:
        with OneMem(users=True, **options) as two:
            assert one.running and not two.running and one.url == two.url
            two.for_user(f"carol-{RUN}").retain("hello")
        assert one.running


def test_a_server_that_crashed_is_started_again(options):
    with OneMem(users=True, **options) as memory:
        crashed = memory._process
        crashed.kill()
        crashed.wait(timeout=30)
        deadline = time.monotonic() + 60
        while True:
            try:
                memory.for_user(f"dave-{RUN}").retain("still here")
                break
            except APIError:
                assert time.monotonic() < deadline
                time.sleep(0.2)


@pytest.mark.skipif(not hasattr(os, "fork"), reason="needs fork")
def test_a_forked_child_neither_stops_nor_keeps_the_server(options):
    memory = OneMem(users=True, **options)
    release, hold = os.pipe()
    child = os.fork()
    if child == 0:
        try:
            memory.close()
            os.close(hold)
            os.read(release, 1)
        finally:
            os._exit(0)
    try:
        time.sleep(1)
        assert memory.running
        process = memory._process
        memory.close()
        assert process.returncode is not None
    finally:
        os.close(hold)
        os.waitpid(child, 0)


def test_a_database_with_other_vectors_is_not_changed(options):
    # The shared test database keeps the width that its other tests use.
    with pytest.raises(EmbeddedHubError, match="embed init|dimension"):
        OneMem(embedding=EmbeddingModel("http://127.0.0.1:9/v1", "other-model", dim=100_000), **options)


def test_a_policy_dict_names_only_what_differs(options):
    policy = {"extract": {"auto_accept": True}, "context": {"block_budget_pct": {"facts": 60}}}
    with OneMem(policy=policy, **options) as memory:
        written = json.loads(Path(memory.policy_path).read_text(encoding="utf-8"))
        assert written["extract"] == {"auto_accept": True}
        assert written["context"]["block_budget_pct"] == {"facts": 60}
        assert written["context"]["model_window_tokens"] > 0 and written["retrieval"]["top_k"] > 0
    with pytest.raises(EmbeddedHubError, match="no_such_field"):
        OneMem(policy={"no_such_field": 1}, **options)


def test_a_process_with_other_settings_does_not_join_silently(options, caplog):
    with OneMem(users=True, **options) as one:
        with OneMem(users=True, policy={"retrieval": {"top_k": 3}}, **options) as two:
            assert two.url == one.url
        assert "another policy" in caplog.text
        other = options["db_url"].replace("/onemem_test", "/another_database")
        with pytest.raises(EmbeddedHubError, match="another db_url"):
            OneMem(users=True, **{**options, "db_url": other})
        with pytest.raises(EmbeddedHubError, match="another encryption"):
            OneMem(users=True, env={"ONEMEM_ENCRYPTION_ENABLED": "true"}, **options)
        with pytest.raises(EmbeddedHubError, match="another tenant"):
            OneMem(users=True, env={"ONEMEM_TENANT_SLUG": "other"}, **options)
        # A rotated password is the same database.
        renewed = options["db_url"].replace("postgres:test@", "postgres:renewed@")
        caplog.clear()
        with OneMem(users=True, **{**options, "db_url": renewed}):
            assert "another" not in caplog.text


def test_the_server_can_use_a_login_that_does_not_own_the_schema(options):
    login = os.environ.get("ONEMEM_TEST_PG_SERVE_DSN")
    if not login:
        pytest.skip("ONEMEM_TEST_PG_SERVE_DSN is not set")
    with OneMem(users=True, admin_db_url=options["db_url"], **{**options, "db_url": login}) as memory:
        memory.for_user(f"erin-{RUN}").retain("a login without rights")
        role = next(check for check in memory.check() if check["name"] == "login-role")
        assert role["status"] == "ok", role


def test_clients_follow_a_server_that_was_started_again(options, monkeypatch, tmp_path):
    monkeypatch.chdir(tmp_path)
    with OneMem(policy={"extract": {"auto_accept": True}}, users=True, **{**options, "data_dir": "first"}) as memory:
        shutil.copy(memory.policy_path, "policy.json")
    binary = "server" + Path(options["binary"]).suffix
    shutil.copy2(options["binary"], binary)
    paths = {"data_dir": "relative", "policy": "policy.json", "binary": binary}
    with OneMem(users=True, **{**options, **paths}) as memory:
        alice = memory.for_user(f"frank-{RUN}")
        alice.retain("before the crash")
        old = memory._address.read()
        # The watcher keeps working after the program changes its directory.
        monkeypatch.chdir(SDK)
        memory._process.kill()
        deadline = time.monotonic() + 60
        while memory._address.read().instance == old.instance:
            assert time.monotonic() < deadline
            time.sleep(0.1)
        new = memory._address.read()
        assert new.token != old.token and old.token not in repr(old)
        alice.retain("after the crash")

        async def ask():
            async with alice.asyncio() as client:
                return await client.recall("crash")

        asyncio.run(ask())


def test_another_program_on_the_port_is_not_believed(options, hub):
    with OneMem(users=True, **options) as memory:
        real = memory._address.read()
        client = memory.for_user(f"grace-{RUN}")
        # As after a crash, when another program got the port first. It says yes to everything.
        memory._address.write(real._replace(url=hub.url))
        with pytest.raises(APIError) as info:
            client.recall("anything")
        assert code_of(info.value) == "hub_unreachable"
        assert not _ready(real._replace(url=hub.url))[0]
        # It was asked who it is, and was told nothing else.
        assert {r.path for r in hub.recorded} == {"/healthz", "/readyz"}
        assert not any("authorization" in r.headers or r.body for r in hub.recorded)
        memory._address.write(real)
        client.retain("for this server")


def test_a_process_does_not_follow_to_another_database(options):
    with OneMem(users=True, **options) as memory:
        real = memory._address.read()
        client = memory.for_user(f"heidi-{RUN}")
        memory._address.write(real._replace(instance="next", settings={**real.settings, "db_url": "another"}))
        with pytest.raises(APIError, match="another db_url"):
            client.retain("which database is this?")
        memory._address.write(real)


def test_every_request_names_its_user(options):
    with OneMem(users=True, **options) as memory:
        address = memory._address.read()
        headers = {"Authorization": f"Bearer {address.token}"}
        for path in ("/v1/recall", "/mcp"):
            assert httpx.post(address.url + path, json={"query": "x"}, headers=headers).status_code == 400
        with pytest.raises(APIError, match="without users"):
            memory.for_user("local").recall("x")
        for bad in (None, True, 1.5):
            with pytest.raises(ValueError):
                memory.for_user(bad)
        # Tenant-wide memory would show one person's text to everybody.
        shared = {"name": "for-everybody", "description": "x", "when_to_use": "x", "content": "x", "owner": "tenant"}
        with pytest.raises(APIError) as info:
            memory.for_user("mallory")._send(Call("POST", "/v1/skills", dict, json=shared))
        assert info.value.status == 403, info.value
        writer = BackgroundWriter(memory.client)
        with pytest.raises(ValueError, match="user="):
            writer.retain("whose is this?")
        writer.close()


def test_a_server_that_hangs_is_replaced(options, monkeypatch):
    monkeypatch.setattr(embedded, "_LOOK_EVERY", 0.1)
    with OneMem(users=True, **options) as memory:
        hung = memory._process
        monkeypatch.setattr(embedded, "_alive", lambda url: memory._process is not hung)
        deadline = time.monotonic() + 60
        while memory._process is hung or not memory.running:
            assert time.monotonic() < deadline
            time.sleep(0.1)
        assert hung.poll() is not None


def test_a_forked_child_leaves_the_temporary_directory(options):
    memory = OneMem(**{**options, "data_dir": None})
    try:
        tmp, process, lock = memory._tmp, memory._process, memory._lock
        # A forked child has no watcher thread, so this process stops its own first.
        memory._stop.set()
        memory._watcher.join()
        memory._stop.clear()
        fd, lock._fd = lock._fd, None
        embedded._instances.clear()
        embedded._instances.add(memory)
        memory._process = None
        held = set(_sharing._held)
        embedded._after_fork()
        gc.collect()
        assert memory.data_dir.is_dir()
        _sharing._held.update(held)
        lock._fd, memory._process, memory._tmp = fd, process, None
    finally:
        memory.close()
        tmp.cleanup()
