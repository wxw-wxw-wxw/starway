# syntax=docker/dockerfile:1
FROM golang:1.26.4-bookworm AS build
WORKDIR /src
COPY starway-backend/go.mod starway-backend/go.sum ./
RUN go mod download
COPY starway-backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /out/server ./cmd/server
RUN CGO_ENABLED=0 go install -tags='no_mysql no_sqlite3 no_mssql no_clickhouse no_ydb no_vertica no_libsql' github.com/pressly/goose/v3/cmd/goose@v3.29.0

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl postgresql-client \
    && rm -rf /var/lib/apt/lists/* && useradd --system --uid 10001 --create-home starway
WORKDIR /app
COPY --from=build /out/server /usr/local/bin/server
COPY --from=build /go/bin/goose /usr/local/bin/goose
COPY starway-backend/migrations/ ./migrations/
COPY deploy/migrate.sh deploy/runtime-grants.sql /opt/starway/
USER 10001:10001
ENTRYPOINT ["server"]
