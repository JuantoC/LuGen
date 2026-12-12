# Desarrollo de LuGen

Cómo instalar, correr y revisar el código. Qué es el proyecto está en el [README principal](../README.md);
cómo se prueba, en [`e2e/README.md`](../e2e/README.md).

## Requisitos

- [Go](https://go.dev/dl/) 1.27 (la versión exacta está en `go.mod`).
- [golangci-lint](https://golangci-lint.run/) 2.16, para el lint local.
- Docker Engine con el plugin Compose: para Postgres y la imagen.

## Instalación local

```bash
docker compose up -d db           # levanta Postgres
go run ./cmd/lugen --help         # ejecuta la CLI
go run ./cmd/lugen config         # muestra la configuración en uso y si la base responde
go build -o lugen ./cmd/lugen     # o compila el binario
```

## Configuración

LuGen no lee el archivo `.env`: la configuración sale de dos variables de entorno, y una variable vacía o
ausente toma su default, pensado para desarrollo local con el Postgres de Compose.

| Variable | Valores | Default |
|---|---|---|
| `LUGEN_ENV` | `dev` o `prod` | `dev` |
| `LUGEN_DATABASE_URL` | URL `postgres://` o `postgresql://` | `postgresql://lugen:lugen@localhost:5432/lugen` |

`lugen config` muestra la configuración en uso (la dirección de la base, sin usuario ni contraseña) y si la
base responde; termina con exit 1 si una variable es inválida o la base no responde. `.env.example` lista las
variables por si querés exportarlas desde tu shell o pasarlas a Compose.

## Docker

Todo LuGen es un solo binario estático en una imagen distroless (unos 5 MB); Compose agrega Postgres.

```bash
docker compose up -d db                  # levanta Postgres
docker compose run --rm lugen --help     # ejecuta la CLI dentro de la imagen
docker compose down                      # apaga todo (los datos quedan en el volumen pgdata)
```

## Estructura

Un módulo de Go con un binario, `lugen`. Monolito modular: una etapa por paquete.

- `cmd/lugen/`: el `main`. Arma las dependencias y llama a la CLI; no tiene lógica.
- `internal/cli/`: los comandos (cobra). Traducen flags y salida.
- `internal/core/<paquete>/`: lo compartido entre etapas (configuración, base y migraciones, cola,
  perfiles de canal), a medida que se construye.
- `internal/stages/<etapa>/`: una por etapa del pipeline (ingest, filter, script, voice, render, publish).
  Una etapa no importa a otra: se comunican por la base y la cola.

Las dependencias van hacia adentro: `cmd` usa la CLI, la CLI usa etapas y núcleo, las etapas usan el núcleo
y el núcleo no importa a nadie de arriba. Lo controla `depguard` en `.golangci.yml`.

## Calidad

CI (GitHub Actions) corre dos jobs en paralelo en cada PR, y los dos tienen que pasar para integrarlo:

- `calidad`: `go mod tidy -diff`, golangci-lint (formato, topes de complejidad, capas, duplicación y errores)
  y `govulncheck`. No necesita base.
- `tests`: unitarios con `-race`, integración y e2e contra Postgres, en ese orden; si falla un nivel, los
  siguientes no corren. La cobertura de los tres se junta al final y tiene un piso de 75 %.

Los topes por función son estrictos: complejidad ciclomática y cognitiva hasta 5, hasta 5 parámetros y
hasta 50 sentencias.

La imagen (`imagen.yml`: build de Docker y `lugen --help` adentro) corre sola cuando el PR toca el
`Dockerfile`, `.dockerignore`, `go.mod` o `go.sum`, y a mano con `gh workflow run imagen.yml --ref <rama>`.

Antes de abrir un PR:

```bash
go mod tidy -diff && golangci-lint run ./...
go test -race ./... && go test -tags integration -p 1 ./... && go test -tags e2e -p 1 ./e2e/...
```
