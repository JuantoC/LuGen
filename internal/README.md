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
go run ./cmd/lugen migrate        # aplica las migraciones pendientes (content_items, articles y la cola de River)
go run ./cmd/lugen profiles       # lista los perfiles de canal embebidos (no necesita base)
go run ./cmd/lugen run dummy --item 1  # corre una sola etapa sobre un ítem ya cargado (necesita la base migrada)
go run ./cmd/lugen drain dummy    # procesa los trabajos pendientes de la etapa y termina (necesita la base migrada)
go build -o lugen ./cmd/lugen     # o compila el binario
```

`lugen drain <etapa>` procesa los trabajos de la cola de esa etapa que ya se pueden correr o que vencen en
segundos, y los que dejó a medias un proceso muerto, recién cuando pasaron más de 70 segundos desde que empezó el
intento: antes no se distinguen de los de otro proceso vivo. No espera los que tienen una hora futura más lejana
ni los que está corriendo otro proceso. Al terminar escribe `drain: <etapa>: <n> completed, <m> failed`. Sale con 1 si
algún trabajo falló (con la causa de uno en stderr) o si no pudo llegar al final: configuración inválida, base
caída o sin migrar, una señal o más de 5 minutos. Todavía ningún comando encola trabajos: sin cargar uno a mano
en `river_job`, informa cero.

## Configuración

LuGen no lee el archivo `.env`: la configuración sale de dos variables de entorno, y una variable vacía o
ausente toma su default, pensado para desarrollo local con el Postgres de Compose.

| Variable | Valores | Default |
|---|---|---|
| `LUGEN_ENV` | `dev` o `prod` | `dev` |
| `LUGEN_DATABASE_URL` | URL `postgres://` o `postgresql://` | `postgresql://lugen:lugen@localhost:5432/lugen` |

Después del `?`, la URL admite los parámetros de conexión de pgx, los `pool_*` y estos de sesión:
`application_name`, `client_encoding`, `lock_timeout`, `options`, `search_path`, `statement_timeout` y
`timezone`. Cualquier otro se rechaza: puede ser un pedazo de una contraseña con un `&` sin escapar.

`lugen config` muestra la configuración en uso (la dirección de la base, sin usuario ni contraseña) y si la
base responde; termina con exit 1 si una variable es inválida o la base no responde. `.env.example` lista las
variables por si querés exportarlas desde tu shell o pasarlas a Compose.

## Perfiles de canal

Cada canal es un archivo `internal/core/profiles/channels/<nombre>.yaml`, embebido en el binario: el nombre
del perfil es el del archivo sin `.yaml`. Campos:

| Campo | Valores | Obligatorio |
|---|---|---|
| `topic` | texto no vacío: el tema del canal | sí |
| `language` | `es` o `en` | sí |
| `publish.network` | `youtube` | sí |
| `publish.mode` | `private`, `unlisted` o `public` | no (default `private`) |
| `source` | la fuente de noticias del canal, con los campos de abajo | no |

La fuente entera es opcional: sin `source`, el perfil es válido y no tiene fuente. Si está, estos son sus campos:

| Campo | Valores | Obligatorio si hay fuente |
|---|---|---|
| `source.name` | texto no vacío: el nombre de la fuente | sí |
| `source.feed_url` | URL `http` o `https` con host: el feed | sí |
| `source.credit` | texto no vacío: el crédito que pide la fuente | sí |
| `source.excluded_title_prefixes` | lista de prefijos de título a excluir, ninguno vacío; entre comillas si llevan `:` o `#` (`"APOD:"`) | no (default: ninguno) |
| `source.min_text_length` | entero desde 1: el largo mínimo del texto, en caracteres | sí |

Una clave desconocida o repetida invalida el archivo. `lugen profiles` lista una línea
`<nombre>: <idioma>: <tema>` por perfil, ordenadas por nombre; si algún perfil es inválido no lista ninguno,
escribe en stderr una línea `profile error: <nombre>: <campo>: <mensaje>` por error (`-` como campo si el
problema es el archivo entero) y termina con exit 1. No lee la configuración ni se conecta a la base.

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
  `dummy` es una etapa de prueba: pasa un ítem de `ingested` a `filtered`. Todavía no hay un comando que cargue
  ítems: para probarla a mano hay que insertar uno en `content_items` con SQL.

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
