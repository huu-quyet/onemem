"""The real onemem binary for the tests that run a server."""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[3]


def build(directory: Path) -> str:
    """``$ONEMEM_BIN``, or a build of this checkout. Skips when neither is possible."""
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
    out = directory / ("onemem.exe" if sys.platform == "win32" else "onemem")
    env = {**os.environ, "CGO_ENABLED": "0"}
    result = subprocess.run(
        [go, "build", "-o", str(out), "./cmd/onemem"], cwd=REPO, env=env, capture_output=True, timeout=600, check=False
    )
    if result.returncode != 0:
        pytest.fail(f"go build ./cmd/onemem failed:\n{result.stderr.decode('utf-8', 'replace')[-3000:]}")
    return str(out)
