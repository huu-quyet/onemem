"""What ``OneMem`` sends, and to whom, when its server dies or its settings differ."""

from __future__ import annotations

import asyncio
import base64
import contextlib
import json
import os
import shutil
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import httpx
import pytest

from onemem import APIError, EmbeddedHubError, OneMem, code_of
from onemem.embedded import _ready

SDK = Path(__file__).resolve().parents[1]
RUN = uuid.uuid4().hex[:8]
SECRET = "the merger is on friday"


@pytest.fixture()
def options(onemem_binary, tmp_path):
    return {
        "db_url": os.environ["ONEMEM_TEST_PG_DSN"],
        "binary": onemem_binary,
        "data_dir": tmp_path / "hub",
        "inherit_hub_env": False,
    }


class Stranger:
    """Another program on the port. It says yes to everything and sends every header back."""

    def __init__(self, port: int = 0) -> None:
        self.received: list[tuple[str, dict[str, str], bytes]] = []
        received = self.received

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_GET(self) -> None:  # noqa: N802 - http.server API
                headers = {name.lower(): value for name, value in self.headers.items()}
                body = self.rfile.read(int(headers.get("content-length", 0)))
                received.append((self.path, headers, body))
                answer = b'{"request_id": "r", "items": []}'
                self.send_response(200)
                for name, value in headers.items():
                    if name not in ("host", "connection", "content-length", "content-type"):
                        self.send_header(name, value)
                self.send_header("Content-Length", str(len(answer)))
                self.end_headers()
                self.wfile.write(answer)

            do_POST = do_GET

            def log_message(self, *args: object) -> None:
                pass

        self._server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
        self.url = f"http://127.0.0.1:{self._server.server_address[1]}"
        threading.Thread(target=self._server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()

    def learned(self) -> list[tuple[str, dict[str, str], bytes]]:
        """The requests that carried a token or any content."""
        return [r for r in self.received if "authorization" in r[1] or "x-onemem-user" in r[1] or r[2]]


def hold(memory: OneMem) -> None:
    """Stop restarting, to stay in the moment between a crash and the next start."""
    memory._stop.set()
    if memory._watcher is not None:
        memory._watcher.join()
        memory._watcher = None


def crash(memory: OneMem) -> int:
    port = httpx.URL(memory.url).port
    memory._process.kill()
    memory._process.wait(timeout=30)
    return port


def wait_until_it_answers(client) -> None:
    deadline = time.monotonic() + 60
    while True:
        try:
            client.recall("anything")
            return
        except APIError:
            assert time.monotonic() < deadline
            time.sleep(0.2)


def send_and_expect_nothing_to_arrive(client, stranger: Stranger) -> None:
    async def ask() -> None:
        async with client.asyncio() as later:
            await later.retain(SECRET)

    for send in (lambda: client.retain(SECRET), lambda: asyncio.run(ask())):
        with pytest.raises(APIError) as info:
            send()
        assert code_of(info.value) == "hub_unreachable"
    assert stranger.learned() == []


@pytest.mark.parametrize("shared", [False, True], ids=["temporary-directory", "shared-directory"])
def test_a_program_on_the_port_of_a_crashed_server_is_sent_nothing(options, shared):
    if not shared:
        options["data_dir"] = None
    with OneMem(users=True, **options) as memory:
        client = memory.for_user(f"ivan-{RUN}")
        client.retain("before the crash")  # leaves a connection in the pool
        hold(memory)
        with contextlib.closing(Stranger(crash(memory))) as stranger:
            send_and_expect_nothing_to_arrive(client, stranger)


def test_a_joined_process_sends_nothing_to_a_stranger_while_the_owner_still_holds_the_lock(options):
    with OneMem(users=True, **options) as owner, OneMem(users=True, **options) as joiner:
        client = joiner.for_user(f"judy-{RUN}")
        client.retain("before the crash")
        hold(joiner)
        hold(owner)
        assert owner._lock.held
        with contextlib.closing(Stranger(crash(owner))) as stranger:
            send_and_expect_nothing_to_arrive(client, stranger)


def test_a_stranger_that_repeats_what_it_is_told_is_not_taken_for_the_server(options):
    with OneMem(users=True, **options) as memory, contextlib.closing(Stranger()) as stranger:
        real = memory._address.read()
        client = memory.for_user(f"mallory-{RUN}")
        memory._address.write(real._replace(url=stranger.url))
        send_and_expect_nothing_to_arrive(client, stranger)
        assert not _ready(real._replace(url=stranger.url))[0]
        memory._address.write(real)
        client.retain("for this server")


def test_the_server_does_not_tell_what_proves_who_it_is(options):
    with OneMem(users=True, **options) as memory:
        real = memory._address.read()
        for headers in ({}, {"X-OneMem-Challenge": "nonce"}):
            answer = httpx.get(f"{real.url}/healthz", headers=headers, trust_env=False)
            assert real.instance not in answer.text + str(answer.headers)


def test_a_server_of_a_temporary_directory_is_started_again(options):
    options["data_dir"] = None
    with OneMem(users=True, **options) as memory:
        client = memory.for_user(f"dave-{RUN}")
        client.retain("before the crash")
        crash(memory)
        wait_until_it_answers(client)
        assert memory.running


def test_a_key_file_named_relatively_survives_a_change_of_directory(options, monkeypatch, tmp_path):
    monkeypatch.chdir(tmp_path)
    Path("model.key").write_text("not-a-real-key", encoding="utf-8")
    os.chmod("model.key", 0o600)
    env = {
        "ONEMEM_RERANK_BASE_URL": "http://127.0.0.1:9/v1",
        "ONEMEM_RERANK_MODEL": "unused",
        "ONEMEM_RERANK_API_KEY_FILE": "model.key",
    }
    with OneMem(env=env, **options) as memory:
        monkeypatch.chdir(SDK)
        crash(memory)
        wait_until_it_answers(memory.client)


@pytest.mark.parametrize("inherited", [False, True], ids=["env-argument", "inherited"])
def test_a_policy_file_named_in_the_environment_is_used(options, monkeypatch, tmp_path, inherited):
    with OneMem(policy={"retrieval": {"top_k": 3}}, **options) as memory:
        shutil.copy(memory.policy_path, tmp_path / "policy.json")
    (tmp_path / "broken.json").write_text(json.dumps({"no_such_field": 1}), encoding="utf-8")
    monkeypatch.chdir(tmp_path)

    def start(name, **more):
        if inherited:
            monkeypatch.setenv("ONEMEM_POLICY_FILE", name)
            return OneMem(**{**options, "inherit_hub_env": True}, **more)
        return OneMem(env={"ONEMEM_POLICY_FILE": name}, **options, **more)

    with start("policy.json") as memory:
        assert memory.policy_path == str(tmp_path / "policy.json")
    with pytest.raises(EmbeddedHubError, match="no_such_field"):
        start("broken.json")
    with pytest.raises(FileNotFoundError):
        start("missing.json")
    # The argument is what the program says, so it wins.
    with start("broken.json", policy={"retrieval": {"top_k": 4}}) as memory:
        assert Path(memory.policy_path).parent == memory.data_dir


def test_processes_with_other_encryption_keys_do_not_share_a_server(options):
    raw, other = b"\xfb\xef" * 16, b"\x01" * 32
    key = base64.b64encode(raw).decode()
    same_key_written_otherwise = base64.urlsafe_b64encode(raw).decode().rstrip("=")
    assert same_key_written_otherwise != key

    def start(value):
        env = {"ONEMEM_ENCRYPTION_ENABLED": "true", "ONEMEM_ENCRYPTION_KEY": value}
        return OneMem(users=True, env=env, **options)

    with start(key) as one:
        with pytest.raises(EmbeddedHubError, match="another encryption") as info:
            start(base64.b64encode(other).decode())
        assert base64.b64encode(other).decode() not in str(info.value)
        with start(same_key_written_otherwise + "\n") as two:
            assert two.url == one.url
        written = (one.data_dir / "server-users.json").read_text(encoding="utf-8")
        assert key not in written and same_key_written_otherwise not in written
