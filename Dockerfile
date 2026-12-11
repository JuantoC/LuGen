FROM golang:1.27.5-trixie AS build

WORKDIR /src

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=bind,source=go.mod,target=go.mod \
    --mount=type=bind,source=go.sum,target=go.sum \
    go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/lugen ./cmd/lugen

FROM gcr.io/distroless/static-debian13:nonroot

COPY --from=build /out/lugen /lugen

ENTRYPOINT ["/lugen"]
CMD ["--help"]
