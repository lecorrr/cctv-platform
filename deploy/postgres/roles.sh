#!/bin/sh
# Runs once, when PostgreSQL creates its data directory.
set -eu

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
    -v ingest="$INGEST_DB_PASSWORD" -v alerter="$ALERTER_DB_PASSWORD" -v api="$API_DB_PASSWORD" <<'SQL'
CREATE ROLE cctv_ingest LOGIN PASSWORD :'ingest';
CREATE ROLE cctv_alerter LOGIN PASSWORD :'alerter';
CREATE ROLE cctv_api LOGIN PASSWORD :'api';
SQL
