#!/bin/sh
# Runs once, when the postgres volume is created. `onemem serve` refuses the
# superuser of this image, so the hub gets its own login. That login is NOINHERIT:
# it holds no privilege until the hub switches to onemem_app or onemem_readonly.
set -eu
psql -v ON_ERROR_STOP=1 -v password="$ONEMEM_SERVE_PASSWORD" --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<'SQL'
CREATE ROLE onemem_app NOLOGIN NOINHERIT;
CREATE ROLE onemem_readonly NOLOGIN;
CREATE ROLE onemem_serve LOGIN NOINHERIT PASSWORD :'password';
GRANT onemem_app, onemem_readonly TO onemem_serve;
SQL
