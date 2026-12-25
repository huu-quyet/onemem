"""A tiny in-process hub used by the Python SDK tests.

It answers the two endpoints the client touches and records what it received, so
the tests assert on the wire format rather than on Python objects.
"""

from __future__ import annotations

import json
import threading
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


@dataclass
class Recorded:
    method: str
    path: str
    headers: dict[str, str]
    body: Any


@dataclass
class StubHub:
    url: str
    recorded: list[Recorded] = field(default_factory=list)
    responses: dict[str, tuple[int, Any, dict[str, str]]] = field(default_factory=dict)

    def calls(self, path: str) -> list[Recorded]:
        return [r for r in self.recorded if r.path == path]

    def respond(self, path: str, status: int, body: Any, headers: dict[str, str] | None = None) -> None:
        """Answer ``path`` with JSON, or with the bytes given."""
        self.responses[path] = (status, body, headers or {})


def start_stub_hub() -> tuple[StubHub, ThreadingHTTPServer]:
    hub = StubHub(url="")

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def do_GET(self) -> None:  # noqa: N802 - http.server API
            self._handle("GET")

        def do_POST(self) -> None:  # noqa: N802 - http.server API
            self._handle("POST")

        def _handle(self, method: str) -> None:
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(length) if length else b""
            try:
                body = json.loads(raw) if raw else None
            except json.JSONDecodeError:
                body = raw.decode("utf-8", "replace")
            hub.recorded.append(
                Recorded(
                    method=method,
                    path=self.path.split("?")[0],
                    headers={k.lower(): v for k, v in self.headers.items()},
                    body=body,
                )
            )
            status, payload, headers = hub.responses.get(self.path.split("?")[0], (200, {"request_id": "req-1"}, {}))
            data = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
            self.send_response(status)
            for name, value in headers.items():
                self.send_header(name, value)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *args: Any) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True)
    thread.start()
    host, port = server.server_address[:2]
    hub.url = f"http://{host}:{port}"
    return hub, server
