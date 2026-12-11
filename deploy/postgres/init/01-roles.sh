#!/bin/sh
# Runs once on a fresh Postgres volume as the superuser.
# zaywal_migrator owns the schema and runs goose. zaywal_app has no DDL rights,
# only the DML that each migration grants it.
set -eu
: "${ZAYWAL_MIGRATOR_PASSWORD:?}" "${ZAYWAL_APP_PASSWORD:?}"

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v migrator_pw="$ZAYWAL_MIGRATOR_PASSWORD" -v app_pw="$ZAYWAL_APP_PASSWORD" <<'SQL'
CREATE ROLE zaywal_migrator LOGIN PASSWORD :'migrator_pw';
CREATE ROLE zaywal_app LOGIN PASSWORD :'app_pw' NOSUPERUSER NOCREATEDB NOCREATEROLE;

REVOKE ALL ON DATABASE zaywal FROM PUBLIC;
GRANT CONNECT ON DATABASE zaywal TO zaywal_migrator, zaywal_app;

ALTER SCHEMA public OWNER TO zaywal_migrator;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO zaywal_app;
SQL
