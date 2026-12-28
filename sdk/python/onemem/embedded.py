"""``OneMem``: a server run by your program, from the ``onemem`` binary.

``OneMem`` migrates a PostgreSQL database that you provide, starts ``onemem serve`` on
a loopback port, waits until it is ready and hands back a client. It runs the real
server; nothing of it is written again in Python.

    with OneMem(db_url="postgresql://...", data_dir="/var/lib/app/onemem", users=True) as memory:
        memory.for_user("alice").retain("I prefer short answers.")

Processes that name the same ``data_dir`` share one server. A server that crashes is
started again within seconds, by another process when the one that ran it has ended, and
the clients follow. They send no token and no content to a program that cannot prove it
is that server.

The binary is ``binary=``, else ``$ONEMEM_BIN``, else ``onemem`` on ``PATH``.
"""

from __future__ import annotations

import hashlib
import json
import logging
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import weakref
from pathlib import Path
from typing import Any, Iterable, Mapping

import httpx

from ._sharing import (
    CHALLENGE_HEADER,
    PROOF_HEADER,
    Address,
    AddressFile,
    ProcessLock,
    Route,
    RouteTransport,
    forget_locks,
    proves,
)
from .onemem_client import OneMemClient
from .settings import EmbeddingModel, Settings

log = logging.getLogger("onemem")

# The identities of embedded mode (internal/adapter/auth): the tenant, its one user,
# and the application that acts for users of its own.
EMBEDDED_TENANT_ID = "00000000-0000-0000-0000-000000000001"
EMBEDDED_USER_ID = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
EMBEDDED_SERVICE_ID = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03"

_LOCKED = "holds the database lock"
# The last one is a port that Windows keeps for itself.
_PORT_TAKEN = ("address already in use", "Only one usage", "forbidden by its access permissions")
# A server that misses this many looks in a row is replaced.
_LOOK_EVERY, _HUNG_AFTER = 10.0, 3


class EmbeddedHubError(RuntimeError):
    """The server could not be started."""


def find_binary(binary: str | os.PathLike[str] | None = None) -> str:
    """Resolve the onemem binary or raise ``FileNotFoundError``."""
    candidate = str(binary) if binary else os.environ.get("ONEMEM_BIN", "")
    if candidate:
        if Path(candidate).is_file():
            return candidate
        found = shutil.which(candidate)
        if found:
            return found
        raise FileNotFoundError(f"onemem binary not found: {candidate}")
    found = shutil.which("onemem")
    if not found:
        raise FileNotFoundError("onemem binary not found: pass binary=, set ONEMEM_BIN, or put onemem on PATH")
    return found


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


class OneMem:
    """Runs a server for the lifetime of the object, or joins the one that runs.

    Args:
        policy: ``None`` for the file that ``ONEMEM_POLICY_FILE`` names, else the default
            policy. Or a path to a complete ``onemem.json``, or
            a dict with only the fields that differ from the default. By default a fact
            waits until a person accepts it; ``{"extract": {"auto_accept": True}}`` lets it
            into recall at once.
        db_url: DSN of the PostgreSQL login that the server uses; ``$ONEMEM_DB_URL``
            when omitted. The database is kept on :meth:`close`.
        admin_db_url: DSN of the login that owns the schema, used only to prepare the
            database. ``$ONEMEM_ADMIN_DB_URL`` when omitted and ``db_url`` comes from
            ``$ONEMEM_DB_URL``. Without it ``db_url`` does both and must own the schema.
        users: The application serves several people. Every call then needs
            ``for_user(id)``, and the memory of one person never reaches another.
            Without it all memory belongs to one local user.
        vectors, llm, embedding, rerank: Connections from :mod:`onemem.settings`. Each
            replaces the ``ONEMEM_*`` variables of its kind.
        data_dir: Where the cache, the log and the address of the server live.
            Processes with the same directory share one server and must pass the same
            settings, because the one that starts it decides. Another database, tenant,
            encryption setting or encryption key raises; another policy, model or other
            setting is logged as a warning. When omitted, a temporary directory that is
            removed on :meth:`close`, and a server that is not shared.
        binary: The onemem binary.
        env: Extra environment for the server. ``ONEMEM_AUTH_MODE`` and the paths
            are always set here.
        inherit_hub_env: False drops every inherited ``ONEMEM_*``
            variable, so the server runs with only what you pass and the defaults.
        startup_timeout: Seconds to wait until the server is ready.
        client_options: Passed to :class:`OneMemClient` (``agent_id``, ``adapter``, ``redact``...).

    Create it after a process has forked (in ``worker_process_init`` of Celery, for
    example): a copy in a forked child cannot start or stop the server.
    """

    def __init__(
        self,
        policy: str | os.PathLike[str] | Mapping[str, Any] | None = None,
        *,
        db_url: str | None = None,
        admin_db_url: str | None = None,
        users: bool = False,
        vectors: Settings | None = None,
        llm: Settings | None = None,
        embedding: Settings | None = None,
        rerank: Settings | None = None,
        data_dir: str | os.PathLike[str] | None = None,
        binary: str | os.PathLike[str] | None = None,
        env: Mapping[str, str] | None = None,
        inherit_hub_env: bool = True,
        startup_timeout: float = 30.0,
        **client_options: Any,
    ) -> None:
        self._db_url = db_url or (env or {}).get("ONEMEM_DB_URL") or os.environ.get("ONEMEM_DB_URL", "")
        if not self._db_url:
            raise ValueError("db_url is required: pass db_url= or set ONEMEM_DB_URL")
        admin = admin_db_url or (env or {}).get("ONEMEM_ADMIN_DB_URL")
        # The process variable goes with the process's database only: with a db_url
        # given here it could name the owner of another one.
        if not admin and not db_url and not (env or {}).get("ONEMEM_DB_URL"):
            admin = os.environ.get("ONEMEM_ADMIN_DB_URL")
        self._admin_db_url = admin or self._db_url
        # Absolute, as the other paths: the program may change its directory before a restart.
        self.binary = os.path.abspath(find_binary(binary))
        self._users = users
        self._embedding = embedding
        self._timeout = startup_timeout
        self._tmp = None if data_dir else tempfile.TemporaryDirectory(prefix="onemem-")
        self.data_dir = Path(data_dir or self._tmp.name).absolute()  # type: ignore[union-attr]
        self.data_dir.mkdir(parents=True, exist_ok=True)
        self.log_path = self.data_dir / "onemem-serve.log"
        self._lock = ProcessLock(self.data_dir / "server.lock")
        self._address = AddressFile(self.data_dir / ("server-users.json" if users else "server.json"))
        self._process: subprocess.Popen[bytes] | None = None
        self._stop = threading.Event()
        self._watcher: threading.Thread | None = None
        self._route: Route | None = None
        try:
            self.policy_path = ""
            self._env = self._environment(
                env,
                inherit_hub_env,
                {"ONEMEM_VECTOR_": vectors, "ONEMEM_LLM_": llm, "ONEMEM_EMBEDDING_": embedding, "ONEMEM_RERANK_": rerank},
            )
            # The argument wins over the variable, which is set again as an absolute path.
            named = self._env.pop("ONEMEM_POLICY_FILE", "")
            self.policy_path = self._policy_file(policy if policy is not None else named or None)
            if self.policy_path:
                self._env["ONEMEM_POLICY_FILE"] = self.policy_path
            self._settings = self._digests()
            address = self._join()
            self._route = Route(self._address, address, self._compare)
            self.client = OneMemClient(
                address.url,
                transport=RouteTransport(self._route),
                tenant_id=EMBEDDED_TENANT_ID,
                user_id=EMBEDDED_SERVICE_ID if users else EMBEDDED_USER_ID,
                **client_options,
            )
            self.client._needs_user = users
            self.client._route = self._route
            self._watcher = threading.Thread(target=self._watch, name="onemem-server", daemon=True)
            self._watcher.start()
        except BaseException:
            self.close()
            raise
        _instances.add(self)

    # -- use ---------------------------------------------------------------

    def for_user(self, external_ref: str | int, *, groups: Iterable[str] = ()) -> OneMemClient:
        """The client for one person, by your own id. Needs ``users=True``.

        Take the id from your authenticated session, never from model output.
        """
        if not self._users:
            raise ValueError("onemem: for_user needs OneMem(users=True)")
        return self.client.for_user(external_ref, groups=groups)

    def check(self) -> list[dict[str, Any]]:
        """Ask the server's ``doctor`` about the database, the models and the vector index.

        Each entry has ``name``, ``status`` (``ok``, ``warn`` or ``fail``) and ``detail``.
        """
        result = self._run("doctor", "--json")
        try:
            return list(json.loads(result.stdout)["checks"])
        except (ValueError, KeyError, TypeError) as err:
            raise EmbeddedHubError(f"onemem doctor failed: {_tail(result.stderr)}") from err

    # -- lifecycle ---------------------------------------------------------

    def __enter__(self) -> "OneMem":
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    @property
    def url(self) -> str:
        """Where the server listens now. It changes when the server is started again."""
        address = self._address.read()
        return address.url if address else ""

    @property
    def running(self) -> bool:
        """Whether this process runs the server. False when it joined another one's."""
        process = self._process
        return process is not None and process.poll() is None

    def close(self) -> None:
        """Stop the server if this process runs it, and remove a temporary data directory.

        A process that shares it takes over.
        """
        self._stop.set()
        if self._watcher is not None:
            self._watcher.join()
            self._watcher = None
        client = getattr(self, "client", None)
        if client is not None:
            client.close()
        self._stop_server()
        self._lock.release()
        if self._tmp is not None:
            self._tmp.cleanup()
            self._tmp = None

    def _stop_server(self) -> None:
        process, self._process = self._process, None
        if process is None:
            return
        # The server finishes accepted work when its input ends. A signal would cut
        # that short on Windows.
        _close_stdin(process)
        for stop in (lambda: None, process.terminate, process.kill):
            stop()
            try:
                process.wait(timeout=20)
                return
            except subprocess.TimeoutExpired:
                continue

    def _kill_server(self) -> None:
        process, self._process = self._process, None
        if process is not None:
            _close_stdin(process)
            process.kill()
            process.wait(timeout=20)

    # -- one server for several processes ------------------------------------

    def _join(self) -> Address:
        """Run the server, or wait for the process that does."""
        deadline = time.monotonic() + self._timeout
        while True:
            if self._lock.acquire():
                return self._take_over()
            address = self._address.read()
            if address and _ready(address)[0]:
                self._compare(address)
                return address
            if time.monotonic() > deadline:
                raise EmbeddedHubError(
                    f"another process runs the server of {self.data_dir}, but it is not ready, "
                    "or that process uses another value of users="
                )
            time.sleep(0.1)

    def _take_over(self) -> Address:
        """Start the server and tell the other processes where it is."""
        self._command("migrate")
        self._set_model()
        address = self._start(time.monotonic() + self._timeout)
        self._address.write(address)
        return address

    def _watch(self) -> None:
        wait, silent = 1.0, 0
        next_look = time.monotonic() + _LOOK_EVERY
        while not self._stop.wait(wait):
            try:
                if self.running:
                    if time.monotonic() < next_look:
                        continue
                    next_look = time.monotonic() + _LOOK_EVERY
                    silent = 0 if _alive(self.url) else silent + 1
                    if silent < _HUNG_AFTER:
                        continue
                    log.warning("onemem: the server does not answer; it is started again")
                    self._kill_server()
                if not self._lock.acquire():
                    continue
                self._take_over()
                wait, silent = 1.0, 0
            except Exception as err:  # noqa: BLE001 - tried again; memory must not end the program
                wait = min(wait * 2, 30.0)
                log.warning("onemem: the server could not be started, next try in %.0f s: %s", wait, err)
                # Another process may be able to.
                self._stop_server()
                self._lock.release()

    # -- internals ---------------------------------------------------------

    def _policy_file(self, policy: str | os.PathLike[str] | Mapping[str, Any] | None) -> str:
        if policy is None:
            return ""
        if isinstance(policy, Mapping):
            shown = self._command("policy", "show")
            default = json.loads("\n".join(line for line in shown.splitlines() if not line.startswith("#")))
            text = json.dumps(_overlay(default, policy))
            # Named by its content, so that a process with another policy leaves it alone.
            path = self.data_dir / f"policy-{_digest(text)}.json"
            if not path.is_file() or path.read_text(encoding="utf-8") != text:
                # Replaced whole: the server of another process may be reading it.
                part = path.with_suffix(f".{secrets.token_hex(4)}.part")
                part.write_text(text, encoding="utf-8")
                os.replace(part, path)
            return str(path)
        if not Path(policy).is_file():
            raise FileNotFoundError(f"policy file not found: {policy}")
        return os.path.abspath(policy)

    def _environment(
        self, extra: Mapping[str, str] | None, inherit_hub_env: bool, settings: Mapping[str, Settings | None]
    ) -> dict[str, str]:
        env = dict(os.environ)
        # They name another database, or another identity than the one used here.
        for name in ("ONEMEM_TENANT_SLUG", "ONEMEM_USER_EXTERNAL_REF"):
            env.pop(name, None)
        if not inherit_hub_env:
            env = {k: v for k, v in env.items() if not k.upper().startswith("ONEMEM_")}
        env.update(extra or {})
        for name in ("ONEMEM_ADMIN_DB_URL", "ONEMEM_EMBEDDED_TOKEN", "ONEMEM_INSTANCE_ID"):
            env.pop(name, None)
        for prefix, value in settings.items():
            if value is None:
                continue
            env = {k: v for k, v in env.items() if not k.upper().startswith(prefix)}
            env.update(value.env())
        # The program may change its directory before the server is started again.
        for name, value in env.items():
            if name.startswith("ONEMEM_") and name.endswith("_API_KEY_FILE") and value:
                env[name] = os.path.abspath(value)
        if self._users:
            # One program sends the requests of everybody.
            env.setdefault("ONEMEM_RATE_LIMIT_ENABLED", "false")
        env.update(
            {
                "ONEMEM_AUTH_MODE": "embedded",
                "ONEMEM_DATA_DIR": str(self.data_dir),
                "ONEMEM_CACHE_DIR": str(self.data_dir / "cache"),
                "ONEMEM_LOG_FORMAT": "json",
            }
        )
        # The process listens on the address chosen below, never one inherited.
        env.pop("ONEMEM_LISTEN_ADDR", None)
        # Passed by environment, not argv: a process list must not show the password.
        env["ONEMEM_DB_URL"] = self._db_url
        return env

    def _digests(self) -> dict[str, str]:
        """What must agree between the processes, as digests: no password or key is written."""
        database = re.sub(r"(?<=://)([^:/?#]*):[^/?#]*@", r"\1@", self._db_url)
        database = re.sub(r"\bpassword\s*=\s*('[^']*'|[^\s&]*)", "", database)
        encrypted = self._env.get("ONEMEM_ENCRYPTION_ENABLED", "").lower() in ("1", "t", "true")
        # The server takes standard and URL-safe base64, so both spellings are one key.
        key = self._env.get("ONEMEM_ENCRYPTION_KEY", "").strip().rstrip("=").replace("+", "-").replace("/", "_")
        found = {
            "db_url": _digest(database),
            "tenant": _digest(self._env.get("ONEMEM_TENANT_SLUG", "local")),
            "encryption": _digest(f"on {key}" if encrypted else "off"),
        }
        rest = {k: v for k, v in self._env.items() if k.startswith("ONEMEM_") and not k.endswith(_NOT_COMPARED)}
        for name, prefix in _GROUPS.items():
            found[name] = _digest(json.dumps(sorted((k, rest.pop(k)) for k in list(rest) if k.startswith(prefix))))
        found["other settings"] = _digest(json.dumps(sorted(rest.items())))
        found["policy"] = _digest(Path(self.policy_path).read_text(encoding="utf-8") if self.policy_path else "")
        return found

    def _compare(self, running: Address) -> None:
        """Refuse a server that keeps memory somewhere else; name what else differs."""
        differ = [name for name, digest in self._settings.items() if running.settings.get(name) != digest]
        for name in ("db_url", "tenant", "encryption"):
            if name in differ:
                raise EmbeddedHubError(
                    f"the server of {self.data_dir} uses another {name}; give this one its own data_dir"
                )
        if differ:
            log.warning(
                "onemem: the server of %s runs with another %s; it keeps that until the process that runs it ends",
                self.data_dir, " and ".join(differ),
            )

    def _run(self, *args: str) -> subprocess.CompletedProcess[bytes]:
        # Everything run here prepares or inspects the database; the server never gets this login.
        env = {**self._env, "ONEMEM_ADMIN_DB_URL": self._admin_db_url}
        if args[0] != "doctor":
            env["ONEMEM_DB_URL"] = self._admin_db_url
        return subprocess.run(
            [self.binary, *args], env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=120, check=False
        )

    def _command(self, *args: str) -> str:
        result = self._run(*args)
        if result.returncode != 0:
            raise EmbeddedHubError(f"onemem {' '.join(args[:2])} failed ({result.returncode}): {_tail(result.stderr)}")
        return result.stdout.decode("utf-8", "replace")

    def _set_model(self) -> None:
        """Set a database without vectors to the embedding model. Others refuse."""
        model = self._embedding
        if not isinstance(model, EmbeddingModel):
            return
        if f"model={model.model} dim={model.dim} " not in self._command("embed", "status"):
            self._command("embed", "init", "--model", model.model, "--dim", str(model.dim))

    def _start(self, deadline: float) -> Address:
        shared = self._tmp is None
        while True:
            # Everything is new for each run, so an old address can only be refused.
            address = Address(
                f"http://127.0.0.1:{_free_port()}",
                secrets.token_urlsafe(32) if self._users else "",
                secrets.token_urlsafe(16),
                self._settings,
            )
            ok, last = self._serve(address, deadline)
            if ok:
                return address
            self._stop_server()
            again = any(text in last for text in _PORT_TAKEN) or (shared and _LOCKED in last)
            if not again or self._stop.is_set() or time.monotonic() > deadline:
                raise EmbeddedHubError(f"onemem serve did not become ready: {last}")
            time.sleep(0.2)

    def _serve(self, address: Address, deadline: float) -> tuple[bool, str]:
        env = {**self._env, "ONEMEM_INSTANCE_ID": address.instance}
        if address.token:
            env["ONEMEM_EMBEDDED_TOKEN"] = address.token
        with open(self.log_path, "ab") as out:
            start = out.seek(0, os.SEEK_END)
            self._process = subprocess.Popen(
                [self.binary, "serve", "--until-stdin-closes", "--listen", address.url.removeprefix("http://")],
                env=env,
                # The server ends with this process, however that ends: the pipe closes.
                stdin=subprocess.PIPE,
                stdout=out,
                stderr=subprocess.STDOUT,
                # Ctrl+C is for the program, which then closes the server.
                **_OWN_GROUP,
            )
        last = "timeout"
        while time.monotonic() < deadline and not self._stop.is_set():
            if self._process.poll() is not None:
                return False, self._log_since(start)
            ok, last = _ready(address)
            if ok:
                return True, ""
            time.sleep(0.1)
        return False, last

    def _log_since(self, start: int) -> str:
        try:
            with open(self.log_path, "rb") as f:
                f.seek(start)
                return _tail(f.read())
        except OSError:
            return ""


# The variables that decide what the server answers, by the argument that sets them.
_GROUPS = {
    "vectors": "ONEMEM_VECTOR_",
    "llm": "ONEMEM_LLM_",
    "embedding": "ONEMEM_EMBEDDING_",
    "rerank": "ONEMEM_RERANK_",
}


# Keys can be renewed, paths and logging change no answer, and the rest is compared on its own.
_NOT_COMPARED = (
    "_KEY", "_KEY_FILE", "_TOKEN", "_DB_URL", "_DSN", "_DIR", "_BIN", "_POLICY_FILE", "_LOG_LEVEL", "_LOG_FORMAT",
    "_ENCRYPTION_ENABLED", "_TENANT_SLUG", "ONEMEM_URL",
)


def _digest(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()[:16]


def _overlay(base: Mapping[str, Any], changes: Mapping[str, Any]) -> dict[str, Any]:
    merged = dict(base)
    for name, value in changes.items():
        # The shares of the budget add up to one whole, so they are replaced together.
        if isinstance(value, Mapping) and isinstance(merged.get(name), Mapping) and name != "block_budget_pct":
            value = _overlay(merged[name], value)
        merged[name] = value
    return merged


_OWN_GROUP: dict[str, Any] = (
    {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if sys.platform == "win32" else {"start_new_session": True}
)


def _tail(output: bytes) -> str:
    return output.decode("utf-8", "replace")[-2000:]


def _close_stdin(process: subprocess.Popen[bytes]) -> None:
    try:
        if process.stdin is not None:
            process.stdin.close()
    except OSError:
        pass


def _ready(address: Address) -> tuple[bool, str]:
    challenge = secrets.token_urlsafe(16)
    try:
        response = httpx.get(
            f"{address.url}/readyz", timeout=2, trust_env=False, headers={CHALLENGE_HEADER: challenge}
        )
    except httpx.HTTPError as err:
        return False, str(err)
    if response.status_code != 200:
        return False, f"/readyz {response.status_code}: {response.text[:300]}"
    if not proves(address, challenge, response.headers.get(PROOF_HEADER, "")):
        return False, "another program answers on this port, or the onemem binary is older than this package"
    return True, ""


def _alive(url: str) -> bool:
    try:
        httpx.get(f"{url}/healthz", timeout=5, trust_env=False)
    except httpx.HTTPError:
        return False
    return True


_instances: weakref.WeakSet[OneMem] = weakref.WeakSet()


def _after_fork() -> None:
    # The child must not keep the server alive, nor stop it.
    forget_locks()
    for memory in list(_instances):
        memory._lock.abandon()
        process, memory._process = memory._process, None
        if process is not None:
            process.returncode = 0  # not this process's child
            _close_stdin(process)
        memory._watcher = None
        if memory._tmp is not None:
            memory._tmp._finalizer.detach()  # type: ignore[attr-defined]  # the directory is the parent's
            memory._tmp = None


if hasattr(os, "register_at_fork"):
    os.register_at_fork(after_in_child=_after_fork)
