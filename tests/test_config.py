import pytest
from pydantic import ValidationError

from lugen.core.config import Settings


def test_reads_prefixed_env_vars(monkeypatch):
    monkeypatch.setenv("LUGEN_ENV", "prod")
    monkeypatch.setenv("LUGEN_DATABASE_URL", "postgresql://u:p@db:5432/x")

    settings = Settings(_env_file=None)

    assert settings.env == "prod"
    assert settings.database_url.hosts()[0]["host"] == "db"


def test_rejects_invalid_values(monkeypatch):
    monkeypatch.setenv("LUGEN_ENV", "staging")
    with pytest.raises(ValidationError):
        Settings(_env_file=None)
