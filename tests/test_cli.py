from typer.testing import CliRunner

from lugen import __version__
from lugen.cli import app

runner = CliRunner()


def test_help_lists_commands():
    result = runner.invoke(app, ["--help"])
    assert result.exit_code == 0
    assert "config" in result.output


def test_version():
    result = runner.invoke(app, ["--version"])
    assert result.exit_code == 0
    assert result.output.strip() == __version__


def test_config_hides_password(monkeypatch):
    monkeypatch.setenv("LUGEN_DATABASE_URL", "postgresql://user:secreto@db:5432/lugen")
    from lugen.core.config import get_settings

    get_settings.cache_clear()
    result = runner.invoke(app, ["config"])
    get_settings.cache_clear()

    assert result.exit_code == 0
    assert "db:5432/lugen" in result.output
    assert "secreto" not in result.output
