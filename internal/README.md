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
go run ./cmd/lugen migrate        # aplica las migraciones pendientes (content_items, articles, filter_results y la cola de River)
go run ./cmd/lugen profiles       # lista los perfiles de canal embebidos (no necesita base)
go run ./cmd/lugen ingest astro-es  # trae las notas nuevas de la fuente del perfil (necesita la base migrada)
go run ./cmd/lugen run filter --item 1  # juzga con Claude una nota ya cargada (necesita la base migrada y `claude` con sesión)
go run ./cmd/lugen drain filter   # juzga con Claude todas las notas que encoló ingest (necesita la base migrada y `claude` con sesión)
go build -o lugen ./cmd/lugen     # o compila el binario
```

`lugen ingest <perfil>` lee el feed de la fuente del perfil y guarda en `articles` las notas nuevas de los últimos 7
días, cada una con su ítem en `content_items`: `ingested`, o `rejected` con su motivo si el título empieza con un
prefijo excluido (`excluded title prefix`) o el texto no llega al largo mínimo (`text too short`). En la misma
transacción encola un trabajo de `filter` por cada nota `ingested`, que después procesa `lugen drain filter`; las
guardadas antes de que existiera la cola no tienen trabajo y se juzgan con `lugen run filter`. Correrlo de nuevo no
repite ni cambia lo guardado, ni encola otra vez. Necesita la base migrada (`lugen migrate`). Al terminar escribe
`ingest: <perfil>: <n> new, <n> rejected, <n> already known, <n> ignored`; las ignoradas son las viejas, las de fecha
futura y las que no traen fecha, título o URL válidos, y no se guardan. Lee hasta 20 páginas del feed: si quedaban más,
guarda lo leído y avisa en stderr con `ingest warning: `. Guarda todo o nada: sale con 1, sin guardar, si la
configuración o un perfil es inválido, si el perfil no existe o no tiene fuente, si la base no responde o está sin
migrar, si la fuente falla (caída después de 3 intentos, un estado de error, algo que no es RSS, un feed vacío o una
página de más de 10 MB), si ninguna nota no excluida de los 7 días llega al largo mínimo, o con una señal o más de 5
minutos.

`lugen run filter --item <id>` le pide a Claude que juzgue una nota `ingested` y la deja en `filtered`, o en `rejected`
con su motivo: `repeated story` si cuenta lo mismo que otra del mismo perfil aceptada en los últimos 14 días, o
`score too low` si el puntaje no llega al mínimo del perfil. Guarda el juicio en `filter_results`. Necesita
[`claude`](https://code.claude.com/docs/en/overview) instalado y con sesión iniciada (la imagen de Docker no lo trae), la
base migrada y un perfil con sección `filter`. Cada corrida hace una sola pregunta, que gasta cupo de la suscripción, y
espera hasta 60 segundos. Al terminar escribe `run: filter: item <id>: <estado>`; si el filtro ya había decidido la nota,
informa su estado sin volver a preguntar. Sale con 1, y deja la nota como estaba, si la configuración o un perfil es
inválido, si el ítem no existe, no tiene nota o está en un estado que el filtro no procesa, si su perfil no existe o no
tiene `filter`, si la base falla, si Claude no está disponible o no responde con el formato, si mientras tanto otro
proceso aceptó otra nota del mismo perfil (hay que volver a correrlo, para compararla también con esa), o con una señal.

`lugen drain <etapa>` procesa los trabajos de la cola de esa etapa que ya se pueden correr o que vencen en
segundos, y los que dejó a medias un proceso muerto, recién cuando pasaron más de 70 segundos desde que empezó el
intento: antes no se distinguen de los de otro proceso vivo. No espera los que tienen una hora futura más lejana
ni los que está corriendo otro proceso. Al terminar escribe `drain: <etapa>: <n> completed, <m> failed`. Sale con 1 si
algún trabajo falló (con la causa de uno en stderr) o si no pudo llegar al final: configuración o un perfil inválido
(una línea `profile error: ` por error, sin tocar la base), base caída o sin migrar, una señal o más de 5 minutos. Si no
llega al final no escribe el conteo, aunque haya procesado trabajos. Hoy la única etapa es `filter`.

`lugen drain filter` juzga las notas que encoló `lugen ingest`, de a una para que cada una se compare con las ya
aceptadas, y las deja como `run filter`; un rechazo cuenta como completado. Una nota que ya no está en `ingested` se
completa sin preguntar. A unos 4 o 5 segundos por nota, el plazo de 5 minutos alcanza para unas 60: si quedan más,
termina con exit 1 y alcanza con volver a correrlo. Cuando algo falla:

| Caso | Qué pasa |
|---|---|
| Claude no está disponible (sin sesión, límite de uso, sin `claude` instalado o sin respuesta en 60 segundos) | A la tercera pregunta seguida termina con `drain error: ` y exit 1. Las notas siguen en `ingested` con su trabajo pendiente y sin gastar intentos: alcanza con correrlo más tarde |
| Claude responde sin el formato, o agota sus propios reintentos sin lograrlo | Vuelve a preguntar, hasta 3 intentos; después la nota queda `failed` con motivo `no structured answer` |
| Mientras Claude respondía, otro proceso aceptó otra nota del mismo perfil | Si Claude aceptó la nota, no guarda ese juicio: vuelve a preguntar en el mismo `drain`, ya con el título nuevo. No gasta un intento ni cuenta como fallido |
| La nota no tiene artículo, o su perfil no existe o no tiene `filter` | Queda `failed` sin preguntar, con motivo `no article`, `unknown profile` o `no filter in the profile` |
| La base falla al leer la nota, o al guardar el juicio o el paso a `failed` | Cuenta como fallido, la nota sigue en `ingested` y su trabajo se reintenta. Si era el último intento, se puede volver a correr a los 10 minutos. Si la base se cayó y no pudo ni anotar la falla, lo retoma un `drain` posterior, pasados más de 70 segundos; solo si eso agota los 3 intentos el trabajo se descarta, y la nota se juzga con `lugen run filter` |

Para recuperar una nota que quedó `failed` por un perfil mal configurado (`unknown profile` o
`no filter in the profile`):

1. Corregir el perfil en `internal/core/profiles/channels/` y recompilar, porque va embebido en el binario (`go run` ya
   lo hace).
2. Volver el ítem a `ingested` en la base. Con la de Compose, para el ítem 1:

   ```bash
   docker compose exec db psql -U lugen -d lugen \
     -c "UPDATE content_items SET status = 'ingested', status_reason = NULL WHERE id = 1 AND status = 'failed'"
   ```

3. Juzgarla con `lugen run filter --item 1`: su trabajo en la cola ya se canceló, así que `drain filter` no la toma.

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
| `filter` | cómo juzgar las notas del canal, con los campos de abajo | no |

La fuente entera es opcional: sin `source`, el perfil es válido y no tiene fuente. Si está, estos son sus campos:

| Campo | Valores | Obligatorio si hay fuente |
|---|---|---|
| `source.name` | texto no vacío: el nombre de la fuente | sí |
| `source.feed_url` | URL `http` o `https` con host: el feed | sí |
| `source.credit` | texto no vacío: el crédito que pide la fuente | sí |
| `source.excluded_title_prefixes` | lista de prefijos de título a excluir, ninguno vacío; entre comillas si llevan `:` o `#` (`"APOD:"`) | no (default: ninguno) |
| `source.min_text_length` | entero desde 1: el largo mínimo del texto, en caracteres | sí |

`filter` también es opcional: sin él, el perfil es válido, `lugen run filter` no procesa sus notas y
`lugen drain filter` las deja en `failed`. Si está, los dos campos son obligatorios:

| Campo | Valores |
|---|---|
| `filter.audience` | texto no vacío: el público del canal, que Claude tiene en cuenta al juzgar |
| `filter.min_score` | entero de 1 a 5: el puntaje desde el que una nota pasa |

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
