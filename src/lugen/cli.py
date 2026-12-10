from typing import Annotated

import typer
from pydantic import ValidationError

from lugen import __version__
from lugen.core.config import Settings, get_settings
from lugen.core.db import check_database

app = typer.Typer(no_args_is_help=True)


def _print_version(value: bool) -> None:
    if value:
        typer.echo(__version__)
        raise typer.Exit()


@app.callback()
def main(
    version: Annotated[
        bool,
        typer.Option(
            "--version", callback=_print_version, is_eager=True, help="Muestra la versión."
        ),
    ] = False,
) -> None:
    """LuGen: pipeline automatizado de videos cortos."""


@app.command()
def config() -> None:
    """Muestra la configuración efectiva, sin secretos."""
    try:
        settings = get_settings()
    except ValidationError as error:
        for detail in error.errors(include_input=False):
            variable = f"{Settings.model_config['env_prefix']}{detail['loc'][0]}".upper()
            typer.echo(f"config error: {variable}: {detail['msg']}")
        raise typer.Exit(code=1) from None
    db = settings.database_url.hosts()[0]
    typer.echo(f"env: {settings.env}")
    typer.echo(f"database: {db['host']}:{db['port']}{settings.database_url.path}")
    problem = check_database(str(settings.database_url))
    if problem is not None:
        typer.echo(f"database status: error: {problem}")
        raise typer.Exit(code=1)
    typer.echo("database status: ok")
