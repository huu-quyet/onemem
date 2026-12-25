"""How the processes of one application share one server.

They meet in a directory. The process that holds the lock file runs the server; the
others read its address. The operating system releases the lock when a process dies,
whatever killed it.
"""

from __future__ import annotations

import json
import os
import sys
import threading
import time
from pathlib import Path
from typing import Any, NamedTuple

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
    # What the server runs with, as digests by group, to compare with the caller's.
    settings: dict[str, str] = {}

    @property
    def port(self) -> int:
        return int(self.url.rpartition(":")[2])


class AddressFile:
    """The address and token of the server.

    Readable by this user only, except on Windows, where the directory decides.
    """

    def __init__(self, path: Path) -> None:
        self._path = path

    def read(self) -> Address | None:
        try:
            value: Any = json.loads(self._path.read_text(encoding="utf-8"))
            return Address(str(value["url"]), str(value["token"]), dict(value["settings"]))
        except (OSError, ValueError, KeyError, TypeError):
            return None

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
