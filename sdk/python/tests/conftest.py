from __future__ import annotations

import sys
from pathlib import Path

import pytest

# Import the packages from the source tree: the tests run before any install.
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import hub_binary  # noqa: E402
from stub_hub import start_stub_hub  # noqa: E402


@pytest.fixture()
def hub():
    stub, server = start_stub_hub()
    try:
        yield stub
    finally:
        server.shutdown()
        server.server_close()


@pytest.fixture(scope="session")
def onemem_binary(tmp_path_factory) -> str:
    return hub_binary.build(tmp_path_factory.mktemp("bin"))
