#!/bin/bash
# GGID Database Migration Script.
#
# (#845 R56) This script used to replay a hand-maintained list of 13
# service-track migration files that had drifted (missing 5 files; the
# produced schema lacked sessions.jti/token_exp and the SCIM tables, so
# oauth's offline_access refresh-token flow and auth's CAE jti path both
# broke) - a third migration track beside compose and kustomize, with no
# CI guard. It now replays deploy/migrations/*.sql in NUMERIC version
# order with the same schema_migrations bookkeeping the compose migrate
# service uses (#344), so every track converges on one schema truth.
#
# Usage: bash deploy/migrate.sh [DB_URL]
#   DB_URL defaults to $GGID_DATABASE_URL, then
#   postgres://ggid:ggid@127.0.0.1:5432/ggid?sslmode=disable
set -euo pipefail

DB_URL="${1:-${GGID_DATABASE_URL:-postgres://ggid:ggid@127.0.0.1:5432/ggid?sslmode=disable}}"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
MIGRATIONS_DIR="$SCRIPT_DIR/migrations"

echo "=== GGID Database Migration ==="
echo "Database: $DB_URL"
echo ""

psql "$DB_URL" -q -c "CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())"

# Legacy guard (mirrors the compose migrate service, #344): a schema that
# predates version tracking would make 001_all_up.sql conflict on existing
# tables. Require an explicit baseline instead of half-applying.
TABLES=$(psql "$DB_URL" -t -c "SELECT count(*) FROM information_schema.tables WHERE table_schema='public'" | tr -d ' ')
RECORDED=$(psql "$DB_URL" -t -c "SELECT count(*) FROM schema_migrations" | tr -d ' ')
if [ "$TABLES" -gt 1 ] && [ "$RECORDED" -eq 0 ]; then
  echo 'ERROR: existing schema without migration history. This database was likely created by an older track (old migrate.sh service-file list, or manual setup). Baseline it first:' >&2
  echo "  psql \"$DB_URL\" -c \"INSERT INTO schema_migrations(version) SELECT generate_series(1, <highest already-applied version>)\"" >&2
  echo 'then re-run this script to apply the rest.' >&2
  exit 1
fi

# (#13) Apply in NUMERIC version order - the shell glob is lexical
# (01_all_up.sql sorts AFTER 010_itdr.sql) and later migrations ALTER
# tables earlier ones create, so fresh installs abort on lexical order.
for f in $(ls "$MIGRATIONS_DIR"/*.sql | sed 's|.*/||' | sort -n | sed "s|^|$MIGRATIONS_DIR/|"); do
  V=$(basename "$f" | sed 's|_.*||')
  APPLIED=$(psql "$DB_URL" -t -A -c "SELECT count(*) FROM schema_migrations WHERE version = $V")
  if [ "$APPLIED" != "0" ]; then
    echo "SKIP: $f (version $V already applied)"
    continue
  fi
  echo "RUN:  $f"
  psql "$DB_URL" -v ON_ERROR_STOP=1 -q -f "$f" && \
    psql "$DB_URL" -q -c "INSERT INTO schema_migrations(version) VALUES ($V) ON CONFLICT DO NOTHING"
done

echo ""
echo "=== Seeding default tenant ==="
psql "$DB_URL" -v ON_ERROR_STOP=1 -c "
INSERT INTO tenants (id, name, slug, plan, status, max_users)
VALUES ('00000000-0000-0000-0000-000000000001', 'Default', 'default', 'enterprise', 'active', 10000)
ON CONFLICT (slug) DO NOTHING;
" -q

echo ""
echo "=== Migration complete ==="
