from functools import lru_cache
from typing import Annotated, Literal

from pydantic import UrlConstraints
from pydantic_core import MultiHostUrl
from pydantic_settings import BaseSettings, SettingsConfigDict

PsycopgDsn = Annotated[
    MultiHostUrl,
    UrlConstraints(allowed_schemes=["postgresql", "postgresql+psycopg"], host_required=True),
]


class Settings(BaseSettings):
    model_config = SettingsConfigDict(
        env_prefix="LUGEN_", env_file=".env", extra="ignore", hide_input_in_errors=True
    )

    env: Literal["dev", "prod"] = "dev"
    database_url: PsycopgDsn = MultiHostUrl("postgresql://lugen:lugen@localhost:5432/lugen")


@lru_cache
def get_settings() -> Settings:
    return Settings()
