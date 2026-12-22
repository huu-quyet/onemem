# Operations — deploy, migrate, backup, doctor

**Status:** P0 shipped; P1 in delivery · **Decisions:** Q18 (config/policy), PostgreSQL only in every mode (2026-12-22; supersedes the SQLite parts of Q11/Q17/Q19)
**Related:** [architecture.md](architecture.md), [api.md](api.md), [identity-modes.md](identity-modes.md), [configuration.md](configuration.md), [testing.md](testing.md)

---

## 1. One binary, three ways to run

```text
onemem serve     # HTTP server
onemem migrate   # apply schema
onemem doctor    # health check
onemem policy    # apply/show memory policy (server)
onemem export    # export Markdown/JSON (local)
onemem version
```

- No other runtime needed (no Node/Python) for the core.
- PostgreSQL 16 + pgvector is the only storage engine, in every mode. The hub uses `pgx/v5`; no ORM, no CGO.

---

## 2. Configuration

Process config: **flag > env > default**. Do not read `.env` automatically in production. Memory policy is a separate plane: local `onemem.json`, server `tenant_policies` — see [configuration.md](configuration.md).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `ONEMEM_AUTH_MODE` | Yes | — | `embedded` \| `federated` \| `hub_managed` |
| `ONEMEM_LISTEN_ADDR` | No | `127.0.0.1:8080` | HTTP address |
| `ONEMEM_DB_URL` | Yes | — | `postgres://...`; required in every mode, `--db-url` overrides it |
| `ONEMEM_DATA_DIR` | No | `~/.onemem` | Local working directory; `doctor` checks that it is writable and has free space. Holds no database |
| `ONEMEM_POLICY_FILE` | No | `./onemem.json` (walk-up) | Memory policy used for a tenant without a `tenant_policies` row |
| `ONEMEM_TENANT_SLUG` | Embedded | `local` | Tenant slug; resolved to UUID at start |
| `ONEMEM_USER_EXTERNAL_REF` | Embedded | `local` | User external ref; resolved to UUID at start |
| `ONEMEM_JWT_ISSUER` | Federated | — | Accepted `iss` |
| `ONEMEM_JWT_AUDIENCE` | Federated | `onemem` | `aud` |
| `ONEMEM_JWKS_URL` | Federated | — | JWKS endpoint |
| `ONEMEM_JIT_PROVISIONING` | No | `true` | Auto-create tenant/user links |
| `ONEMEM_JIT_TENANT_REGEX` | No | — | Allowlist of tenant claims that JIT may provision; anything else is `jit_denied`. The whole claim must match |
| `ONEMEM_SCIM_TOKEN` | No | — | Federated only; bearer for `/scim/v2/*` |
| `ONEMEM_SCIM_TENANT` / `ONEMEM_SCIM_ISSUER` | SCIM | — | Tenant slug and issuer the SCIM bearer is bound to |
| `ONEMEM_ENCRYPTION_ENABLED` | No | `false` | Seal non-indexed blobs (`events.extra`) with AES-GCM |
| `ONEMEM_ENCRYPTION_KEY` | Encryption | — | 32-byte master key, standard or raw-url base64 |
| `ONEMEM_CACHE_DRIVER` | No | `auto` | `auto` \| `bbolt` \| `lru` \| `none`; `redis` is refused at startup |
| `ONEMEM_REDIS_URL` | No | — | Reserved; there is no Redis driver yet |
| `ONEMEM_CACHE_DIR` | No | `~/.cache/onemem` | bbolt/LMDB |
| `ONEMEM_LLM_*` / `ONEMEM_EMBEDDING_*` / `ONEMEM_RERANK_*` | No | off | Model endpoints: `BASE_URL`, `MODEL`, `API_KEY` or `API_KEY_FILE`, and tuning ([local-dev-models.md](local-dev-models.md)); do not log keys |
| `ONEMEM_LOG_LEVEL` | No | `info` | `debug` \| `info` \| `warn` \| `error` |
| `ONEMEM_LOG_FORMAT` | No | `json` | `json` \| `text` |
| `ONEMEM_MAX_BODY_BYTES` | No | `8388608` | 8 MiB |
| `ONEMEM_EXTRACT_ENABLED` | No | `true` | Enable extractor |
| `ONEMEM_PII_REDACTION` | No | `off` | `off` \| `basic` |
| `ONEMEM_RATE_LIMIT_ENABLED` | No | `true` | Enable the `/v1/*` token buckets |
| `ONEMEM_RATE_LIMIT_IP_RPS` / `ONEMEM_RATE_LIMIT_IP_BURST` | No | `50` / `100` | Pre-auth bucket per client IP |
| `ONEMEM_RATE_LIMIT_USER_RPS` / `ONEMEM_RATE_LIMIT_USER_BURST` | No | `20` / `40` | Authenticated bucket per `(tenant,user)` |
| `ONEMEM_SHUTDOWN_TIMEOUT` | No | `15s` | Graceful shutdown |
| `ONEMEM_METRICS_ADDR` | No | empty (off) | `host:port` for the separate `/metrics` listener (§7.2) |
| `ONEMEM_OTLP_ENDPOINT` | No | empty (off) | http(s) URL of an OTLP/HTTP trace collector (§7.2) |
| `ONEMEM_TRUSTED_PROXIES` | No | empty (trust none) | Comma-separated proxy CIDRs whose `X-Forwarded-For` is used for per-IP rate limits |

**Invariant:** `ONEMEM_AUTH_MODE=embedded` binds loopback only; if `ONEMEM_LISTEN_ADDR` is not loopback → refuse to start (unless `ONEMEM_ALLOW_INSECURE_EMBEDDED=1`, used for testing).

**DB role:** the server opens the pool then runs `SET ROLE onemem_app` on every connection (`AfterConnect`) and keeps that role for the life of the connection; business queries must have `current_user = onemem_app`. `onemem_app` is `NOLOGIN` in the DDL; migration and bootstrap use the owner role. Do not use a superuser for business queries. In `federated` and `hub_managed`, `serve` refuses an owner DSN (a session with `SUPERUSER`/`BYPASSRLS`, or `ONEMEM_ADMIN_DB_URL` equal to `ONEMEM_DB_URL`); in `embedded` it is allowed and `doctor` only warns; `onemem doctor` shows `session_user`/`current_user` and flags a shared or owner login.

---

## 3. Deploy

### 3.1 Local / desktop (`embedded`)

```bash
docker run -d --name onemem-pg -e POSTGRES_PASSWORD=... \
  -p 127.0.0.1:5432:5432 -v onemem-pg:/var/lib/postgresql/data pgvector/pgvector:0.8.7-pg16

export ONEMEM_DB_URL='postgres://postgres:...@127.0.0.1:5432/postgres?sslmode=disable'
onemem migrate
ONEMEM_AUTH_MODE=embedded \
ONEMEM_POLICY_FILE=./onemem.json \
onemem serve
```

- One local identity, loopback only, no token. `migrate` seeds the tenant and user `local`, which are the defaults of `ONEMEM_TENANT_SLUG` and `ONEMEM_USER_EXTERNAL_REF`.
- Any PostgreSQL 16 with pgvector works; Docker is only the shortest way to get one.
- Same schema, `onemem_app` role and forced RLS as the server modes. The owner DSN above is accepted in `embedded`; `doctor` reports it as a warning.

### 3.2 One VM, Docker Compose (`federated`/`hub_managed`)

```yaml
services:
  postgres:
    image: pgvector/pgvector:0.8.7-pg16
    environment:
      POSTGRES_DB: onemem
      POSTGRES_USER: onemem
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U onemem -d onemem"]
      interval: 5s
      timeout: 3s
      retries: 10
  migrate:                      # one-shot; serve never migrates by itself
    image: ghcr.io/huu-quyet/onemem:0.0.1
    depends_on:
      postgres:
        condition: service_healthy
    environment:
      ONEMEM_DB_URL: postgres://onemem:${POSTGRES_PASSWORD}@postgres:5432/onemem?sslmode=disable
    command: ["migrate"]
    restart: "no"
  onemem:
    image: ghcr.io/huu-quyet/onemem:0.0.1
    depends_on:
      postgres:
        condition: service_healthy
      migrate:
        condition: service_completed_successfully
    environment:
      ONEMEM_AUTH_MODE: federated
      ONEMEM_DB_URL: postgres://onemem:${POSTGRES_PASSWORD}@postgres:5432/onemem?sslmode=disable
      ONEMEM_LISTEN_ADDR: 0.0.0.0:8080
      ONEMEM_JWT_ISSUER: https://idp.example.com
      ONEMEM_JWT_AUDIENCE: onemem
      ONEMEM_JWKS_URL: https://idp.example.com/.well-known/jwks.json
    ports:
      - "127.0.0.1:8080:8080"
volumes:
  pgdata:
```

- `deploy/compose/compose.yaml` also carries a `build:` section, so `docker compose up --build` works from a clean checkout without a published image.
- `hub_managed` bootstrap: `tenant`/`user`/`token` commands need `ONEMEM_AUTH_MODE=hub_managed` in their environment and the owner DSN, e.g. `docker compose run --rm --no-deps -e ONEMEM_AUTH_MODE=hub_managed migrate tenant create --db-url "$DSN" --slug acme --name Acme`.
- `serve` refuses a superuser login in these modes, and the `POSTGRES_USER` of the `postgres` image is one. After `migrate` has created the roles, add a dedicated login (`CREATE ROLE onemem_serve LOGIN NOINHERIT PASSWORD '...'; GRANT onemem_app, onemem_readonly TO onemem_serve;`) and use it in the `onemem` service's `ONEMEM_DB_URL`; keep the owner for `migrate`.
- TLS terminates at the reverse proxy (Caddy/Nginx) or LB; onemem does not manage certs in P0.
- `sslmode=disable` only inside the Compose private network; managed PG uses `sslmode=require`.
- Do not publish PG externally.

### 3.3 One VM + managed PG

```bash
ONEMEM_AUTH_MODE=federated \
ONEMEM_DB_URL='postgres://onemem:...@db.example.com:5432/onemem?sslmode=require' \
ONEMEM_JWKS_URL='https://idp.example.com/.well-known/jwks.json' \
onemem serve
```

- Run under systemd; `Restart=on-failure`; `NoNewPrivileges=true`; `ProtectSystem=strict`; `ReadWritePaths=/var/lib/onemem`.
- One instance in P0; multiple instances need a shared cache (no driver yet) and consideration of an advisory lock for migration.

### 3.4 Kubernetes

- Only when HA is needed; not required in P0.
- Deployment with 2+ replicas behind an LB; managed PG; caches are per replica until a Redis driver exists; readiness `/readyz`.
- `PodDisruptionBudget`, `topologySpreadConstraints`; do not run migrations automatically inside the pod (separate Job).

### 3.5 One VM/tenant (appliance)

- `embedded` if exactly **one user**; `federated`/`hub_managed` if SSO/multiple users. PostgreSQL in both cases.
- Same binary; different config; backup per tenant.
- One database per VM; do not point two appliances at the same database.

---

## 4. Migrate

```bash
ONEMEM_DB_URL=postgres://... onemem migrate
onemem migrate --db-url postgres://...   # same, as a flag
```

- Uses the owner DSN; the schema is one file, `internal/adapter/postgres/migrate/sql/0001_init.sql`.
- `pg_advisory_lock(hashtext('onemem:migrate'))`; run each version in a transaction; write `schema_migrations(version, applied_at)`.
- Idempotent: version already present → skip; never edit a released migration file.
- P0 has **no down migration**; rollback = restore backup + run the old binary.
- Before migrate: backup; check disk space; log the version; do not migrate while `doctor` is running.

**When to run:** a deploy job before starting the app; do not self-migrate in `serve` (avoids races between replicas). `serve` checks the schema version and refuses if it does not match.

### 4.1 Memory policy (server)

```bash
onemem policy apply --tenant acme --file ./onemem.json
onemem policy show --tenant acme
```

- Validate against the same `onemem.json` schema; store in `tenant_policies(policy jsonb, policy_version, updated_at, updated_by)`.
- Same hash → no-op; new policy → `policy_version` changes, cache C2/C3/C6 miss; running servers pick it up within 5 s.
- No admin HTTP; the API does not accept policy from the client.
- `embedded` normally uses the `--policy` file; a `tenant_policies` row for its tenant, if one is applied, wins over the file.

---

## 5. Backup / restore

### 5.1 PG

```bash
pg_dump --format=custom --no-owner --file=onemem-$(date +%F).dump "$ONEMEM_DB_URL"
pg_restore --clean --if-exists --no-owner --dbname="$ONEMEM_DB_URL" onemem-2026-11-03.dump
```

- `ONEMEM_DB_URL` here is the owner/admin DSN, not the serving login: forced RLS stops `onemem_app` members from dumping every tenant.
- Daily backup + before migrate; keep 7–30 days (per tenant).
- PITR if WAL archiving is available; P0 may only have nightly dumps.
- Test restore monthly; measure RTO.

### 5.2 Embedded mode

The same `pg_dump`/`pg_restore` procedure as §5.1; there is no file-level backup. `scripts/backup-restore.sh backup --pg DSN OUTDIR` and `restore --pg DSN FILE` wrap both commands.

### 5.3 What is lost on restore

- Event/journal: events after the backup are lost → that memory cannot be rebuilt.
- Cache: lost, rebuilds itself.
- `epoch_cold/hot` lives in the DB → restored with it.
- Audit: restored with it; there is no audit outside the DB in P0.

### 5.4 Export (local)

```bash
onemem export --format markdown --out ./exports   # ONEMEM_AUTH_MODE=embedded
```

- Read-only; no import in P0; not a backup (does not carry enough event/journal to restore).
- `rg` over `exports/` is debugging, **not** used in `/v1/recall`.
- Export does not replace `pg_dump`; the backup is still the restore source.

---

## 6. `onemem doctor`

Run before opening traffic and periodically. Exit code `0` ok, `1` warning, `2` fail.

| Check | Failure means |
|---|---|
| DB connection | Wrong DSN |
| `schema_migrations` matches binary | migrate has not run |
| `tenant_policies` has a row + valid hash | policy missing/invalid; defaults are used. Missing row: warn, unless a `--policy` file is configured. Invalid or stale hash: fail |
| RLS enabled + forced on every business table with `tenant_id` | tenant isolation broken |
| Login behind `ONEMEM_DB_URL` cannot bypass RLS (`login-role`) | RLS can be bypassed; fail in `federated`/`hub_managed`, warning in `embedded` |
| `onemem_app` and `onemem_readonly` exist; `onemem_app` is not superuser/BYPASSRLS | roles missing or RLS disabled |
| FTS (`tsvector` columns) | search broken |
| `vector` extension; `index_meta` width equals the four `embedding` columns | ANN/embedding mismatch |
| Composite FK `SET NULL (session_id)` | deleting a session drags the run with it (warning) |
| `events.branch_id = 0` CHECK | branch invariant broken |
| `epoch_cold/hot` not NULL | cache key broken |
| Cache driver | degraded, not a failure |
| JWKS reachable and non-empty (federated); skew against its `Date` header | login fails |
| `--policy` file validates; data dir writable | policy rejected at start; data dir unusable |
| Link tables (`federated`/`hub_managed`) | identity mode broken |
| Disk free ≥ 20% on the data dir's disk | about to fill up |
| Clock skew < 60 s against the database server | JWT/seq errors |
| Profile ceilings: stored events, facts and database size of `ONEMEM_TENANT_SLUG` | the instance outgrew its profile; warning only |

`doctor` does not print memory content, tokens, or PII.

### 6.1 Profile ceilings

A profile is a size budget, not a capacity plan: the counts are order-of-magnitude
guards so a personal instance that grew into a shared hub is visible before it
becomes a latency surprise. `onemem doctor` reads them from `internal/adapter/stats`
(count-based, never from a latency measurement) and reports a warning — never a
failure — when a profile is over budget:

| Profile | Events | Facts | Database size |
|---|---|---|---|
| `dev` — embedded, one user | 50,000 | 10,000 | 500 MiB |
| `team` — federated / hub-managed | 1,000,000 | 250,000 | 20 GiB |

The warning names the counters, for example
`over events, facts, size ceiling; dev: 60000/50000 events, ...`.
A dev instance past its budget needs either pruning (retention, §10) or a move
to a `team` deployment (`federated` or `hub_managed`).

### 6.2 Benchmark matrix

Measured with `test/e2e/perf_test.go` (see [testing.md §11](testing.md#11-performance));
the corpus is 10k turns, 2k notes, 200 entities, 50 skills and 50 procedures.

| Date | Backend | Ingest / 100 | Recall p95 | 50 concurrent p95 | Compact 1k | RSS |
|---|---|---|---|---|---|---|
| 2026-12-22 | PostgreSQL 16 in Docker, Windows 11 | 181.5ms | 31.8ms (p50 20.7ms) | 122.3ms | 44.3ms | 84.5 MiB |
| 2026-11-04 | *Historical: SQLite (file), removed 2026-12-22* | 45.7ms | 21.3ms | 21.9ms | 11.0ms | 73 MiB |

The PostgreSQL row is one run (12,001 events, 2,000 facts), not a distribution.
RSS is the hub process and excludes the database server. Ingest is close to its
200 ms ceiling, so re-measure on the target host, and after a retrieval change,
rather than quoting this row.

---

## 7. Day-to-day operations

### 7.1 Log

JSON via `slog`:

```json
{"ts":"2026-11-03T22:10:00Z","level":"info","msg":"recall","request_id":"req_...","tenant_id":"...","user_id":"...","duration_ms":42,"items":8,"cache":{"c3":"hit"},"degraded":[]}
```

- Do not log `content`, tokens, JWT, API key, or embedding.
- `tenant_id`/`user_id` are allowed (UUID); consider hashing if the tenant requires it.
- Sample under high volume; keep 100% of errors.

### 7.2 Metrics and tracing

Both are off by default and have their own switch; neither carries memory
content, queries, tenant or user identifiers.

| Switch | Effect |
|---|---|
| `ONEMEM_METRICS_ADDR` (for example `127.0.0.1:9464`) | Serves Prometheus text on `GET /metrics` on a **separate listener**. Empty disables it. A non-loopback address logs a warning: the endpoint has no authentication, so keep it on a private network. |
| `ONEMEM_OTLP_ENDPOINT` (http or https URL) | Exports traces over OTLP/HTTP. Empty disables it. |

Series (label values come from closed sets; an unknown value is recorded as `other`):

| Series | Labels |
|---|---|
| `onemem_recall_duration_seconds` | none (histogram) |
| `onemem_events_ingested_total` | `result` = `accepted`, `duplicate`, `rejected` |
| `onemem_cache_hits_total` | `layer` = `c2`..`c6` (the hub currently records `c2`, `c3` and `c6`) |
| `onemem_extract_backlog` | none (gauge: pending candidates plus queued or running consolidation jobs, refreshed every 15 s) |
| `onemem_model_request_duration_seconds` | `capability` = `embed`, `chat`, `rerank` |
| `onemem_model_errors_total` | `capability`, `code` (modelclient error codes) |
| `onemem_model_tokens_total` | `capability` (chat only), `direction` = `input`, `output` |
| `onemem_model_heuristic_fallback_total` | `use` = `summary`, `rewrite`, `extract` (the hub currently records `summary`) |

`onemem_prefix_cache_ratio` is not a runtime series: it comes from the
provider-cache tests and `docs/reports/cache-live-*.md`.

Spans: `http.request` (named after the matched route pattern, never the raw
path), `recall`, `ingest` and `extract.job`. Attributes are filtered through an
allowlist in `internal/platform/tracing`: request id, route, status, job id, counts,
lengths, outcome and the `degraded` codes. Anything else is dropped before
export. The extract backlog gauge reads through the PostgreSQL function
`onemem.extract_backlog_count()`, which returns one number and
no rows.

### 7.3 `hub stats`

```bash
onemem stats --tenant local       # embedded: the seeded tenant
onemem stats --tenant acme --json # one tenant per call, required in every mode
```

```text
sessions: 128   events: 45,231   facts: 3,102   candidates: 17
oldest_unprocessed_event: 2026-11-03T21:00:00Z
extract_backlog: 17   consolidation_backlog: 3
db_size: 412 MB   cache: auto
```

- `facts` counts facts in force. `extract_backlog` is pending `memory_candidates`; `consolidation_backlog` is queued/running `consolidation_jobs`.
- `oldest_unprocessed_event` is the oldest event received after the last finished consolidation job; with none finished it is the oldest event.
- `cache` is the configured driver. A hit ratio is a runtime figure the CLI cannot see (P2 metrics).
- No admin HTTP; the CLI reads the DB directly. It switches to `onemem_app` first, so the `NOINHERIT` serving login works and the counts run under RLS; every query is also filtered by `tenant_id`.

### 7.3.1 Reviewing extraction backlog

A growing `extract_backlog` with a flat `consolidation_backlog` means candidates are waiting for a human, not that the worker is stuck:

```bash
onemem candidates list --status pending --limit 20
onemem candidates approve <id>          # writes the fact, closes a superseded one
onemem candidates reject <id> --reason "wrong" 
onemem extract --session <id>           # run one session now, bypassing the queue
onemem extract --session <id> --enqueue # queue it instead
```

Both write an audit row (`candidate.approve`, `candidate.reject`). Approval re-checks provenance: if any source event was forgotten after the candidate was written, the accept fails with `forgotten_source` and the candidate is marked rejected — the forgotten text cannot be resurrected through a stale candidate.

A job that keeps failing lands in `status='failed'` with the error in `consolidation_jobs.error` and `attempts` incremented; the lease (`lease_owner`, `lease_until`) is released so another worker picks it up after the lease expires. `model_unavailable`, `embed_timeout` and `model_budget_exhausted` are degradations, not job failures: the window is still extracted on the heuristic tiers and the job finishes `done` with those codes in `stats.degraded`.


### 7.4 Embedding index lifecycle

The four vector columns (`memory_facts`, `entities`, `skills`, `procedures`) and
`index_meta.embedding_dim` must agree. `embed init` is the only command that may
change the width; it refuses while a server holds the database lock, then bumps
`index_version`, which invalidates C3 and C5 in one step.

```bash
onemem models check                 # effective process-plane config, secrets masked
onemem embed status                 # model=… dim=… index_version=… facts=… missing=…
onemem embed init --model M --dim 1024 [--reset-embeddings]
onemem embed backfill --batch 64    # the serve process also drains this queue
```

- A width change without `--reset-embeddings` is refused when vectors exist.
- `missing` counts live facts without a vector; the worker retries them every 2 s.
- A fact forgotten between claim and write is skipped, not resurrected.
- `serve` never holds the owner role: the queue function is `SECURITY DEFINER`
  and returns only `(tenant_id, user_id, id)`, so content reads stay behind RLS.
- Doctor fails when `index_meta` and the column type disagree, or when the
  configured model's width differs from `index_meta`.

### 7.5 Rotate signing keys and API keys

**Federated (IdP signing key).** Publish the new public key next to the old one
in the JWKS, start signing with the new `kid`, then remove the old key after the
longest token lifetime. `serve` fetches the key set again when it sees an
unknown `kid` — at most once per 15 s per process — so no restart is needed.
Until that refresh succeeds the token is rejected (fail closed); check
`ONEMEM_JWKS_URL` and the IdP status if a new key keeps failing.

**Hub-managed (API key).** `onemem token rotate --prefix <prefix>` issues a new
key and shortens the old one to `--overlap` (default 24h, or its existing expiry
if sooner). Deploy the new key, then either let the window lapse or revoke the
old prefix immediately with `--overlap 0`. Each rotation writes one
`token.rotate` audit row.

---

## 8. Incident runbook

| Symptom | Check | Action |
|---|---|---|
| `503` across the board | `/readyz`, DB log | DB down → restart/restore; do not restart blindly |
| `seq_conflict` rising | client log, session seq | Client reconciles the session; do not reset seq yourself |
| Recall slower than 100ms | cache hit, ANN `ef_search`, rerank | Disable rerank; raise C3 TTL; check the index |
| Unusual cache miss | `epoch_hot` rising continuously | Find the writer bumping the epoch wrongly; do not flush Redis blindly |
| `tenant_mismatch` | token claims vs body | Client is wrong; do not loosen RLS |
| JWT fails across the board | JWKS reachable, clock | Cache JWKS; check `iss`/`aud`; do not disable verification |
| Migration fails | version, lock, disk | Restore backup; fix the migration; do not run it by hand |
| Disk full | `df`, WAL size | Vacuum/archive; add disk; do not delete `events` |

---

## 9. Upgrade

1. Read the changelog + migrations.
2. Backup.
3. `onemem migrate`.
4. `onemem doctor` (exit 0).
5. Rolling restart (one instance in P0).
6. Smoke: `/healthz`, `/readyz`, one recall, one event.
7. Keep the old binary + backup until stable.

**Do not:** edit the schema by hand; run migrations without a backup; downgrade without a restore.

---

## 10. Retention / housekeeping

- `events`: kept per tenant policy; by default not deleted.
- `audit_log`: kept ≥ 1 year (configurable).
- Tombstone purge: background job, batch of 1,000, logs the count; does not block requests.
- `VACUUM (ANALYZE)` periodically; `REINDEX` on bloat.

### 10.1 Short-retention purge loop

Rows whose `privacy.retention_class` is `short` are redacted after the retention
window. The class is copied from the event onto the fact it projects, so a fact
and its journal row age out together.

```bash
# inside the server: every hour, window 7 days (defaults)
onemem serve --purge-interval 1h --retention-window 168h

# one-shot, for cron or a maintenance container
onemem purge --older-than 168h --batch 1000
```

The loop asks `tenants_due_for_purge()` which tenants actually have due rows;
idle tenants cost nothing. Each pass redacts at most one batch (~1000 rows) per
tenant, writes an audit row (`memory.purge`), and logs `retention purge` with
the tenant and counts. `legal_hold` rows are excluded by the SQL predicate, so
no configuration can purge them; releasing a hold is an explicit admin action.

Run it as a single writer: two concurrent loops are safe (batched, idempotent
updates) but waste work. `onemem purge` exits non-zero on the first tenant
error, so a cron failure is visible in its exit code.

`forget --before` shares the same legal-hold exclusion and is the client-facing
way to drop facts older than an instant without a purge window.

---

## 11. P0 limits

- One server instance (no active-active HA).
- No auto-scaling; no multi-region.
- No admin HTTP/UI.
- No cloud-integrated automatic backup; use cron/pg_dump.
- App-layer encryption is optional and covers `events.extra` only (`ONEMEM_ENCRYPTION_*`); rely on disk/DB encryption for the rest.
- No Redis driver; rate limits and caches are per process.

---

## 12. Related

- [security.md](security.md) — threat model, secret handling.
- [testing.md](testing.md) — test matrix, doctor tests.
- [identity-modes.md](identity-modes.md) — mode/config details.
