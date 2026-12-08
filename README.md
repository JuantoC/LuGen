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
