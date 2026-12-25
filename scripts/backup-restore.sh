#!/usr/bin/env bash
# Backup and restore for OneMem. Requires psql, pg_dump and pg_restore.
# DSN is the schema owner's. Never run restore against a live database you cannot
# lose. A restore creates missing roles and the vector extension; when the owner may
# not do that, an administrator runs scripts/roles.sql first.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)

usage() {
  cat <<'EOF'
usage:
  backup-restore.sh backup  --pg DSN OUTDIR
  backup-restore.sh restore --pg DSN FILE
EOF
  exit 2
}

[ $# -ge 1 ] || usage
cmd=$1; shift

case "$cmd" in
  backup)
    mode=$1; target=$2; out=$3
    mkdir -p "$out"
    stamp=$(date -u +%Y%m%dT%H%M%SZ)
    if [ "$mode" = "--pg" ]; then
      file="$out/onemem-$stamp.dump"
      # Row security applies to an owner that is not a superuser, and pg_dump then
      # refuses unless it is told to dump what the policies show. The owner's policy
      # shows everything; any other login would write a dump with rows missing.
      whole=$(psql "$target" -Atqc "SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user")
      owner=$(psql "$target" -Atqc "SELECT pg_has_role(current_user, 'onemem_owner', 'USAGE') AND pg_has_role(current_user, relowner, 'USAGE') FROM pg_class WHERE oid = 'onemem.events'::regclass")
      [ "$owner" = t ] || { echo "backup: use the schema owner's DSN; this login would not see every row" >&2; exit 1; }
      rls=()
      [ "$whole" = t ] || rls=(--enable-row-security)
      pg_dump --format=custom --no-owner ${rls[@]+"${rls[@]}"} --dbname "$target" --file "$file"
      echo "backup: $file"
    else
      usage
    fi
    ;;
  restore)
    mode=$1; target=$2; file=$3
    if [ "$mode" = "--pg" ]; then
      # Only an administrator may create or comment on the extension, so it is not
      # taken from the dump.
      psql "$target" -qf "$here/roles.sql"
      list=$(mktemp)
      sql=$(mktemp)
      trap 'rm -f "$list" "$sql"' EXIT
      pg_restore --list "$file" | grep -v ' EXTENSION ' > "$list"
      # The whole script first: a dump that breaks off must not reach the database.
      pg_restore --no-owner --use-list "$list" --file "$sql" "$file"
      # The schema is dropped as a whole, because it may be newer than the dump and
      # hold tables that the dump does not know. All or nothing: half a restore looks
      # like a database that works.
      psql "$target" -qX -v ON_ERROR_STOP=1 --single-transaction \
        -c 'SET client_min_messages = warning' -c 'DROP SCHEMA IF EXISTS onemem CASCADE' -f "$sql" > /dev/null
      echo "restore: pg done"
    else
      usage
    fi
    ;;
  *) usage ;;
esac
