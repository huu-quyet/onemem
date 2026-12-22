#!/usr/bin/env bash
# Backup and restore drill for OneMem. Requires pg_dump and pg_restore.
# Never run restore against a live database you cannot lose.
set -euo pipefail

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
      pg_dump --format=custom --no-owner --dbname "$target" --file "$file"
      echo "backup: $file"
    else
      usage
    fi
    ;;
  restore)
    mode=$1; target=$2; file=$3
    if [ "$mode" = "--pg" ]; then
      pg_restore --clean --if-exists --no-owner --dbname "$target" "$file"
      echo "restore: pg done"
    else
      usage
    fi
    ;;
  *) usage ;;
esac
