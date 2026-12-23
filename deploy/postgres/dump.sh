#!/bin/sh
# Copies the database into the work folder. It runs in the image of PostgreSQL, see postgres-client in compose.yaml.
set -eu
umask 077
# Not compressed, because then restic finds what is the same as last time. It compresses the rest itself.
pg_dump --format=custom --compress=0 --file=/work/postgres.dump.partial
mv /work/postgres.dump.partial /work/postgres.dump
