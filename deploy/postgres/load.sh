#!/bin/sh
# Loads the copy of the database from the work folder. The present database keeps its place until the other one is
# complete, and stays as cctv_before_restore until the next time. It runs in the image of PostgreSQL, while the services
# are stopped.
set -eu
export PGOPTIONS='-c client_min_messages=warning' # not a word about what is not there
sql() { psql --quiet --no-psqlrc --set ON_ERROR_STOP=1 --dbname=postgres "$@"; }

sql --command 'DROP DATABASE IF EXISTS cctv_restored' --command 'CREATE DATABASE cctv_restored'
pg_restore --exit-on-error --no-owner --single-transaction --dbname=cctv_restored /work/postgres.dump
sql --command 'DROP DATABASE IF EXISTS cctv_before_restore WITH (FORCE)'
sql --single-transaction <<'SQL'
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'cctv' \g /dev/null
ALTER DATABASE cctv RENAME TO cctv_before_restore;
ALTER DATABASE cctv_restored RENAME TO cctv;
SQL
