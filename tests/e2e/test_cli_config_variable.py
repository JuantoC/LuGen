import os
import subprocess
import sys

from typer.testing import CliRunner

from lugen.cli import app

runner = CliRunner()

ERROR_PREFIX = "config error: "
ENV_ERROR_PREFIX = "config error: LUGEN_ENV: "
URL_ERROR_PREFIX = "config error: LUGEN_DATABASE_URL: "
INVALID_ENV = "staging"
PASSWORD = "secreto"
MYSQL_URL = f"mysql://lugen:{PASSWORD}@localhost:3306/lugen"


def _error_variable_and_reason(line: str) -> tuple[str, str]:
    assert line.startswith(ERROR_PREFIX)
    variable, separator, reason = line.removeprefix(ERROR_PREFIX).partition(": ")
    assert separator == ": "
    assert reason.strip() != ""
    return variable, reason


def _assert_exit_1_without_traceback(result) -> None:
    assert result.exit_code == 1
    assert result.exception is None or isinstance(result.exception, SystemExit)


def test_ca1_config_names_lugen_env_when_only_env_fails(isolated_settings, test_database_url):
    isolated_settings.setenv("LUGEN_ENV", INVALID_ENV)
    isolated_settings.setenv("LUGEN_DATABASE_URL", test_database_url)

    result = runner.invoke(app, ["config"])

    _assert_exit_1_without_traceback(result)
    lines = result.output.splitlines()
    assert len(lines) == 1
    assert lines[0].startswith(ENV_ERROR_PREFIX)
    assert lines[0].removeprefix(ENV_ERROR_PREFIX).strip() != ""
    assert "LUGEN_DATABASE_URL" not in result.output
    assert INVALID_ENV not in result.output
    assert "database status:" not in result.output


def test_ca2_config_names_each_failing_variable_once(isolated_settings):
    isolated_settings.setenv("LUGEN_ENV", INVALID_ENV)
    isolated_settings.setenv("LUGEN_DATABASE_URL", MYSQL_URL)

    result = runner.invoke(app, ["config"])

    _assert_exit_1_without_traceback(result)
    lines = result.output.splitlines()
    assert len(lines) == 2
    variables = sorted(_error_variable_and_reason(line)[0] for line in lines)
    assert variables == ["LUGEN_DATABASE_URL", "LUGEN_ENV"]
    assert PASSWORD not in result.stdout
    assert PASSWORD not in result.stderr
    assert PASSWORD not in result.output


def test_ca3_config_process_names_both_variables_without_secrets(tmp_path):
    env = {**os.environ, "LUGEN_ENV": INVALID_ENV, "LUGEN_DATABASE_URL": MYSQL_URL}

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
    lines = process.stdout.splitlines()
    assert any(line.startswith(ENV_ERROR_PREFIX) for line in lines)
    assert any(line.startswith(URL_ERROR_PREFIX) for line in lines)
    assert "Traceback" not in process.stderr
    for secret in (PASSWORD, INVALID_ENV):
        assert secret not in process.stdout
        assert secret not in process.stderr
