# Desarrollo de LuGen

Cómo instalar, correr y configurar el código. Qué es el proyecto está en el [README principal](../README.md);
cómo se prueba, en [`tests/README.md`](../tests/README.md).

## Requisitos

- [uv](https://docs.astral.sh/uv/): maneja Python (3.13), las dependencias y el entorno virtual.
- Docker Engine con el plugin Compose: para Postgres y la imagen.

## Instalación local

```bash
cp .env.example .env         # configuración local (git la ignora)
uv sync                      # crea .venv e instala dependencias
docker compose up -d db      # levanta Postgres
uv run lugen --help          # ejecuta la CLI
uv run lugen config          # muestra la configuración y si la base responde
```

## Docker

Todo LuGen es una sola imagen; Compose agrega Postgres.

```bash
docker compose up -d db                 # levanta Postgres
docker compose run --rm lugen config    # ejecuta la CLI dentro de la imagen
docker compose down                     # apaga todo (los datos quedan en el volumen pgdata)
```

## Configuración

Por variables de entorno con el prefijo `LUGEN_`, o en `.env` (ver `.env.example`).

| Variable | Valores | Por defecto |
|---|---|---|
| `LUGEN_ENV` | `dev` o `prod` | `dev` |
| `LUGEN_DATABASE_URL` | URL de Postgres con esquema `postgresql://` o `postgresql+psycopg://` | `postgresql://lugen:lugen@localhost:5432/lugen` |

Con un valor inválido, `lugen config` lo informa en una línea por variable y termina con código 1. Nunca
muestra la contraseña de la base.

## Estructura

Monolito modular: un paquete, `lugen`, y una etapa por módulo.

- `lugen/core/`: lo compartido. Configuración (`config.py`), conexión y modelo de datos (`db.py`) y
  migraciones de Alembic (`migrations/`).
- `lugen/stages/<etapa>/`: una por etapa del pipeline (ingest, filter, script, voice, render, publish), a
  medida que se construyen. Una etapa no importa a otra: se comunican por la base y la cola.
- `lugen/cli.py`: la CLI (`lugen`).

Las capas van de arriba hacia abajo: la CLI usa etapas y núcleo, las etapas usan el núcleo, y el núcleo no
importa a nadie de arriba. Lo controlan los contratos de import-linter en `pyproject.toml` (`lint-imports`).

## Base de datos y migraciones

Postgres guarda el estado de cada pieza de contenido (`content_items`). Las migraciones viven en
`lugen/core/migrations/` y no hay `alembic.ini`: la configuración de Alembic se arma en código con
`lugen.core.db.migration_config(url)`. Por ahora se aplican desde los tests; el comando para aplicarlas a mano
llega con la próxima etapa del núcleo.

## Calidad

CI (GitHub Actions) corre dos jobs en paralelo en cada PR, y los dos tienen que pasar para mergear:

- `calidad`: lint, formato, complejidad y contratos de capas. No necesita base.
- `tests`: unitarios, integración y e2e contra Postgres, en ese orden; si falla un nivel, los siguientes no
  corren. La cobertura se suma entre los tres y se mide al final.

La imagen (`imagen.yml`: build de Docker y `lugen --help` adentro) corre sola cuando el PR toca el
`Dockerfile`, `.dockerignore`, `pyproject.toml` o `uv.lock`, y a mano con
`gh workflow run imagen.yml --ref <rama>`.

Antes de abrir un PR:

```bash
uv run ruff check . && uv run ruff format --check . && uv run complexipy src && uv run lint-imports
uv run coverage run -m pytest && uv run coverage report
```
