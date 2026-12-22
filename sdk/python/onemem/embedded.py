"""``OneMem``: an embedded hub run from the ``onemem`` binary.

Embedded mode is the single-user profile: one local identity, loopback only, no
token, on a PostgreSQL database with pgvector that you provide. ``OneMem``
migrates that database, starts ``onemem serve`` on a free loopback
port, waits for ``/readyz`` and hands back a :class:`OneMemClient` bound to the
embedded identity. It runs the real hub; there is no Python reimplementation.

    with OneMem(db_url="postgres://...", policy={"version": 1, ...}) as hub:
        hub.client.remember([session_start("t-1"), turn("t-1", "user", "hi")])

The binary is ``binary=``, else ``$ONEMEM_BIN``, else ``onemem`` on ``PATH``.
"""

from __future__ import annotations

import json
import os
import shutil
import socket
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any, Mapping

import httpx

from .onemem_client import OneMemClient

# The identity `onemem migrate` seeds for embedded mode (internal/adapter/auth SeedTenantID/SeedUserID).
EMBEDDED_TENANT_ID = "00000000-0000-0000-0000-000000000001"
EMBEDDED_USER_ID = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"


class EmbeddedHubError(RuntimeError):
    """The embedded hub could not be started."""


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
    """Runs an embedded hub for the lifetime of the object.

    Args:
        policy: ``None`` for the default policy, a path to ``onemem.json``, or
            a policy dict written to the data directory.
        db_url: PostgreSQL DSN; ``$ONEMEM_DB_URL`` when omitted. The database is kept
            on :meth:`close`; only the temporary data directory is removed.
        data_dir: Where the cache and log live. A temporary directory
            (removed on :meth:`close`) when omitted.
        binary: The onemem binary.
        env: Extra environment for the hub process (for example model
            settings). ``ONEMEM_AUTH_MODE`` and the paths are always set here.
        inherit_hub_env: False drops every inherited ``ONEMEM_*``
            variable, so the hub runs with only ``env`` and the defaults.
        startup_timeout: Seconds to wait for ``/readyz``.
        client_options: Passed to :class:`OneMemClient` (``agent_id``, ``adapter``, ``redact``...).
    """

    def __init__(
        self,
        policy: str | os.PathLike[str] | Mapping[str, Any] | None = None,
        *,
        db_url: str | None = None,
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
        self.binary = find_binary(binary)
        self._tmp = None if data_dir else tempfile.TemporaryDirectory(prefix="onemem-")
        self.data_dir = Path(data_dir) if data_dir else Path(self._tmp.name)  # type: ignore[union-attr]
        self.data_dir.mkdir(parents=True, exist_ok=True)
        self.log_path = self.data_dir / "onemem-serve.log"
        self.policy_path = self._policy_file(policy)
        self._env = self._environment(env, inherit_hub_env)
        self._process: subprocess.Popen[bytes] | None = None
        self.url = ""
        try:
            self._migrate()
            self._start(startup_timeout)
            self.client = OneMemClient(
                self.url, "", tenant_id=EMBEDDED_TENANT_ID, user_id=EMBEDDED_USER_ID, **client_options
            )
        except BaseException:
            self.close()
            raise

    # -- lifecycle ---------------------------------------------------------

    def __enter__(self) -> "OneMem":
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    @property
    def running(self) -> bool:
        return self._process is not None and self._process.poll() is None

    def close(self) -> None:
        """Stop the hub process and remove a temporary data directory."""
        client = getattr(self, "client", None)
        if client is not None:
            client.close()
        proc, self._process = self._process, None
        if proc is not None and proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=10)
        if self._tmp is not None:
            self._tmp.cleanup()
            self._tmp = None

    # -- internals ---------------------------------------------------------

    def _policy_file(self, policy: str | os.PathLike[str] | Mapping[str, Any] | None) -> str:
        if policy is None:
            return ""
        if isinstance(policy, Mapping):
            path = self.data_dir / "onemem.json"
            path.write_text(json.dumps(dict(policy)), encoding="utf-8")
            return str(path)
        if not Path(policy).is_file():
            raise FileNotFoundError(f"policy file not found: {policy}")
        return str(policy)

    def _environment(self, extra: Mapping[str, str] | None, inherit_hub_env: bool) -> dict[str, str]:
        env = dict(os.environ)
        if not inherit_hub_env:
            env = {k: v for k, v in env.items() if not k.upper().startswith("ONEMEM_")}
        env.update(extra or {})
        env.update(
            {
                "ONEMEM_AUTH_MODE": "embedded",
                "ONEMEM_DATA_DIR": str(self.data_dir),
                "ONEMEM_CACHE_DIR": str(self.data_dir / "cache"),
                "ONEMEM_LOG_FORMAT": "json",
            }
        )
        if self.policy_path:
            env["ONEMEM_POLICY_FILE"] = self.policy_path
        else:
            env.pop("ONEMEM_POLICY_FILE", None)
        # The process listens on the address chosen below, never one inherited.
        env.pop("ONEMEM_LISTEN_ADDR", None)
        # Passed by environment, not argv: a process list must not show the password.
        env["ONEMEM_DB_URL"] = self._db_url
        return env

    def _migrate(self) -> None:
        result = subprocess.run(
            [self.binary, "migrate"],
            env=self._env,
            capture_output=True,
            timeout=120,
            check=False,
        )
        if result.returncode != 0:
            raise EmbeddedHubError(
                f"onemem migrate failed ({result.returncode}): {result.stderr.decode('utf-8', 'replace')[-2000:]}"
            )

    def _start(self, timeout: float) -> None:
        # A free port can be taken between the probe and the bind; retry then.
        last = ""
        for _ in range(3):
            port = _free_port()
            listen = f"127.0.0.1:{port}"
            with open(self.log_path, "ab") as log:
                self._process = subprocess.Popen(
                    [self.binary, "serve", "--listen", listen],
                    env=self._env,
                    stdin=subprocess.DEVNULL,
                    stdout=log,
                    stderr=subprocess.STDOUT,
                )
            self.url = f"http://{listen}"
            ok, last = self._wait_ready(timeout)
            if ok:
                return
            if self._process.poll() is None:
                break
            if "address already in use" not in last and "Only one usage" not in last:
                break
        raise EmbeddedHubError(f"onemem serve did not become ready: {last}")

    def _wait_ready(self, timeout: float) -> tuple[bool, str]:
        deadline = time.monotonic() + timeout
        last = ""
        while time.monotonic() < deadline:
            assert self._process is not None
            if self._process.poll() is not None:
                return False, self._log_tail()
            try:
                response = httpx.get(f"{self.url}/readyz", timeout=2)
                if response.status_code == 200:
                    return True, ""
                last = f"/readyz {response.status_code}: {response.text[:300]}"
            except httpx.HTTPError as err:
                last = str(err)
            time.sleep(0.1)
        return False, last or "timeout"

    def _log_tail(self) -> str:
        try:
            return self.log_path.read_text(encoding="utf-8", errors="replace")[-2000:]
        except OSError:
            return ""
