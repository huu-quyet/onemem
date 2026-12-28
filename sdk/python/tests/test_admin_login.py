"""Which login the embedded server prepares the database with."""

from __future__ import annotations

import sys

import pytest

import onemem.embedded
from onemem import OneMem


class Stop(Exception):
    pass


def admin_login(monkeypatch, **options):
    seen = []

    def stop(self):
        seen.append(self._admin_db_url)
        raise Stop

    monkeypatch.setattr(onemem.embedded, "find_binary", lambda binary: sys.executable)
    monkeypatch.setattr(OneMem, "_join", stop)
    with pytest.raises(Stop):
        OneMem(**options)
    return seen[0]


def test_the_admin_login_of_the_process_goes_with_its_database(monkeypatch, tmp_path):
    monkeypatch.setenv("ONEMEM_DB_URL", "postgres://server/db")
    monkeypatch.setenv("ONEMEM_ADMIN_DB_URL", "postgres://owner/db")
    assert admin_login(monkeypatch, data_dir=tmp_path) == "postgres://owner/db"
    assert admin_login(monkeypatch, data_dir=tmp_path, admin_db_url="postgres://given/db") == "postgres://given/db"
    # A database named by the program is not prepared with the login of another one.
    assert admin_login(monkeypatch, data_dir=tmp_path, db_url="postgres://mine/db") == "postgres://mine/db"
    assert admin_login(monkeypatch, data_dir=tmp_path, env={"ONEMEM_DB_URL": "postgres://env/db"}) == "postgres://env/db"
