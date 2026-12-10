import os
import subprocess
import sys
from urllib.parse import urlsplit, urlunsplit

import pytest
from typer.testing import CliRunner

from lugen.cli import app

runner = CliRunner()

ERROR_PREFIX = "config error: LUGEN_DATABASE_URL: "
PASSWORD = "secreto"
MYSQL_URL = f"mysql://lugen:{PASSWORD}@localhost:3306/lugen"
POSTGRES_ALIAS_URL = f"postgres://lugen:{PASSWORD}@localhost:5432/lugen"
ASYNCPG_URL = f"postgresql+asyncpg://lugen:{PASSWORD}@localhost:5432/lugen"


def _invoke_config(settings, database_url: str):
    settings.setenv("LUGEN_DATABASE_URL", database_url)
    return runner.invoke(app, ["config"])


def _assert_single_config_error_line(result) -> None:
    assert result.exit_code == 1
    assert result.exception is None or isinstance(result.exception, SystemExit)
    lines = result.output.splitlines()
    assert len(lines) == 1
    assert lines[0].startswith(ERROR_PREFIX)
    assert lines[0].removeprefix(ERROR_PREFIX).strip() != ""


def _assert_password_hidden(result) -> None:
    assert PASSWORD not in result.stdout
    assert PASSWORD not in result.stderr
    assert PASSWORD not in result.output


def test_ca1_config_rejects_mysql_url_with_single_error_line(isolated_settings):
    result = _invoke_config(isolated_settings, MYSQL_URL)

    _assert_single_config_error_line(result)


def test_ca2_config_rejects_mysql_url_without_password(tmp_path):
    env = {**os.environ, "LUGEN_ENV": "dev", "LUGEN_DATABASE_URL": MYSQL_URL}

    process = subprocess.run(
        [sys.executable, "-m", "lugen", "config"],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )

    assert process.returncode == 1
    assert PASSWORD not in process.stdout
    assert PASSWORD not in process.stderr


def test_ca3_config_rejects_postgres_alias_without_connecting(isolated_settings):
    result = _invoke_config(isolated_settings, POSTGRES_ALIAS_URL)

    _assert_single_config_error_line(result)
    _assert_password_hidden(result)
    assert "database status:" not in result.output


def test_ca4_config_rejects_asyncpg_driver(isolated_settings):
    result = _invoke_config(isolated_settings, ASYNCPG_URL)

    _assert_single_config_error_line(result)
    _assert_password_hidden(result)


@pytest.mark.parametrize("scheme", ["postgresql+psycopg"])
def test_ca5_config_accepts_psycopg_scheme(isolated_settings, test_database_url, scheme):
    url = urlsplit(test_database_url)
    psycopg_url = urlunsplit(url._replace(scheme=scheme))

    result = _invoke_config(isolated_settings, psycopg_url)

    assert result.exit_code == 0
    assert result.output.splitlines() == [
        "env: dev",
        f"database: {url.hostname}:{url.port}{url.path}",
        "database status: ok",
    ]
    assert f":{url.password}@" not in result.output
