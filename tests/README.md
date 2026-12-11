# Tests de LuGen

Cada test nace de un criterio de aceptación: comprueba algo que el producto tiene que hacer, no cómo está
escrito el código.

## Niveles

CI los corre en este orden, de lo más barato a lo más caro: unitarios, integración y e2e.

| Carpeta | Qué prueba | Necesita Postgres |
|---|---|---|
| `tests/e2e/` | La CLI de punta a punta, como la usaría alguien | Sí |
| `tests/integration/` | Las piezas contra servicios reales: migraciones y base | Sí |
| `tests/unit/` | Lógica aislada, sin servicios | No |

La base nunca se simula: los tests de integración y e2e van contra un Postgres real.

## Cómo correrlos

```bash
docker compose up -d db                                          # Postgres, con lugen_test si el volumen es nuevo
uv run pytest                                                    # toda la suite
uv run pytest tests/unit                                         # solo unitarios, sin base
uv run coverage run -m pytest && uv run coverage report          # con cobertura (piso: 75 %)
```

Si el volumen `pgdata` ya existía, la base de tests se crea una sola vez con
`docker compose exec db createdb -U lugen lugen_test`.

## Base de tests

Los tests usan `LUGEN_TEST_DATABASE_URL`, que por defecto es
`postgresql://lugen:lugen@localhost:5432/lugen_test`. En CI es un servicio `postgres:17` con esa misma base.

Los tests borran y recrean sus tablas: nunca apuntes esa variable a una base con datos que importen.
