# Changelog

This page lists changes that affect people who run the server or call its API.
Each release has one section. The first release has not been tagged yet.

## 0.0.1 (not yet tagged)

The first release of OneMem.

### Storage and memory

- Memory is kept as an append-only journal of events. Facts, summaries and search indexes are built from the journal.
- PostgreSQL 16 with pgvector is the only required storage. Every identity mode uses it. Row level security is forced on every table that holds tenant data.
- Qdrant or Milvus can hold a copy of the fact vectors and answer vector search. PostgreSQL still decides what a caller may see. See [operations.md](operations.md#75-vector-index-in-qdrant-or-milvus).
- Facts are extracted from conversation in the background. Extracted facts wait for review unless the policy turns on automatic acceptance.
- Notes, lessons and decisions can be stored, and decisions can be proposed and then accepted. Accepted decisions are returned by recall.
- Skills and procedures are stored as versions that belong to a user, an agent, a group or the tenant. A shared procedure becomes active only after it has worked for three different users.
- Forgetting erases the selected memory and what was written from it, including the user's own skills and procedures that cite it. Shared skills and procedures are kept. A retention purge clears rows marked `short` after their window. Rows marked `legal_hold` are never cleared.
- Recall traces and feedback are kept for 30 days by default. Feedback is evidence for later tuning and does not change ranking by itself.

### Recall

- Recall combines word search, journal search and, when an embedding model is configured, vector search. Results are merged, checked for validity, and de-duplicated.
- An optional rerank step reorders the top candidates. If it fails, recall keeps its earlier order and reports `rerank_disabled`.
- Recall understands simple time phrases, such as "last week", and favours the facts from that window.
- A user's habits, meaning the entities they work with most often, can be recalled and counted.
- `POST /v1/explore`, the MCP tool `explore` and the SDK method follow the names that facts share, up to three facts away.
- `GET /v1/memories` pages through stored facts, decisions, lessons and candidates, and `GET /v1/overview` counts them.
- The packed context gives the date of each memory and includes matching turns from earlier sessions, so a model can tell a new value from the one it replaced.
- A note and the fact written from it are returned once.
- With a chat model configured, extraction reads the date of each turn and stores "tomorrow" as a calendar date. Without one, or when the model does not date a statement, the words stay as they were said. `ONEMEM_TIMEZONE` sets the time zone of those dates.
- Turns of the asking session rank after every other memory.
- Facts, earlier turns, decisions and lessons are ranked separately and merged with equal weight. The packed context uses the whole recall budget when it needs it.
- Recall answers can be cached. A cache entry is never shared between users. With query rewrite on, an answer is cached for the day it was asked.

### Web interface

- `/ui/` shows sessions, turns, events, what was recalled and what was remembered. It can only read, and shows a person their own memory. Releases and the Docker image include it; `ONEMEM_UI=false` turns it off.

### Identity and access

- Three identity modes: `embedded` for one local user, `federated` for single sign-on with JSON Web Tokens, and `hub_managed` for API tokens that the server issues.
- Scopes: `memory.read`, `memory.write`, `memory.forget`, `memory.curate`, `memory.share` and `memory.delegate`.
- A service principal can act for users of its tenant, with `X-OneMem-User`. Groups can be stored, or asserted per request, and they share skills and procedures.
- Federated mode can provision users from a directory through SCIM 2.0 Users.
- Per-IP and per-user rate limits. Trusted proxies can be listed for the per-IP limit.
- Audit log with a hash chain that `onemem audit verify` checks.

### API and clients

- HTTP API under `/v1`, described by [`api/openapi.yaml`](../api/openapi.yaml).
- `POST /v1/memories` stores plain messages. `POST /v1/events` stores Event v1 records.
- Recall, and the `session_id` filter of `GET /v1/recalls`, accept your own session name, mapped to the same session as a write.
- An MCP endpoint at `/mcp`, and `onemem mcp` over standard input and output. Tools: `retain`, `recall`, `note`, `decide`, `forget` and `feedback`.
- Go client: `NewClient` with `Retain`, `Remember`, `Recall`, `Forget`, `Compact`, `Profile`, `Habits` and `ForUser`.
- Python client: `OneMemClient` with `AsyncClient`, `BackgroundWriter` that keeps writes through an outage, and a LangChain middleware.
- The Python class `OneMem` runs the server inside an application: typed settings for the models and the vector index, several users, and one server for all processes on the machine.
- TypeScript client with no runtime dependencies.
- Export of one user's memory as JSON, NDJSON or Markdown.

### Models

- Optional chat, embedding and rerank endpoints, each set by its own environment prefix. Any OpenAI-compatible server works.
- Retries and a circuit breaker for model calls. Every model failure falls back to rules, and the response says so.
- `onemem models check` shows the configured endpoints with keys masked.
- `onemem embed` commands set and inspect the vector width.

### Operations

- One binary with the commands `serve`, `migrate`, `doctor`, `policy`, `stats`, `export`, `purge`, `candidates`, `token`, `tenant`, `user`, `group`, `audit`, `embed` and `version`.
- Docker Compose setup with a migration job and a restricted serving login, and a hardened systemd unit.
- `onemem doctor` checks the database, the roles, the indexes, the identity tables and the policy.
- Prometheus metrics on a separate listener, and OpenTelemetry-compatible tracing over OTLP/HTTP. Both are off by default.

### Known limits

- One server process per database. There is no active-active setup.
- No admin HTTP interface. Tenants, users, tokens and policies are managed with the CLI.
- No import command. A memory export is a readable copy, not a restore source.
- No Redis cache. Caches and rate limits are per process.
- Policy changes on a server take effect within about five seconds. A local policy file is read at startup.
- Point-in-time recovery is not provided. Use nightly dumps and the backup script.
