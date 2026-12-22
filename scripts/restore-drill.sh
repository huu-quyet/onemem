#!/usr/bin/env bash
# Restore drill: back up a migrated Postgres database with backup-restore.sh,
# restore it into a scratch database, then require `onemem doctor` to report
# the full migration set, forced RLS and matching vector column widths on the
# restored copy. Run at release (see .github/workflows/release.yml).
#
# Environment:
#   ONEMEM_DRILL_PG_DSN  DSN of the source database (owner login, already migrated)
#   ONEMEM_BIN           path to the onemem binary (default: onemem on PATH)
# Needs: pg_dump, pg_restore, psql, jq.
set -euo pipefail

: "${ONEMEM_DRILL_PG_DSN:?set ONEMEM_DRILL_PG_DSN to the source database DSN}"
bin=${ONEMEM_BIN:-onemem}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
stamp=$(date -u +%Y%m%d%H%M%S)
scratch="onemem_drill_${stamp}"

# Derive the scratch DSN by swapping the database name in the source DSN.
base=${ONEMEM_DRILL_PG_DSN%%\?*}
query=""
case "$ONEMEM_DRILL_PG_DSN" in *\?*) query="?${ONEMEM_DRILL_PG_DSN#*\?}" ;; esac
scratch_dsn="${base%/*}/${scratch}${query}"
admin_dsn="${base%/*}/postgres${query}"

cleanup() {
  psql "$admin_dsn" -qc "DROP DATABASE IF EXISTS ${scratch}" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

echo "drill: backing up"
dump=$("$here/backup-restore.sh" backup --pg "$ONEMEM_DRILL_PG_DSN" "$work" | sed -n 's/^backup: //p')
test -s "$dump" || { echo "drill: backup produced no file" >&2; exit 1; }

echo "drill: restoring into ${scratch}"
psql "$admin_dsn" -qc "CREATE DATABASE ${scratch}"
# The vector extension is not part of the dump's schema ownership; create it
# first so restored vector columns resolve.
psql "$scratch_dsn" -qc "CREATE EXTENSION IF NOT EXISTS vector"
"$here/backup-restore.sh" restore --pg "$scratch_dsn" "$dump"

echo "drill: doctor on the restored copy"
report=$(ONEMEM_AUTH_MODE=hub_managed ONEMEM_DB_URL="$scratch_dsn" "$bin" doctor --json || true)
fail=0
for check in schema rls vector; do
  status=$(echo "$report" | jq -r --arg n "$check" '[.checks[] | select(.name == $n)][0].status // "missing"')
  detail=$(echo "$report" | jq -r --arg n "$check" '[.checks[] | select(.name == $n)][0].detail // ""')
  echo "  ${check}: ${status} ${detail}"
  [ "$status" = "ok" ] || fail=1
done
[ "$fail" = 0 ] || { echo "drill: FAILED" >&2; exit 1; }
echo "drill: ok"
