#!/bin/sh
set -eu
# Runs only on the new named volume. Variables are SQL quoted by psql, not shell SQL.
psql --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" --set=ON_ERROR_STOP=1 \
  --set=app_password="$DB_APP_PASSWORD" --set=reader_password="$DB_READER_PASSWORD" <<'SQL'
CREATE ROLE starway_app LOGIN PASSWORD :'app_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE starway_reader LOGIN PASSWORD :'reader_password' NOSUPERUSER NOCREATEDB NOCREATEROLE;
REVOKE ALL ON DATABASE starway FROM PUBLIC;
GRANT CONNECT ON DATABASE starway TO starway_app, starway_reader;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO starway_app, starway_reader;
ALTER ROLE starway_reader SET default_transaction_read_only = on;
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO starway_app;
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO starway_app;
SQL
