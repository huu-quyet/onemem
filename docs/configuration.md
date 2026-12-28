# Configuration

OneMem has three kinds of settings. Keep them apart, because they live in different places and change for different reasons.

| Kind | What it holds | Where it lives |
|---|---|---|
| Process settings | Auth mode, listen address, database, token verification, limits, logging | Environment variables and `onemem serve` flags |
| Memory policy | Token budgets, recall and extraction options, retention | `onemem.json` for a local run, the database for a server |
| Client settings | Endpoint, token, tenant and user ids | Your application or your MCP host |

Memory policy never travels with a request, and a client cannot widen it. A
server reads the policy from the database, so a client that sends a policy with
each call would bypass the limits the operator set. Clients may only ask for a
smaller budget or narrower filters.

## 1. Precedence

For process settings, a flag wins over an environment variable, and an
environment variable wins over the default. The server does not read a `.env`
file on its own. Pass variables through your process manager or your container
runtime.

## 2. Process settings

Set these before you start `onemem serve`. The defaults below are the values
the code uses when a variable is unset.

### 2.1 Required and common

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_AUTH_MODE` | none, required | `embedded`, `federated` or `hub_managed`. See [identity-modes.md](identity-modes.md). |
| `ONEMEM_DB_URL` | none, required | PostgreSQL 16 connection string with pgvector. Required in every mode. The `--db-url` flag overrides it. |
| `ONEMEM_LISTEN_ADDR` | `127.0.0.1:8080` | HTTP listen address. The `--listen` flag overrides it. |
| `ONEMEM_DATA_DIR` | `~/.onemem` | Local working directory. It holds no database. `onemem doctor` checks that it is writable and has free space. |
| `ONEMEM_POLICY_FILE` | none | Path to `onemem.json`. The `--policy` flag on `serve` overrides it. |
| `ONEMEM_SHUTDOWN_TIMEOUT` | `15s` | How long in-flight requests may finish on shutdown. |

### 2.2 Embedded mode

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_TENANT_SLUG` | `local` | The tenant that the embedded identity uses. |
| `ONEMEM_USER_EXTERNAL_REF` | `local` | The user that the embedded identity uses. |
| `ONEMEM_EMBEDDED_TOKEN` | unset | At least 32 characters. The server then belongs to one application with users of its own: every request needs this token as `Authorization: Bearer`, and `X-OneMem-User` names the user. The Python class `OneMem` sets it. |
| `ONEMEM_INSTANCE_ID` | unset | A secret of this run of the server. A request with `X-OneMem-Challenge` is answered with `X-OneMem-Proof`, the HMAC-SHA256 of the challenge in hexadecimal with this value as the key. The value itself is never sent. The Python class `OneMem` makes a new one for every start and asks for the proof on each new connection, before it sends a token or any content. Another program that takes the port of a crashed server therefore gets neither, and calls fail with `hub_unreachable` until the server runs again. |
| `ONEMEM_ALLOW_INSECURE_EMBEDDED` | unset | Set to `1` to allow a non-loopback address in embedded mode. Use it for tests only. |

In embedded mode the server refuses to start on a non-loopback address.

### 2.3 Federated mode

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_JWT_ISSUER` | none, required | Accepted token issuer. A comma-separated list is allowed. See section 3. |
| `ONEMEM_JWKS_URL` | none, required | JWKS endpoint, or a PEM file path. Matched to the issuer list by position. |
| `ONEMEM_JWT_AUDIENCE` | `onemem` | Expected `aud` claim. |
| `ONEMEM_JWT_GROUPS_CLAIM` | unset | Name of the claim that lists a user's groups. Unset means no group claim is read. |
| `ONEMEM_JIT_PROVISIONING` | `true` | Create a tenant and user the first time a valid token arrives. |
| `ONEMEM_JIT_TENANT_REGEX` | unset | Allowlist for tenant claims that may be provisioned automatically. The whole claim must match. A claim outside the pattern gets `403 jit_denied`. |
| `ONEMEM_SCIM_TOKEN` | unset | Bearer token for the SCIM Users endpoints. Setting it enables them in federated mode only. |
| `ONEMEM_SCIM_TENANT` | none | Tenant slug that the SCIM token is bound to. Required with `ONEMEM_SCIM_TOKEN`. |
| `ONEMEM_SCIM_ISSUER` | none | Issuer that the SCIM token is bound to. Required with `ONEMEM_SCIM_TOKEN`. |

`ONEMEM_JWT_GROUPS_CLAIM` accepts a claim whose value is a string or a list of
strings. A claim of another type, or with more than 200 groups, makes the token
fail with `401 unauthenticated`. Group names must be 1 to 200 printable ASCII
characters without spaces. A name that does not fit is ignored, so it grants no
access. See [identity-modes.md](identity-modes.md#42-federated) for how groups are used.

### 2.4 Database roles and the owner connection

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_ADMIN_DB_URL` | unset | Connection of the schema owner. `onemem migrate` and the admin CLI use it. The order is `--db-url`, then this variable, then `ONEMEM_DB_URL`. |
| `ONEMEM_READONLY_DB_URL` | unset | Connection that `onemem doctor` uses for its catalog checks. It must be a member of `onemem_readonly` and not of `onemem_app`. |

`serve` runs as the `onemem_app` role on every connection. In federated and
hub-managed modes it refuses a login that is a superuser, bypasses row level
security, owns the schema, or equals `ONEMEM_ADMIN_DB_URL`. Use a separate login
for serving. The deployment steps are in [operations.md](operations.md#3-deploy).

### 2.5 Limits, rate limits and caches

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_MAX_BODY_BYTES` | `8388608` (8 MiB) | Largest accepted request body. Must be at least 1024. |
| `ONEMEM_UI` | `true` | Serves the [web interface](operations.md#36-the-web-interface) under `/ui/`, in a build that has it. |
| `ONEMEM_RATE_LIMIT_ENABLED` | `true` | Turns the `/v1` rate limits on or off. |
| `ONEMEM_RATE_LIMIT_IP_RPS` | `50` | Pre-authentication limit per client IP, in requests per second. |
| `ONEMEM_RATE_LIMIT_IP_BURST` | `100` | Burst size of the per-IP limit. |
| `ONEMEM_RATE_LIMIT_USER_RPS` | `20` | Limit per tenant and user, after authentication. |
| `ONEMEM_RATE_LIMIT_USER_BURST` | `40` | Burst size of the per-user limit. |
| `ONEMEM_TRUSTED_PROXIES` | empty (trust none) | Comma-separated proxy CIDRs. Their `X-Forwarded-For` header is used for the per-IP limit only, never for identity. |
| `ONEMEM_CACHE_DRIVER` | `auto` | `auto`, `bbolt`, `lru` or `none`. `redis` is refused at startup. |
| `ONEMEM_CACHE_DIR` | `~/.cache/onemem` | Directory of the disk cache. Only one server can lock it, so a second server on the same machine needs its own directory. |
| `ONEMEM_TIMEZONE` | the zone of the host | Zone name such as `Asia/Ho_Chi_Minh`. It decides where a day begins: for the dates beside memories, for "tomorrow" in a stored turn and for "last week" in a query. A container usually runs in UTC, so set it there. |
| `ONEMEM_RECALL_TRACE_RETENTION` | `720h` (30 days) | How long recall traces and their feedback are kept. `0` keeps none. |

Rate limits and caches are per process. Two server processes do not share them.

### 2.6 Encryption and extraction

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_ENCRYPTION_ENABLED` | `false` | Seals the `extra` payload of stored events with AES-GCM. Indexed columns and the event text stay plain, so search keeps working. |
| `ONEMEM_ENCRYPTION_KEY` | none, needed when encryption is on | A 32-byte key, in standard or raw URL-safe base64. Keep it outside the database. |
| `ONEMEM_EXTRACT_ENABLED` | `true` | Enables the background extraction worker. |

Extraction needs a chat model. Without `ONEMEM_LLM_BASE_URL` and
`ONEMEM_LLM_MODEL`, the worker does not start, and `onemem serve` logs that
it is not started. Recall still works on the stored turns.

### 2.7 Logging, metrics and tracing

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. The `--log-level` flag overrides it. |
| `ONEMEM_LOG_FORMAT` | `json` | `json` or `text`. |
| `ONEMEM_METRICS_ADDR` | empty (off) | `host:port` for a separate Prometheus listener on `/metrics`. The endpoint has no authentication, so keep it on a private network. The metric names are in [operations.md](operations.md#72-metrics-and-tracing). |
| `ONEMEM_OTLP_ENDPOINT` | empty (off) | `http` or `https` URL of an OTLP/HTTP trace collector. |

### 2.8 Model endpoints

The chat model, embedding model and rerank model are set with the
`ONEMEM_LLM_*`, `ONEMEM_EMBEDDING_*` and `ONEMEM_RERANK_*` families. Each
endpoint is switched on by its base URL. The full list of suffixes, defaults
and the local server setup is in [local-dev-models.md](local-dev-models.md).
Keys never belong in the policy file.

### 2.9 Vector index

PostgreSQL holds every vector and answers vector search through pgvector. These
settings add a copy of the fact vectors in Qdrant or Milvus that does the search
instead. [operations.md](operations.md#75-vector-index-in-qdrant-or-milvus)
says when that is worth it and how to run it.

| Variable | Default | Meaning |
|---|---|---|
| `ONEMEM_VECTOR_BACKEND` | `pgvector` | `pgvector`, `qdrant` or `milvus`. |
| `ONEMEM_VECTOR_URL` | none | HTTP address of the index, for example `http://127.0.0.1:6333` for Qdrant or `http://127.0.0.1:19530` for Milvus. Required unless the backend is `pgvector`. |
| `ONEMEM_VECTOR_API_KEY` | unset | Key of Qdrant. For Milvus, an API key or `user:password`. |
| `ONEMEM_VECTOR_COLLECTION_PREFIX` | `onemem` | Start of the collection name. The rest names the database and its PostgreSQL cluster, so several servers can share one index, also after a dump of one was restored on another server. A server on a snapshot or physical copy of another's PostgreSQL needs its own prefix. After a change, [delete the old collection](operations.md#75-vector-index-in-qdrant-or-milvus). |
| `ONEMEM_VECTOR_TIMEOUT` | `1s` | Longest wait for one search, up to `30s`. After it, recall answers without vector search over facts. |

### 2.10 Settings that stop the server

Some older names are rejected on purpose, so that a setting does not silently do nothing.
The server refuses to start when it sees one of these:

- `ONEMEM_PII_REDACTION` with any value other than `off`. Redact in your client before the text is sent.
- `ONEMEM_REDIS_URL`. There is no Redis driver.
- Any `ONEMEM_MODEL_*` variable. Use the `ONEMEM_LLM_*`, `ONEMEM_EMBEDDING_*` and `ONEMEM_RERANK_*` families.
- A malformed value in a model variable, such as an invalid number or boolean.

### 2.11 Variables for clients and the Python SDK

These are read by the `onemem mcp` command and by the Python SDK, not by the server.

| Variable | Used by | Meaning |
|---|---|---|
| `ONEMEM_URL` | `onemem mcp` | Server base URL. Default `http://127.0.0.1:8080`. |
| `ONEMEM_TOKEN` | `onemem mcp` | Bearer token. |
| `ONEMEM_TENANT_ID`, `ONEMEM_USER_ID` | `onemem mcp` | The tenant and user that the token belongs to. |
| `ONEMEM_AGENT_ID` | `onemem mcp` | Agent label on notes and decisions. Default `mcp-client`. |
| `ONEMEM_BIN` | Python SDK | Path to the `onemem` binary when it is not on `PATH`. |

## 3. Token issuers and key sets

In federated mode, `ONEMEM_JWT_ISSUER` and `ONEMEM_JWKS_URL` are lists of the
same length, matched by position. Entry *i* of `ONEMEM_JWKS_URL` is the only key
set that verifies tokens whose `iss` equals entry *i* of `ONEMEM_JWT_ISSUER`.
A key trusted for one issuer cannot sign for another. `serve` refuses to start
when the counts differ, when an entry is empty, or when two issuers would share
one key set.

```bash
ONEMEM_JWT_ISSUER=https://idp-a.example.com,https://idp-b.example.com
ONEMEM_JWKS_URL=https://idp-a.example.com/.well-known/jwks.json,https://idp-b.example.com/.well-known/jwks.json
```

## 4. Memory policy file

The policy file is `onemem.json`. Its name is fixed. A file called
`.onemem.json` is not read.

For a local run, the file is found in this order:

1. The `--policy <path>` flag.
2. `ONEMEM_POLICY_FILE`.
3. `./onemem.json`, searched upward to the git root or the home directory.
4. The built-in default.

A server reads the file once at startup and uses it only for a tenant that has no
stored policy. Store a policy for each tenant with `onemem policy apply`, as
described in section 6.

The file is strict JSON. An unknown field is an error. Comments, YAML and TOML
are not supported. The file does not contain `policy_version`. The loader
computes that value from the canonical JSON of the policy, so any change to the
policy changes the version and the caches that depend on it.

### 4.1 Example

```json
{
  "schema_version": 1,
  "project": "example",
  "storage": {
    "export": {"enabled": true, "format": "markdown"}
  },
  "context": {
    "model_window_tokens": 32000,
    "reserved_output_tokens": 4000,
    "max_input_tokens": 28000,
    "recall_budget_tokens": 8000,
    "history_keep_tokens": 12000,
    "block_budget_pct": {"skills": 2, "procedures": 5, "profile": 3, "summary": 15, "facts": 10}
  },
  "compaction": {
    "mode": "host",
    "trigger_tokens": 24000,
    "target_tokens": 8000,
    "keep_recent_tokens": 6000
  },
  "retrieval": {
    "top_k": 8,
    "candidate_k": 50,
    "rrf_k": 60,
    "mmr_lambda": 0.7
  },
  "capture": {
    "strict_capture": true,
    "extract_enabled": true
  }
}
```

### 4.2 What each group does

| Group | Field | Meaning |
|---|---|---|
| `context` | `model_window_tokens` | The model's window. OneMem does not enforce it. |
| `context` | `max_input_tokens` | Cap on what OneMem packs. Must not exceed the window minus `reserved_output_tokens`. |
| `context` | `recall_budget_tokens` | Default budget for `POST /v1/recall`. A request may ask for less. |
| `context` | `history_keep_tokens` | Amount of recent history kept in a packed context. |
| `context` | `block_budget_pct` | Share of the budget for skills, procedures, profile, summary and facts. History gets the rest. Without a history, as in `/v1/recall`, facts may use the rest. |
| `compaction` | `mode` | `host` (the client summarizes), `hub` (the server summarizes on request, never during a write) or `off`. |
| `compaction` | `trigger_tokens` | A hint for clients. No client is forced to compact. |
| `compaction` | `target_tokens`, `keep_recent_tokens` | Size of a summary and the history kept after compaction. |
| `retrieval` | `top_k`, `candidate_k`, `rrf_k`, `mmr_lambda` | Recall parameters. |
| `capture` | `strict_capture` | Fails closed for compaction when the server cannot be reached. |
| `capture` | `extract_enabled` | Enables extraction for the tenant. Both this flag and `ONEMEM_EXTRACT_ENABLED` must be true. |

The file also accepts optional blocks. Leave a block out and the behavior is the
default.

- `models.summary` (`profile`, `budget_tokens_per_day`): `budget_tokens_per_day` caps the model tokens one user may spend each day on summaries. `0` or an absent value means no cap.
- `extract`: `budget_tokens_per_day`, `auto_accept`, `min_confidence`, `novelty_threshold` (default `0.80`), `dedupe_threshold` (default `0.92`) and `reinforce_rate` (default `0.15`).
- `retrieval.rerank`: `enabled`, `top_in`, `top_out`, `timeout_ms`, `max_doc_chars` (default `240`, allowed `64` to `2000`). If the rerank call fails or times out, recall keeps its fused order and reports `rerank_disabled`.
- `retrieval.rewrite`: `enabled`, `budget_tokens_per_day`. Rewriting runs only when it is enabled and the budget is positive.
- `retrieval.c6`: `enabled`. Keeps recall results for 30 minutes. Every tenant must opt in.
- `rate_limit`: `per_user_rps`, `per_user_burst`. Counts only where the tenant policy sets the same limit.

An example with the optional blocks:

```json
"extract": {
  "budget_tokens_per_day": 50000,
  "auto_accept": false,
  "min_confidence": 0.9,
  "novelty_threshold": 0.8,
  "dedupe_threshold": 0.92,
  "reinforce_rate": 0.15
},
"retrieval": {
  "top_k": 8,
  "candidate_k": 50,
  "rrf_k": 60,
  "mmr_lambda": 0.7,
  "rerank": {"enabled": true, "top_in": 20, "top_out": 8, "timeout_ms": 150, "max_doc_chars": 240},
  "rewrite": {"enabled": true, "budget_tokens_per_day": 20000},
  "c6": {"enabled": true}
}
```

With `auto_accept` set to `false`, which is the default, each extracted fact waits
for a person to approve it with `onemem candidates approve`. Set it to `true`
only when you accept that a fact enters recall without review.

The model endpoints for rerank and rewrite come from the environment, not from
the policy. See [local-dev-models.md](local-dev-models.md).

### 4.3 Validation

The policy is rejected when any of these is true:

- `schema_version` is not `1`.
- `max_input_tokens` is below `1024`, or `recall_budget_tokens` is above `max_input_tokens`.
- `target_tokens` is not below `trigger_tokens`, or `keep_recent_tokens` is above `max_input_tokens`.
- The `block_budget_pct` values add up to more than 100.
- `compaction.mode` is not `host`, `hub` or `off`.
- There is an unknown field or a value of the wrong type.

`onemem serve` with an invalid `--policy` file refuses to start, and the
error names the failing field. `onemem policy show --file <path>` checks a file without a
database, and `onemem policy show` prints the default policy.

## 5. What a request may change

A request may only narrow the tenant policy:

- `budget_tokens` must be at most `context.recall_budget_tokens`.
- `top_k` and `kinds` may be narrower than the policy allows.
- A request cannot change the compaction trigger, retention, strict capture or extraction.

Clients cannot send a policy over HTTP. The API has no policy route.

## 6. Applying a policy to a server

```bash
onemem policy apply --tenant acme --file ./onemem.json
onemem policy show --tenant acme
```

- The file is validated with the same rules as a local file. The stored copy is the canonical encoding, not your formatting.
- Applying the same policy again does nothing and writes no audit row. A change writes one audit row, `policy.apply`.
- Running servers pick up a change within about five seconds. No restart is needed.
- A stored policy that cannot be read or does not validate does not fail requests. The server keeps the last good policy, or the file or built-in default, and logs a warning.
- Without a stored row, a tenant uses the `--policy` file or the built-in default. `onemem doctor` warns about this.

### 6.1 Project policies

A project policy narrows the tenant policy for one project. A project is
identified by its scope key, which has the form `prj_` followed by 16 lowercase
hex characters.

```bash
onemem policy project apply --tenant acme --scope-key prj_0123456789abcdef --file ./project.json
onemem policy project show  --tenant acme --scope-key prj_0123456789abcdef
```

- The file is a complete policy document. The server applies it as a narrowing: a limit becomes the smaller of the tenant value and the project value, and a widening value is clamped to the tenant value.
- Clients select the project with `scope.scope_key` in a recall request. Without it, only the tenant policy applies.

## 7. Embedded mode

```bash
ONEMEM_AUTH_MODE=embedded ONEMEM_DB_URL='postgres://...' onemem serve --policy ./onemem.json
```

- `serve` reads the policy once at startup. A change to the file needs a restart.
- The embedded identity is the tenant and user named by `ONEMEM_TENANT_SLUG` and `ONEMEM_USER_EXTERNAL_REF`, which default to `local`.
- `onemem export --format markdown --out ./exports` writes a readable copy of the data. An export is not a backup.

The Python SDK can start a local server for you. See [sdk.md](sdk.md#python).

## 8. Retention purge

```bash
onemem serve --purge-interval 1h --retention-window 168h
onemem purge --older-than 168h --batch 1000
```

- `--purge-interval` (default `1h`, `0` turns it off) runs the purge inside `serve`.
- `--retention-window` (default `168h`) is the age after which a row with short retention is redacted.
- `onemem purge` runs one pass, for cron or a maintenance job. It exits with a non-zero status when a tenant fails.
- Rows with `legal_hold` are never purged, and `forget --before` never matches them.

Each event carries its own retention class (`standard`, `short` or `legal_hold`). The field is defined in [`../api/event-v1.schema.json`](../api/event-v1.schema.json).

## 9. Checking your settings

Run these before you open traffic:

```bash
onemem doctor
onemem models check
```

`onemem doctor` exits with `0` when everything is fine, `1` for warnings and `2`
for failures. Its checks are listed in [operations.md](operations.md#6-onemem-doctor).
`onemem models check` shows the model endpoints with keys masked.
