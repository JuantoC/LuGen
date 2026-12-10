import pytest
from pydantic import ValidationError

from lugen.core.config import Settings


def test_ca6_settings_rejects_postgres_alias_without_leaking_password(monkeypatch):
    monkeypatch.setenv("LUGEN_ENV", "dev")
    monkeypatch.setenv("LUGEN_DATABASE_URL", "postgres://lugen:secreto@localhost:5432/lugen")

    with pytest.raises(ValidationError) as error:
        Settings(_env_file=None)

    assert "secreto" not in str(error.value)
