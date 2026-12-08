from typing import Annotated

import typer

from lugen import __version__
from lugen.core.config import get_settings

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
    settings = get_settings()
    db = settings.database_url.hosts()[0]
    typer.echo(f"env: {settings.env}")
    typer.echo(f"database: {db['host']}:{db['port']}{settings.database_url.path}")
