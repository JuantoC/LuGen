# LuGen

Pipeline automatizado de videos cortos para redes sociales.

## Requisitos

- [uv](https://docs.astral.sh/uv/): maneja Python, dependencias y el entorno virtual.
- Docker Engine con el plugin Compose: para Postgres y la imagen.

## Instalación local

```bash
cp .env.example .env         # configuración local (git la ignora)
uv sync                      # crea .venv e instala dependencias
uv run lugen --help          # ejecuta la CLI
```

## Docker

```bash
docker compose up -d db                 # levanta Postgres
docker compose run --rm lugen config    # ejecuta la CLI dentro de la imagen
docker compose down                     # apaga todo (los datos quedan en el volumen pgdata)
```

## Tests

Los tests de integración y e2e van contra un Postgres real, en la base `lugen_test`:

```bash
docker compose up -d db              # Postgres, con lugen_test si el volumen es nuevo
uv run pytest                        # toda la suite
uv run pytest --ignore=tests/integration --ignore=tests/e2e   # solo unitarios, sin base
```

Si el volumen `pgdata` ya existía, creá la base una vez con
`docker compose exec db createdb -U lugen lugen_test`. Para usar otra base, definí
`LUGEN_TEST_DATABASE_URL`: los tests borran sus tablas, así que nunca la apuntes a datos que importen.
