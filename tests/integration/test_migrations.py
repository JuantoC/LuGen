import pytest
import sqlalchemy as sa
from alembic import command
from alembic.autogenerate import compare_metadata
from alembic.runtime.migration import MigrationContext
from alembic.script import ScriptDirectory

from lugen.core.db import ContentStatus, metadata, migration_config

PLAN_STATUSES = {
    "ingested",
    "filtered",
    "scripted",
    "voiced",
    "rendered",
    "published",
    "rejected",
    "failed",
}


def _upgrade(url: str) -> None:
    command.upgrade(migration_config(url), "head")


def _current_revision(engine: sa.Engine) -> str | None:
    with engine.connect() as conn:
        return MigrationContext.configure(conn).get_current_revision()


def _head_revision(url: str) -> str:
    return ScriptDirectory.from_config(migration_config(url)).get_current_head()


def _has_content_items(engine: sa.Engine) -> bool:
    return sa.inspect(engine).has_table("content_items")


def _statuses_stored(engine: sa.Engine) -> list[str]:
    with engine.connect() as conn:
        return list(conn.execute(sa.text("SELECT status FROM content_items ORDER BY id")).scalars())


def _assert_migrated_schema(engine: sa.Engine, url: str) -> None:
    assert _current_revision(engine) == _head_revision(url)
    inspector = sa.inspect(engine)
    columns = {c["name"]: c for c in inspector.get_columns("content_items")}
    assert set(columns) == {"id", "status"}
    assert isinstance(columns["id"]["type"], sa.BigInteger)
    assert columns["id"].get("identity") is not None
    assert columns["status"]["nullable"] is False
    assert inspector.get_pk_constraint("content_items")["constrained_columns"] == ["id"]


def test_ca1_upgrade_creates_content_items_at_head(empty_database, test_database_url):
    assert not _has_content_items(empty_database)
    assert _current_revision(empty_database) is None

    _upgrade(test_database_url)

    _assert_migrated_schema(empty_database, test_database_url)
    with empty_database.connect() as conn:
        is_identity = conn.execute(
            sa.text(
                "SELECT is_identity FROM information_schema.columns "
                "WHERE table_name = 'content_items' AND column_name = 'id'"
            )
        ).scalar_one()
    assert is_identity == "YES"


def test_ca2_accepts_every_plan_status_stored_lowercase(empty_database, test_database_url):
    assert {status.value for status in ContentStatus} == PLAN_STATUSES
    _upgrade(test_database_url)
    content_items = metadata.tables["content_items"]

    with empty_database.begin() as conn:
        for status in ContentStatus:
            conn.execute(sa.insert(content_items).values(status=status))

    assert _statuses_stored(empty_database) == [status.value for status in ContentStatus]
    status_column = next(
        c for c in sa.inspect(empty_database).get_columns("content_items") if c["name"] == "status"
    )
    assert isinstance(status_column["type"], sa.String)


@pytest.mark.parametrize("bad_status", ["pending", "INGESTED", None])
def test_ca3_rejects_status_outside_plan(empty_database, test_database_url, bad_status):
    _upgrade(test_database_url)

    with pytest.raises(sa.exc.IntegrityError), empty_database.begin() as conn:
        conn.execute(
            sa.text("INSERT INTO content_items (status) VALUES (:status)"),
            {"status": bad_status},
        )

    assert _statuses_stored(empty_database) == []


def test_ca4_second_upgrade_keeps_head_and_rows(empty_database, test_database_url):
    _upgrade(test_database_url)
    with empty_database.begin() as conn:
        conn.execute(sa.text("INSERT INTO content_items (status) VALUES ('ingested'), ('failed')"))

    _upgrade(test_database_url)

    assert _current_revision(empty_database) == _head_revision(test_database_url)
    assert _statuses_stored(empty_database) == ["ingested", "failed"]


def test_ca5_downgrade_to_base_drops_table_and_upgrade_recreates_it(
    empty_database, test_database_url
):
    _upgrade(test_database_url)
    assert _has_content_items(empty_database)

    command.downgrade(migration_config(test_database_url), "base")

    assert not _has_content_items(empty_database)
    assert _current_revision(empty_database) is None

    _upgrade(test_database_url)

    _assert_migrated_schema(empty_database, test_database_url)


MODEL_SCHEMA = "ca6_model"


@pytest.fixture
def model_schema(empty_database):
    with empty_database.begin() as conn:
        conn.execute(sa.text(f"DROP SCHEMA IF EXISTS {MODEL_SCHEMA} CASCADE"))
        conn.execute(sa.text(f"CREATE SCHEMA {MODEL_SCHEMA}"))
    yield MODEL_SCHEMA
    with empty_database.begin() as conn:
        conn.execute(sa.text(f"DROP SCHEMA IF EXISTS {MODEL_SCHEMA} CASCADE"))


def _content_items_constraints(engine: sa.Engine, schema: str) -> set[tuple[str, str, str]]:
    with engine.connect() as conn:
        rows = conn.execute(
            sa.text(
                "SELECT con.conname, con.contype, pg_get_constraintdef(con.oid) "
                "FROM pg_constraint con "
                "JOIN pg_class rel ON rel.oid = con.conrelid "
                "JOIN pg_namespace nsp ON nsp.oid = rel.relnamespace "
                "WHERE rel.relname = 'content_items' AND nsp.nspname = :schema "
                "AND con.contype IN ('c', 'p')"
            ),
            {"schema": schema},
        )
        return {(name, kind, definition) for name, kind, definition in rows}


def test_ca6_declared_metadata_matches_migrated_schema(
    empty_database, test_database_url, model_schema
):
    _upgrade(test_database_url)

    with empty_database.connect() as conn:
        diff = compare_metadata(MigrationContext.configure(conn), metadata)
    assert diff == []

    with empty_database.begin() as conn:
        metadata.create_all(
            conn.execution_options(schema_translate_map={None: model_schema}),
            tables=[metadata.tables["content_items"]],
        )

    migrated = _content_items_constraints(empty_database, "public")
    declared = _content_items_constraints(empty_database, model_schema)
    assert {kind for _, kind, _ in declared} == {"c", "p"}
    assert migrated == declared


def test_ca7_upgrade_works_from_foreign_cwd(
    empty_database, test_database_url, tmp_path, monkeypatch
):
    monkeypatch.chdir(tmp_path)

    _upgrade(test_database_url)

    _assert_migrated_schema(empty_database, test_database_url)
    assert list(tmp_path.iterdir()) == []
