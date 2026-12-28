"""How the processes of one application share one server.

They meet in a directory. The process that holds the lock file runs the server; the
others read its address. The operating system releases the lock when a process dies,
whatever killed it.

Another program may take the port of a server that died. So every new connection first
asks the program on the other end to prove that it is the server, and nothing else is
sent until it has.
"""

from __future__ import annotations

import hashlib
import hmac
import json
import os
import secrets
import sys
import threading
import time
from pathlib import Path
from typing import Any, Awaitable, Callable, NamedTuple

import httpcore
import httpx

CHALLENGE_HEADER = "X-OneMem-Challenge"
PROOF_HEADER = "X-OneMem-Proof"
# The event of the ``trace`` extension after which a connection is open and still unused.
_CONNECTED = "connection.connect_tcp.complete"
_STRANGER = "another program answers at the address of the server"

if sys.platform == "win32":
    import msvcrt

    def _try_lock(fd: int) -> bool:
        try:
            msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
        except OSError:
            return False
        return True

else:
    import fcntl

    # A record lock belongs to one process: a forked child does not hold it.
    def _try_lock(fd: int) -> bool:
        try:
            fcntl.lockf(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            return False
        return True


# A record lock does not keep the same process out, so this does.
_held: set[str] = set()
_held_guard = threading.Lock()


def forget_locks() -> None:
    """A forked child holds none of the locks of its parent."""
    global _held_guard
    _held_guard = threading.Lock()
    _held.clear()


class ProcessLock:
    def __init__(self, path: Path) -> None:
        self._path = path
        self._key = os.path.realpath(path)
        self._fd: int | None = None

    @property
    def held(self) -> bool:
        return self._fd is not None

    def acquire(self) -> bool:
        """Take the lock without waiting."""
        with _held_guard:
            if self._key in _held:
                return self._fd is not None
            fd = os.open(self._path, os.O_RDWR | os.O_CREAT, 0o600)
            if not _try_lock(fd):
                os.close(fd)
                return False
            self._fd = fd
            _held.add(self._key)
            return True

    def release(self) -> None:
        with _held_guard:
            if self._fd is not None:
                os.close(self._fd)
                self._fd = None
                _held.discard(self._key)

    def abandon(self) -> None:
        """Drop the inherited file in a forked child."""
        fd, self._fd = self._fd, None
        if fd is not None:
            os.close(fd)


class Address(NamedTuple):
    url: str
    token: str
    # The secret of one run of the server. It proves which program is on the port and is
    # never sent.
    instance: str
    # What the server runs with, as digests by group, to compare with the caller's.
    settings: dict[str, str] = {}

    def __repr__(self) -> str:
        return f"Address({self.url!r})"


class AddressFile:
    """The address and token of the server.

    Readable by this user only, except on Windows, where the directory decides.
    """

    def __init__(self, path: Path) -> None:
        self._path = path

    def read(self) -> Address | None:
        try:
            value: Any = json.loads(self._path.read_text(encoding="utf-8"))
            return Address(str(value["url"]), str(value["token"]), str(value["instance"]), dict(value["settings"]))
        except (OSError, ValueError, KeyError, TypeError):
            return None

    def version(self) -> tuple[int, int, int]:
        """Changes when the file is replaced."""
        try:
            found = self._path.stat()
        except OSError:
            return (0, 0, 0)
        return (found.st_mtime_ns, found.st_size, found.st_ino)

    def write(self, address: Address) -> None:
        part = self._path.with_suffix(".part")
        part.unlink(missing_ok=True)
        with open(os.open(part, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w", encoding="utf-8") as f:
            json.dump(address._asdict(), f)
        for attempt in range(50):
            try:
                os.replace(part, self._path)
                return
            except PermissionError:  # Windows, while another process reads the file
                if attempt == 49:
                    raise
                time.sleep(0.02)


class Route:
    """Leads every request to the server that runs now.

    A server that is started again has another port and token. The clients keep
    working because they look at the address file before each request.
    """

    def __init__(self, file: AddressFile, address: Address, accept: Callable[[Address], None]) -> None:
        self._file = file
        self._accept = accept
        self._guard = threading.Lock()
        # Read again once: the file may have changed since the caller read it.
        self._version: tuple[int, int, int] | None = None
        self._address = address

    def address(self) -> Address:
        """The current address. Raises when its server may not be used."""
        version = self._file.version()
        if version != self._version:
            with self._guard:
                found = self._file.read()
                if found is not None:
                    if found.instance != self._address.instance:
                        try:
                            self._accept(found)
                        except RuntimeError as err:
                            raise httpx.ConnectError(str(err)) from err
                    self._address, self._version = found, version
        return self._address

    def direct(self, request: httpx.Request) -> Address:
        address = self.address()
        url = httpx.URL(address.url)
        request.url = request.url.copy_with(scheme=url.scheme, host=url.host, port=url.port)
        request.headers["Host"] = url.netloc.decode("ascii")
        if address.token:
            request.headers["Authorization"] = f"Bearer {address.token}"
        return address

    def moved(self, address: Address) -> bool:
        return self.address().instance != address.instance


def proves(address: Address, challenge: str, proof: str) -> bool:
    """Whether ``proof`` is the answer that only the server at ``address`` can give."""
    expected = hmac.new(address.instance.encode(), challenge.encode(), hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected.encode(), proof.encode())


def _question(address: Address, request: httpx.Request) -> tuple[str, httpcore.Request]:
    challenge = secrets.token_urlsafe(16)
    question = httpcore.Request(
        "GET",
        f"{address.url}/healthz",
        headers={"Host": httpx.URL(address.url).netloc.decode("ascii"), CHALLENGE_HEADER: challenge},
        extensions={"timeout": request.extensions.get("timeout", {})},
    )
    return challenge, question


def _check(address: Address, challenge: str, headers: list[tuple[bytes, bytes]]) -> None:
    proof = next((value for name, value in headers if name.lower() == PROOF_HEADER.lower().encode()), b"")
    if not proves(address, challenge, proof.decode("latin-1")):
        raise httpcore.ConnectError(_STRANGER)


# Both raise ConnectError: the request was not sent, so it may go to the server that
# replaced this one.
def _prove_first(address: Address, request: httpx.Request) -> Callable[[str, dict[str, Any]], None]:
    def trace(event: str, info: dict[str, Any]) -> None:
        if event != _CONNECTED:
            return
        stream = info["return_value"]
        try:
            challenge, question = _question(address, request)
            answer = httpcore.HTTP11Connection(question.url.origin, stream).handle_request(question)
            _check(address, challenge, answer.headers)
            answer.read()
            answer.close()
        except BaseException as err:
            stream.close()
            if not isinstance(err, Exception):
                raise
            raise httpx.ConnectError(str(err) or type(err).__name__, request=request) from err

    return trace


def _prove_first_async(address: Address, request: httpx.Request) -> Callable[[str, dict[str, Any]], Awaitable[None]]:
    async def trace(event: str, info: dict[str, Any]) -> None:
        if event != _CONNECTED:
            return
        stream = info["return_value"]
        try:
            challenge, question = _question(address, request)
            answer = await httpcore.AsyncHTTP11Connection(question.url.origin, stream).handle_async_request(question)
            _check(address, challenge, answer.headers)
            await answer.aread()
            await answer.aclose()
        except BaseException as err:
            await stream.aclose()
            if not isinstance(err, Exception):
                raise
            raise httpx.ConnectError(str(err) or type(err).__name__, request=request) from err

    return trace


class RouteTransport(httpx.BaseTransport):
    def __init__(self, route: Route) -> None:
        self._route = route
        self._http = httpx.HTTPTransport()

    def handle_request(self, request: httpx.Request) -> httpx.Response:
        address = self._route.direct(request)
        request.extensions["trace"] = _prove_first(address, request)
        try:
            return self._http.handle_request(request)
        except httpx.ConnectError:
            # Nothing was sent, so it can go to the server that replaced this one.
            if not self._route.moved(address):
                raise
            request.extensions["trace"] = _prove_first(self._route.direct(request), request)
            return self._http.handle_request(request)

    def close(self) -> None:
        self._http.close()


class AsyncRouteTransport(httpx.AsyncBaseTransport):
    def __init__(self, route: Route) -> None:
        self._route = route
        self._http = httpx.AsyncHTTPTransport()

    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        address = self._route.direct(request)
        request.extensions["trace"] = _prove_first_async(address, request)
        try:
            return await self._http.handle_async_request(request)
        except httpx.ConnectError:
            if not self._route.moved(address):
                raise
            request.extensions["trace"] = _prove_first_async(self._route.direct(request), request)
            return await self._http.handle_async_request(request)

    async def aclose(self) -> None:
        await self._http.aclose()
