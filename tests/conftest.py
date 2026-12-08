import os

import pytest
import sqlalchemy as sa

DEFAULT_TEST_DATABASE_URL = "postgresql://lugen:lugen@localhost:5432/lugen_test"


@pytest.fixture(scope="session")
def test_database_url() -> str:
    return os.environ.get("LUGEN_TEST_DATABASE_URL", DEFAULT_TEST_DATABASE_URL)


@pytest.fixture
def empty_database(test_database_url: str):
    engine = sa.create_engine(test_database_url)
    with engine.begin() as conn:
        conn.execute(sa.text("DROP TABLE IF EXISTS content_items"))
        conn.execute(sa.text("DROP TABLE IF EXISTS alembic_version"))
    yield engine
    engine.dispose()


@pytest.fixture
def isolated_settings(monkeypatch):
    from lugen.core.config import get_settings

    monkeypatch.setenv("LUGEN_ENV", "dev")
    get_settings.cache_clear()
    yield monkeypatch
    get_settings.cache_clear()
