from urllib.parse import urlsplit

import psycopg
from typer.testing import CliRunner

from lugen.cli import app

runner = CliRunner()

UNREACHABLE_URL = "postgresql://lugen:secreto@127.0.0.1:1/lugen"


def _driver_error_first_line(url: str) -> str:
    try:
        psycopg.connect(url, connect_timeout=5).close()
    except psycopg.OperationalError as error:
        return str(error).splitlines()[0]
    raise AssertionError(f"se esperaba que {urlsplit(url).netloc.split('@')[1]} no responda")


def test_ca8_config_reports_reachable_database(isolated_settings, test_database_url):
    isolated_settings.setenv("LUGEN_DATABASE_URL", test_database_url)
    url = urlsplit(test_database_url)

    result = runner.invoke(app, ["config"])

    assert result.exit_code == 0
    assert result.output.splitlines() == [
        "env: dev",
        f"database: {url.hostname}:{url.port}{url.path}",
        "database status: ok",
    ]
    assert f":{url.password}@" not in result.output


def test_ca9_config_reports_unreachable_database_without_password(isolated_settings):
    isolated_settings.setenv("LUGEN_DATABASE_URL", UNREACHABLE_URL)

    result = runner.invoke(app, ["config"])

    assert result.exit_code == 1
    assert result.output.splitlines() == [
        "env: dev",
        "database: 127.0.0.1:1/lugen",
        "database status: error: OperationalError: " + _driver_error_first_line(UNREACHABLE_URL),
    ]
    assert "secreto" not in result.output
