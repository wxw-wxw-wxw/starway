#!/bin/sh
set -eu
case "$GOOSE_DBSTRING" in
  'postgresql://postgres:'*'@postgres:5432/starway?sslmode=disable') ;;
  *) printf 'Refusing migration outside the dedicated Compose database.\n' >&2; exit 1 ;;
esac
export PGCONNECT_TIMEOUT=5
identity=$(psql --dbname="$GOOSE_DBSTRING" --set=ON_ERROR_STOP=1 --tuples-only --no-align \
  --command="SELECT current_database() = 'starway' AND current_user = 'postgres'")
[ "$identity" = t ] || { printf 'Migration target identity rejected.\n' >&2; exit 1; }
goose -dir /app/migrations up
# The fixed grants run only after every old migration has succeeded.
psql --dbname="$GOOSE_DBSTRING" --set=ON_ERROR_STOP=1 --file=/opt/starway/runtime-grants.sql
