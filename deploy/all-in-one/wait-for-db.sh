#!/bin/sh
set -e

# Wait for PostgreSQL to be ready, then exec the provided command.
# (#44 R19) pg_isready alone is NOT sufficient on a fresh boot: it goes green
# during postgres-start.sh's TEMPORARY init server (initdb -> CREATE ROLE/
# DATABASE -> pg_ctl stop -> final start). A command started in that window
# dies mid-stream against the stopping server (migrations' psql broke pipe,
# and with autorestart=false the schema was never applied). Also require an
# actual login as the app role against the app database - only the FINAL
# server with role ggid + database ggid passes this probe.
MAX_TRIES=60
TRIES=0

until pg_isready -h 127.0.0.1 -p 5432 -q && psql -h 127.0.0.1 -U "$DB_USER" -d "$DB_DATABASE" -q -c 'SELECT 1' >/dev/null 2>&1; do
    TRIES=$((TRIES + 1))
    if [ "$TRIES" -ge "$MAX_TRIES" ]; then
        echo "Timed out waiting for PostgreSQL (ready probe: role ${DB_USER:-unset} db ${DB_DATABASE:-unset})"
        exit 1
    fi
    echo "Waiting for PostgreSQL... ($TRIES/$MAX_TRIES)"
    sleep 1
done

echo "PostgreSQL is ready, starting: $*"
exec "$@"
