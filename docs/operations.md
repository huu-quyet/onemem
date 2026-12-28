# Operations

This page is for the person who runs a OneMem server: installing it, upgrading
it, backing it up, and responding when something breaks.

**Related:** [configuration.md](configuration.md) (every setting),
[identity-modes.md](identity-modes.md) (choosing how people and services log in),
[api.md](api.md) (what clients call).

## 1. The binary

OneMem ships as one binary, `onemem`. It has a server mode and several
administration commands. Run `onemem --help` and `onemem <command> --help` for
the flags of each command.

```text
onemem serve     HTTP API, MCP endpoint and background workers
onemem migrate   apply the database schema
onemem doctor    check the installation
onemem policy    show and apply memory policy on a server
onemem export    write a readable copy of memory (embedded mode)
onemem version   print the version
```

The only required dependency is PostgreSQL 16 with the pgvector extension. Every
deployment mode uses the same database. Qdrant or Milvus can take over vector
search; see [section 7.5](#75-vector-index-in-qdrant-or-milvus).

## 2. Configuration

All settings are environment variables or `serve` flags. The full list, with
defaults, is in [configuration.md](configuration.md#2-process-settings). Two
rules matter for operations:

- In the `federated` and `hub_managed` modes the server connects as a restricted
  login. It refuses a superuser, a login
  that bypasses row level security, and a login that owns the schema. Use the
  owner connection only for migrations and administration. The `embedded` mode
  accepts an owner login, and `onemem doctor` warns about it.
- Keep secrets, such as the database password, token keys and the encryption key,
  in your secret store or environment. Do not put them in files that are
  committed to version control.

## 3. Deploy

Pick the setup that matches your situation. All three use the same binary and
the same schema.

| Situation | Setup | Auth mode |
|---|---|---|
| One person on one machine | [3.1 Local](#31-local-or-desktop-embedded) | `embedded` |
| A team on one virtual machine | [3.2 Docker Compose](#32-one-virtual-machine-with-docker-compose) | `hub_managed` or `federated` |
| A team with a managed database | [3.3 Binary with managed PostgreSQL](#33-one-virtual-machine-with-managed-postgresql) | `hub_managed` or `federated` |

### 3.1 Local or desktop (embedded)

```bash
docker run -d --name onemem-pg -e POSTGRES_PASSWORD=change-me \
  -p 127.0.0.1:5432:5432 -v onemem-pg:/var/lib/postgresql/data pgvector/pgvector:0.8.7-pg16

export ONEMEM_DB_URL='postgres://postgres:change-me@127.0.0.1:5432/postgres?sslmode=disable'
onemem migrate
ONEMEM_AUTH_MODE=embedded ONEMEM_POLICY_FILE=./onemem.json onemem serve
```

- The server listens on loopback only and needs no token.
- `migrate` creates the embedded tenant and user, both named `local`.
- Any PostgreSQL 16 server with pgvector works. Docker is only the quickest way to get one.

### 3.2 One virtual machine with Docker Compose

The file [`deploy/compose/compose.yaml`](../deploy/compose/compose.yaml) starts
three services: PostgreSQL, a one-shot `migrate` job that runs as the database
owner, and `onemem`, which connects as the restricted login `onemem_serve` after
the migration succeeds. The API is published on `127.0.0.1:8080`. Put a reverse
proxy with TLS in front of it.

Create the files Compose reads. None of them is committed to the repository.

```bash
cd deploy/compose
# .env: read by Compose only. Set the two database passwords and the auth mode.
#   POSTGRES_PASSWORD=...          letters, digits, "-", "." and "_" only
#   ONEMEM_SERVE_PASSWORD=...      same rule
#   ONEMEM_AUTH_MODE=hub_managed   or federated; default is federated
#   For federated also: ONEMEM_JWKS_URL, ONEMEM_JWT_ISSUER, ONEMEM_JWT_AUDIENCE
# onemem.env: optional. Other server settings, such as ONEMEM_LOG_LEVEL.
docker compose up -d --build
```

- A password becomes part of a database URL. Use only the characters listed above.
- Do not publish PostgreSQL outside the Compose network.
- `init-roles.sh` creates the restricted login when the database volume is first
  created. If you change the serve password later, change it in the database too.
- For `hub_managed`, create the first tenant and user with the owner connection,
  then issue a token. See [identity-modes.md](identity-modes.md#43-hub-managed).
  The command runs the same image with the owner connection string:

  ```bash
  docker compose run --rm --no-deps -e ONEMEM_AUTH_MODE=hub_managed migrate \
    tenant create --db-url "$OWNER_DSN" --slug acme --name Acme
  ```

### 3.3 One virtual machine with managed PostgreSQL

```bash
ONEMEM_AUTH_MODE=federated \
ONEMEM_DB_URL='postgres://onemem_serve:...@db.example.com:5432/onemem?sslmode=require' \
ONEMEM_JWKS_URL='https://idp.example.com/.well-known/jwks.json' \
ONEMEM_JWT_ISSUER='https://idp.example.com' \
onemem serve
```

- Run the server under a service manager. [`deploy/systemd/onemem.service`](../deploy/systemd/onemem.service)
  is a hardened example. It runs migrations before start and stores the cache in
  `/var/cache/onemem`.
- Run one server process per database. A second process refuses to start while
  the first holds the database lock.
- Create the schema owner and the serving login once. The restore and role
  script [`scripts/roles.sql`](../scripts/roles.sql) creates the roles that the
  schema needs. Migrate with the owner connection, then serve with the restricted
  login.

  ```bash
  psql "$ADMIN_DSN" -c 'CREATE DATABASE onemem OWNER onemem_admin'
  psql "$ADMIN_DSN_ON_ONEMEM" -v owner=onemem_admin -f scripts/roles.sql
  ONEMEM_DB_URL="$OWNER_DSN" onemem migrate
  psql "$ADMIN_DSN" -c "CREATE ROLE onemem_serve LOGIN NOINHERIT PASSWORD '...'" \
    -c 'GRANT onemem_app, onemem_readonly TO onemem_serve'
  ```

- A role with `CREATEROLE` can let `migrate` create the roles itself. It still
  needs the `vector` extension installed.

### 3.4 Kubernetes

Use Kubernetes only when you need it for scheduling or isolation. OneMem does not
need it for availability: one database supports one running server, and a second
server refuses to start while the first holds the lock. Run one replica, use a
recreate rollout strategy, run migrations as a separate job, and point the
readiness probe at `/readyz`.

### 3.5 One virtual machine per tenant

Use `embedded` for a single user and `federated` or `hub_managed` for several
users or single sign-on. Each machine needs its own database. Do not point two
servers at one database.

### 3.6 The web interface

Releases and the Docker image serve a web interface at `/ui/`. It shows sessions by time,
the turns and runs of a session, their events, what was recalled, and the facts, decisions,
lessons and candidates written from them. It only reads. Your own build has it after
`make build-ui`, which needs Node 22.12 or later and pnpm.

- An embedded server without a token shows the memory of its one user straight away.
- Every other server asks for a token and shows what that token may read. For an application's token, name the user as well; the user must already have something stored. The server keeps the token in memory and gives the browser a cookie that lasts 12 hours, or until the token expires or is revoked. A user can have 10 sessions; the oldest makes room. A restart signs everybody out.
- A person sees their own memory. There is no view of somebody else's.
- Behind a proxy, serve it over HTTPS and pass on the original `Host` and `X-Forwarded-Proto`. The interface refuses requests whose `Origin` is another host.
- Browsers send cookies to every port of a host. Do not run it on a host name that you share with programs you do not trust.
- With several server processes, send a browser to the same one each time.
- `ONEMEM_UI=false` turns it off.

## 4. Migrate

```bash
ONEMEM_DB_URL=postgres://... onemem migrate
onemem migrate --db-url postgres://...   # same, as a flag
```

- Migration uses the owner connection. The order is `--db-url`, then
  `ONEMEM_ADMIN_DB_URL`, then `ONEMEM_DB_URL`.
- Running `migrate` again on a migrated database does nothing.
- The schema is a list of numbered files in the repository's migration directory,
  starting with `0001_init.sql`. A file never changes after it was deployed, so an
  existing database upgrades in order.
- There is no automatic rollback. To go back, stop the server, restore a backup taken
  before the migration and start the older binary.
- Run `migrate` as a deploy step before the server starts. The server does not
  migrate itself, so replicas cannot race each other. A server on an old schema
  answers `/readyz` with `schema: stale` until you migrate.

Before you migrate, take a backup, check the free disk space and read the
changelog for the new version.

### 4.1 Memory policy on a server

```bash
onemem policy apply --tenant acme --file ./onemem.json
onemem policy show --tenant acme
```

The policy rules and the project policy commands are in
[configuration.md](configuration.md#6-applying-a-policy-to-a-server).

## 5. Backup and restore

### 5.1 PostgreSQL

The script [`scripts/backup-restore.sh`](../scripts/backup-restore.sh) wraps
`pg_dump` and `pg_restore`:

```bash
scripts/backup-restore.sh backup --pg "$OWNER_DSN" ./backups
scripts/backup-restore.sh restore --pg "$OWNER_DSN" ./backups/onemem-<timestamp>.dump
```

- Use the owner connection. The serving login cannot read every tenant through
  row level security, so a dump made with it would be incomplete. The script
  refuses that login.
- A dump does not contain roles. The restore creates the missing roles and the
  `vector` extension first, so the restored tables are usable. If the owner
  cannot create roles, run `scripts/roles.sql` as an administrator before the restore.
- Stop the server before a restore. The restore runs in one transaction. It either
  replaces the `onemem` schema completely or changes nothing. Views and other objects
  of your own that depend on the schema are dropped with it.
- The script writes the dump as plain SQL to a temporary file first, so it needs
  that much free space.
- A new cluster also needs the serving login created again, because its
  password is not in the dump.
- Keep backups for 7 to 30 days. Take one daily and one before every migration.
- Test the restore regularly. [`scripts/restore-drill.sh`](../scripts/restore-drill.sh)
  is a starting point for that.

### 5.2 Embedded mode

Back up the same way, from the same database. Embedded mode has no separate
file to copy.

### 5.3 What a restore loses

- Events written after the backup are gone, and the memory they held cannot be rebuilt.
- The cache is lost and rebuilds itself.
- Audit rows, tenant and token state, and policies are restored with the database.

### 5.4 Export is not a backup

`onemem export --format markdown --out ./exports` writes readable files for
people to read or search. It does not contain enough data to restore a server.
Keep using `scripts/backup-restore.sh` as the restore source.

## 6. `onemem doctor`

Run `onemem doctor` before you open traffic, after every migration, and on a schedule.

Its exit status is `0` when every check passes, `1` when there is a warning, and
`2` when a check fails. The checks cover:

- the database connection and the schema version;
- row level security on every table that holds tenant data, and the roles the server uses;
- the search and vector indexes, and whether the vector width matches the embedding setting;
- the copy of the vectors in Qdrant or Milvus, when one is configured;
- the login the server uses, and whether it can bypass row level security;
- the token and link tables in federated and hub-managed modes;
- reachability and contents of the JWKS sources, in federated mode;
- the memory policy file and the stored policies;
- free disk space in the data directory, and clock skew against the database.

`doctor` never prints memory content, tokens or personal data.

### 6.1 Profile ceilings

A profile is a size budget, not a capacity plan. `doctor` compares the stored
counts with two profiles and warns when one is exceeded. A warning does not fail the check.

| Profile | Typical use | Events | Facts | Database size |
|---|---|---|---|---|
| `dev` | Embedded, one user | 50,000 | 10,000 | 500 MiB |
| `team` | Federated or hub-managed | 1,000,000 | 250,000 | 20 GiB |

When a `dev` instance goes over its budget, either prune it with the retention
settings in [configuration.md](configuration.md#8-retention-purge), or move it to
a `team` deployment.

## 7. Day-to-day operations

### 7.1 Logs

The server writes structured logs with `slog`, as JSON by default. Each request
line carries the request id, the tenant and user ids, the duration and the cache
and degradation fields. Logs never contain memory content, tokens, keys or embeddings.

Set `ONEMEM_LOG_LEVEL` and `ONEMEM_LOG_FORMAT` as described in
[configuration.md](configuration.md#27-logging-metrics-and-tracing).

### 7.2 Metrics and tracing

Both are off by default and have their own switches.

| Switch | Effect |
|---|---|
| `ONEMEM_METRICS_ADDR`, for example `127.0.0.1:9464` | Serves Prometheus text on `/metrics` on a separate listener. The listener has no authentication, so keep it private. |
| `ONEMEM_OTLP_ENDPOINT` | Exports traces over OTLP/HTTP. |

Metrics never carry memory content, queries, or tenant and user ids. Label
values come from a fixed set. The main series are:

| Series | Labels | What it counts |
|---|---|---|
| `onemem_recall_duration_seconds` | none | Recall latency, as a histogram |
| `onemem_events_ingested_total` | `result` = `accepted`, `duplicate`, `rejected` | Events by outcome |
| `onemem_cache_hits_total` | `layer` | Cache hits by layer |
| `onemem_extract_backlog` | none | Pending candidates plus queued extraction jobs |
| `onemem_vector_index_backlog` | none | Facts whose copy in Qdrant or Milvus may be out of date |
| `onemem_vector_index_oldest_seconds` | none | How long the oldest of them has waited |
| `onemem_model_request_duration_seconds` | `capability` = `embed`, `chat`, `rerank` | Model call latency |
| `onemem_model_errors_total` | `capability`, `code` | Model call failures |
| `onemem_model_tokens_total` | `capability`, `direction` | Model tokens used |
| `onemem_model_heuristic_fallback_total` | `use` | Times a model step fell back to rules |
| `onemem_recall_traces_dropped_total` | none | Recall traces lost to a full queue or a failed write |

Tracing spans cover HTTP requests, recall, ingest and extraction jobs. Span
attributes come from an allowlist, so content is never exported.

### 7.3 `onemem stats`

```bash
onemem stats --tenant local
onemem stats --tenant acme --json
```

The command prints session, event, fact and candidate counts, the backlog of
extraction and consolidation work, the database size and the configured cache
driver. It reads the database directly and runs under row level security, so it
works with the restricted login.

### 7.3.1 Reviewing extraction candidates

A growing extraction backlog with no consolidation backlog usually means
candidates are waiting for a person, not that the worker is stuck.

```bash
onemem candidates list --status pending --limit 20
onemem candidates approve <id>
onemem candidates reject <id> --reason "wrong"
onemem extract --session <id>            # run one session now
onemem extract --session <id> --enqueue  # queue it for the worker instead
```

Approve and reject write an audit row. Approval checks where a candidate came
from. If a source event was forgotten after the candidate was written, approval
fails with `forgotten_source`, and the candidate is marked rejected.

A job that keeps failing is marked `failed`, with the error recorded. When a
model is unreachable, the job is retried. A job that finishes without the model
keeps its rule-based result and reports the reason in its stats.

### 7.4 Embedding index

The vector width in the database must match the embedding model. The commands
below change that setting. Run them while no server is running.

```bash
onemem models check                      # show the configured endpoints, keys masked
onemem embed status                      # model, width, index version, counts
onemem embed init --model M --dim 1024   # set the model and width
onemem embed backfill --batch 64         # embed facts that have no vector yet
```

- Changing the width or model while vectors exist needs `--reset-embeddings` and
  `--i-have-a-backup`. The reset deletes every stored vector, so back up first.
  Run `embed backfill` afterward.
- A fact with no vector is still found by text search. The embedding queue fills
  it in later.

### 7.5 Vector index in Qdrant or Milvus

pgvector is the default and needs nothing else to run. Use Qdrant or Milvus when
you already operate one, or when vector search should not load the database.
Answers do not get better: PostgreSQL still filters and scores every fact, and the
index only proposes which facts to look at.

```bash
# With Docker Compose. In .env: ONEMEM_VECTOR_API_KEY=<a key you choose>. In onemem.env:
#   ONEMEM_VECTOR_BACKEND=qdrant
#   ONEMEM_VECTOR_URL=http://qdrant:6333
docker compose --profile qdrant up -d

onemem vectors status     # which index is used and how far it is behind
onemem vectors verify     # look up the id of every stored vector in the index; exit 1 on a difference
onemem vectors reindex    # with the server stopped: the next start builds the index again
```

For Milvus use `--profile milvus` and `http://milvus:19530`. That service has no
password, so keep it inside the Compose network. Tested versions are Qdrant 1.20.3
and Milvus 2.6.26. Without a reason to prefer Milvus, take Qdrant: the single-process
Milvus of the Compose file stops and restarts when its disk is slow.

- **Switching on.** The server copies the existing vectors in the background.
  pgvector answers until the copy is complete.
- **What is copied.** The id, the tenant and user ids, and the vector of each fact.
  Text stays in PostgreSQL, but a vector can reveal what its text was about, so
  protect the index like the database. Decisions, skills and procedures are few and
  stay in pgvector.
- **New and forgotten facts.** A new fact is found by its meaning about a second
  later than with pgvector. A forgotten fact disappears from answers at once, and
  its vector leaves the index about a second later.
- **When the index is down.** Writes go on and wait in a queue. Recall answers from
  its other sources and reports `vector_unavailable`. The queue empties by itself
  when the index is back. Until then the vectors of forgotten facts stay in the index.
- **When its data is lost.** The server notices within a minute or so and builds the
  index again.
- **At every start.** The server compares the ids in the index with the database and
  repairs a difference before the index answers. pgvector answers until then.
- **Switching off.** Remove `ONEMEM_VECTOR_BACKEND` and restart. The server logs the
  name of the collection it leaves behind, and `onemem vectors status` lists it.
  Delete that collection yourself, because it still holds vectors and forgetting no
  longer reaches it.
- **Changing the backend, the prefix or the URL.** The server builds a new copy, but
  the old collection keeps its vectors and forgetting no longer reaches them.
  - After a change of `ONEMEM_VECTOR_BACKEND` or `ONEMEM_VECTOR_COLLECTION_PREFIX`,
    `onemem vectors status` lists the old collection as `left behind`, and the server
    warns about it at every start. Delete it in the old index. Its name stays in the
    list and in the warning.
  - After a change of `ONEMEM_VECTOR_URL`, nothing records the old server. Before the
    change, note the collection that `onemem vectors status` names, and delete it on
    the old server afterwards. If the new server already holds the old data, there is
    nothing to delete.
- **Backups.** Back up PostgreSQL only. Stop the server before you restore the
  database or the index, and start it afterwards, so that it compares the two.
- **Copies of a database.** A dump restored as another database or on another
  PostgreSQL server gets its own collection. Its server leaves the collection of the
  original alone and warns about it. **Do not delete a collection that another server
  uses.**
- **Copies of a whole PostgreSQL server.** A staging server made from a snapshot or a
  physical backup would use the same collection as the original. Give it its own
  `ONEMEM_VECTOR_COLLECTION_PREFIX` before its first start.
- **Moving or upgrading PostgreSQL.** A dump restored on a new server, or a
  `pg_upgrade`, also changes the collection name. The server builds the new
  collection. If the old database is gone, delete the `left behind` collection.

### 7.6 Rotate signing keys and API tokens

**Federated.** Publish the new public key next to the old one in the identity
provider's JWKS, start signing with the new key identifier, and remove the old
key after the longest token lifetime. The server fetches the key set again when
it sees an unknown key identifier, at most once every 15 seconds, so a restart
is not needed. Tokens with a key the server cannot find are rejected.

**Hub-managed.** Rotate a token with the CLI:

```bash
onemem token rotate --prefix <prefix> --overlap 24h
```

This issues a new token and shortens the old one to the overlap window. Deploy
the new token, then either wait for the window to end or revoke the old token now
with `--overlap 0`. Each rotation writes an audit row that names the prefixes, not the secrets.

## 8. Incident runbook

| Symptom | Check | Action |
|---|---|---|
| `503` on every request | `/readyz` and the database log | Restore the database connection or the database. Do not restart the server in a loop. |
| `seq_conflict` errors rising | The client's log and session state | The client reconciles its session. Do not reset sequence numbers on the server. |
| Recall is slow | Whether rerank is enabled, and the database plan | Turn rerank off in the policy. Check the database. |
| Recall reports `vector_unavailable` | `onemem doctor` and `onemem vectors status` | Restore Qdrant or Milvus, or remove `ONEMEM_VECTOR_BACKEND` and restart to use pgvector. |
| Tokens rejected on every request | The JWKS URL, the clock and `iss` and `aud` | Fix the setting or the identity provider. Do not turn verification off. |
| `tenant_mismatch` | The token's claims against the request body | The client is wrong. Do not weaken tenant checks. |
| Migration fails | The version, the lock and the disk | Restore the backup, fix the cause, and run the migration again. |
| Disk full | `df` and database size | Free space, or prune with the retention settings. Do not delete events by hand. |

## 9. Upgrade

1. Read the [changelog](changelog.md) for the new version.
2. Take a backup.
3. Run `onemem migrate`.
4. Run `onemem doctor` and confirm exit status `0`.
5. Restart the server.
6. Check `/healthz`, then `/readyz`, then make one recall and one write.
7. Keep the old binary and the backup until the new version is stable.

Do not edit the schema by hand, do not migrate without a backup, and do not
downgrade without a restore.

## 10. Retention

- Events are kept according to the tenant policy and their retention class. They
  are not deleted by default.
- Rows with `short` retention are redacted after the retention window. Settings
  and the purge command are in [configuration.md](configuration.md#8-retention-purge).
- Audit rows are kept for as long as the database is kept. There is no separate audit store.
- Run `VACUUM (ANALYZE)` on a schedule, and rebuild indexes if they bloat.

## 11. Limits

- One server process per database. There is no active-active setup.
- No automatic scaling and no multi-region deployment.
- No admin HTTP interface. Administration is done with the CLI.
- No built-in backup scheduling. Use cron and the backup script.
- Encryption, when enabled, covers the `extra` field of events only. Use disk
  or database encryption for the rest.
- No Redis cache. Caches and rate limits are per process.

## 12. Related

- [configuration.md](configuration.md): every setting and the policy file.
- [identity-modes.md](identity-modes.md): tokens, identity providers, service principals and groups.
- [api.md](api.md): the HTTP surface and its error codes.
- [local-dev-models.md](local-dev-models.md): model endpoints.
