from urllib.parse import urlsplit

import psycopg
from typer.testing import CliRunner

from lugen.cli import app

runner = CliRunner()

UNREACHABLE_URL = "postgresql://lugen:secreto@127.0.0.1:1/lugen"
WRONG_PASSWORD = "clave-incorrecta-xyz"


def _driver_error_first_line(url: str) -> str:
    try:
        psycopg.connect(url, connect_timeout=5).close()
    except psycopg.OperationalError as error:
        return str(error).splitlines()[0]
    raise AssertionError(f"se esperaba que {urlsplit(url).netloc.split('@')[1]} no responda")


def _with_password(url: str, password: str) -> str:
    parts = urlsplit(url)
    return parts._replace(
        netloc=f"{parts.username}:{password}@{parts.hostname}:{parts.port}"
    ).geturl()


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


def test_ca10_config_reports_wrong_database_password(isolated_settings, test_database_url):
    wrong_url = _with_password(test_database_url, WRONG_PASSWORD)
    isolated_settings.setenv("LUGEN_DATABASE_URL", wrong_url)
    url = urlsplit(test_database_url)
    driver_error = _driver_error_first_line(wrong_url)

    result = runner.invoke(app, ["config"])

    assert "password authentication failed" in driver_error
    assert result.exit_code == 1
    assert result.output.splitlines() == [
        "env: dev",
        f"database: {url.hostname}:{url.port}{url.path}",
        "database status: error: OperationalError: " + driver_error,
    ]


def test_ca11_config_hides_passwords_on_authentication_error(isolated_settings, test_database_url):
    isolated_settings.setenv(
        "LUGEN_DATABASE_URL", _with_password(test_database_url, WRONG_PASSWORD)
    )
    real_password = urlsplit(test_database_url).password

    result = runner.invoke(app, ["config"])

    assert "password authentication failed" in result.output
    assert WRONG_PASSWORD not in result.output
    assert f":{real_password}@" not in result.output
