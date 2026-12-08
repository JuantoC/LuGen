import enum
from pathlib import Path

import sqlalchemy as sa
from alembic.config import Config

CONNECT_TIMEOUT_SECONDS = 5

_MIGRATIONS_DIR = Path(__file__).with_name("migrations")


class ContentStatus(enum.StrEnum):
    INGESTED = "ingested"
    FILTERED = "filtered"
    SCRIPTED = "scripted"
    VOICED = "voiced"
    RENDERED = "rendered"
    PUBLISHED = "published"
    REJECTED = "rejected"
    FAILED = "failed"


metadata = sa.MetaData(
    naming_convention={
        "ix": "ix_%(column_0_label)s",
        "uq": "uq_%(table_name)s_%(column_0_name)s",
        "ck": "ck_%(table_name)s_%(constraint_name)s",
        "fk": "fk_%(table_name)s_%(column_0_name)s_%(referred_table_name)s",
        "pk": "pk_%(table_name)s",
    }
)

content_items = sa.Table(
    "content_items",
    metadata,
    sa.Column("id", sa.BigInteger, sa.Identity(), primary_key=True),
    sa.Column(
        "status",
        sa.Enum(
            ContentStatus,
            name="status",
            native_enum=False,
            create_constraint=True,
            values_callable=lambda statuses: [status.value for status in statuses],
        ),
        nullable=False,
    ),
)


def make_engine(database_url: str) -> sa.Engine:
    return sa.create_engine(database_url, connect_args={"connect_timeout": CONNECT_TIMEOUT_SECONDS})


def check_database(database_url: str) -> str | None:
    engine = make_engine(database_url)
    try:
        with engine.connect() as connection:
            connection.execute(sa.text("SELECT 1"))
    except sa.exc.DBAPIError as error:
        first_line = str(error.orig).partition("\n")[0]
        return f"{type(error.orig).__name__}: {first_line}"
    finally:
        engine.dispose()
    return None


def migration_config(database_url: str) -> Config:
    config = Config()
    config.set_main_option("script_location", str(_MIGRATIONS_DIR))
    config.attributes["database_url"] = database_url
    return config
