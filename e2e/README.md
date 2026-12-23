# Tests de LuGen

Cada test nace de un criterio de aceptación: comprueba algo que el producto tiene que hacer, no cómo está
escrito el código. Se usa la librería estándar (`testing`), sin frameworks de aserciones.

## Niveles

CI los corre en este orden, de lo más barato a lo más caro: unitarios, integración y e2e.

| Nivel | Dónde | Qué prueba | Necesita Postgres |
|---|---|---|---|
| e2e | `e2e/testdata/script/*.txtar` | El binario `lugen` compilado, como lo usaría alguien | Sí |
| Integración | `*_integration_test.go`, al lado del código | Las piezas contra servicios reales: base, migraciones, cola | Sí |
| Unitario | `*_test.go`, al lado del código | Lógica aislada, sin servicios | No |

Los e2e son scripts de [testscript](https://pkg.go.dev/github.com/rogpeppe/go-internal/testscript): cada
archivo `.txtar` corre comandos de `lugen` y compara la salida. Los de integración y e2e llevan una etiqueta
de build (`integration`, `e2e`), así que `go test ./...` corre solo los unitarios.

La base nunca se simula: los tests de integración y e2e van contra un Postgres real.

## Cómo correrlos

```bash
docker compose up -d db                       # Postgres, con lugen_test si el volumen es nuevo
go test -race ./...                           # unitarios, sin base
go test -race -tags integration -p 1 ./...    # unitarios e integración
go test -tags e2e -p 1 ./e2e/...              # e2e: compila lugen y corre los scripts
```

`-p 1` corre un paquete a la vez: los tests de integración y e2e comparten la base y en paralelo se pisan.

Si el volumen `pgdata` ya existía, la base de tests se crea una sola vez con
`docker compose exec db createdb -U lugen lugen_test`.

## Cobertura

Cada nivel escribe sus datos en un directorio y `go tool covdata` los suma. Los e2e cuentan porque
`e2e/main_test.go` compila `lugen` con `-cover` cuando `GOCOVERDIR` está definido. Los e2e van con
`-count=1`: si el test no cambió, Go devuelve el resultado guardado sin correrlo y la cobertura no se escribe.

```bash
mkdir -p cov/unit cov/integration cov/e2e
go test -covermode=atomic -coverpkg=./... ./... -args -test.gocoverdir="$PWD/cov/unit"
go test -tags integration -p 1 -covermode=atomic -coverpkg=./... ./... -args -test.gocoverdir="$PWD/cov/integration"
GOCOVERDIR="$PWD/cov/e2e" go test -tags e2e -p 1 -count=1 ./e2e/...
go tool covdata percent -i=cov/unit,cov/integration,cov/e2e
```

## Base de tests

Los tests usan `LUGEN_TEST_DATABASE_URL`, que por defecto es
`postgresql://lugen:lugen@localhost:5432/lugen_test`. En CI es un servicio `postgres:17` con esa misma base.

Los tests borran y recrean todas las tablas. Por eso se niegan a correr contra una base cuyo nombre no
empiece con `lugen_test`.
