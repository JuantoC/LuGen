from functools import lru_cache
from typing import Literal

from pydantic import PostgresDsn
from pydantic_settings import BaseSettings, SettingsConfigDict


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix="LUGEN_", env_file=".env", extra="ignore")

    env: Literal["dev", "prod"] = "dev"
    database_url: PostgresDsn = PostgresDsn("postgresql://lugen:lugen@localhost:5432/lugen")


@lru_cache
def get_settings() -> Settings:
    return Settings()
