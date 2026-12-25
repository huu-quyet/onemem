-- The cluster-wide roles OneMem needs, and the extension its schema uses. A dump
-- holds neither, so a restore on a new cluster needs this first. An administrator
-- can also run it before `onemem migrate` when the schema owner may not create
-- roles or extensions. Safe to repeat.
--
--   psql "$ADMIN_DSN" -v owner=LOGIN -f scripts/roles.sql
--
-- Run it in the target database. "owner" is the login that owns, or will own, the
-- schema; without it the current login is used.
\set ON_ERROR_STOP on
\if :{?owner}
\else
  SELECT current_user AS owner \gset
\endif

SELECT format('CREATE ROLE %I %s', name, options)
  FROM (VALUES ('onemem_app', 'NOLOGIN NOINHERIT'),
               ('onemem_readonly', 'NOLOGIN'),
               ('onemem_owner', 'NOLOGIN')) AS v(name, options)
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = name)
\gexec

SELECT format('GRANT onemem_owner TO %I WITH INHERIT TRUE', :'owner')
 WHERE NOT pg_has_role(:'owner', 'onemem_owner', 'USAGE')
\gexec

SELECT format('GRANT onemem_app TO %I WITH INHERIT FALSE, SET TRUE', :'owner')
 WHERE NOT pg_has_role(:'owner', 'onemem_app', 'SET')
\gexec

CREATE EXTENSION IF NOT EXISTS vector;
