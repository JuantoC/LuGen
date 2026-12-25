# LuGen

LuGen es un pipeline para convertir publicaciones científicas recientes en videos cortos para YouTube
Shorts, sin intervención humana: busca la novedad, decide si vale la pena, escribe el guion, le pone voz, arma
el video y lo publica.

La meta del MVP es un video por día, por canal, sobre un tema de nicho que se actualiza seguido. Los primeros
candidatos son la ciencia del ejercicio y la astronomía, en español y en inglés. Las fuentes en evaluación
incluyen PubMed, arXiv, la NASA y la ESA.

## La idea

En temas como el entrenamiento o el espacio salen papers y anuncios todas las semanas. LuGen lee esas
fuentes y convierte cada novedad que pasa el filtro en un video corto.

Cada video tiene que aportar un ángulo propio y citar su fuente. Leer un artículo en voz alta no alcanza:
YouTube considera "contenido inauténtico" al que solo resume textos de otros, y no lo monetiza. Por eso el
guion pasa por validaciones antes de convertirse en video, y cada video se marca como contenido sintético al
subirlo. En los temas de salud, el video presenta el estudio que cita; no da consejos.

## Cómo funciona

Cada pieza de contenido pasa por seis etapas, y cada una deja su resultado guardado antes de pasarla a la
siguiente:

1. **Ingesta**: trae las novedades de las fuentes de cada canal y descarta las repetidas.
2. **Filtro**: un modelo de lenguaje decide si la novedad da para un video; si no, queda descartada con su
   motivo.
3. **Guion**: escribe el texto en bloques cortos, con un gancho al principio y una duración pensada para
   Shorts.
4. **Voz**: narra el guion con voz sintética.
5. **Video**: arma el video vertical con fondo, subtítulos y el audio normalizado.
6. **Publicación**: lo sube a YouTube.

Si una etapa falla, la pieza queda marcada con el motivo y no se publica nada a medias. Cada canal es un
perfil con su tema, su idioma, sus fuentes y su voz, así que sumar un canal es sumar un perfil.

## Estado

En construcción, de abajo hacia arriba: cada fase termina con algo que se puede correr y probar solo.

| Fase | Qué agrega | Estado |
|---|---|---|
| 0. Base | Proyecto, CLI, Docker y CI | Hecha |
| 1. Núcleo | Base de datos, cola de trabajo, perfiles de canal | Hecha |
| 2. Ingesta | Trae las notas nuevas de la fuente de un canal y descarta las que no sirven | Hecha |
| 3 a 7 | Una por etapa: filtro, guion, voz, video, publicación | Pendientes |
| 8. Diario | Un video por día y por canal, sin intervención | Pendiente |
| 9. Nube | Correr fuera de una máquina local, con costo casi nulo cuando no trabaja | Pendiente |

El estilo visual y la voz se eligen durante la construcción, comparando opciones.

## Con qué está hecho

Go, Postgres y FFmpeg. LuGen es un solo binario en una imagen de Docker pensada para correr bajo demanda:
arranca, procesa lo pendiente y se apaga. La cola de trabajo vive en el mismo Postgres, con River.

El código se escribe con un pipeline de agentes de IA con reglas estrictas: los tests salen de criterios de
aceptación y los escribe un agente distinto del que implementa, y todo cambio pasa por revisión y por topes
de complejidad y cobertura antes de entrar.

## Para desarrollar

- [`internal/README.md`](internal/README.md): instalación, estructura del código y calidad.
- [`e2e/README.md`](e2e/README.md): cómo se prueba y cómo correr los tests.

## Licencia

[Apache 2.0](LICENSE).
