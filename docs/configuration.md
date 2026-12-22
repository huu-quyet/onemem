# Configuration â€” process config, memory policy, SDK

**Status:** P0 shipped; P1 in delivery Â· **Decisions:** Q18 (C1-C), Q19 (canonical database + export; SQLite part superseded 2026-12-22)
**Related:** [operations.md](operations.md), [architecture.md](architecture.md), [context-pipeline.md](context-pipeline.md), [tech-stack.md](tech-stack.md)

---

## 1. Three planes, never mixed

| Plane | Contains | Local/desktop | Server |
|---|---|---|---|
| **Process config** | auth mode, listen, DB, JWKS, cache, log, timeout | env + flag | env + flag |
| **Memory policy** | budget, compaction, recall, retention, capture | `onemem.json` in the project; a `tenant_policies` row wins if one exists | `tenant_policies` in PG |
| **SDK/client** | endpoint, token, project | Go `NewClient(...)`; Python `OneMem(db_url=..., policy=...)` starts a local hub | `NewClient(...)`, **no** policy |

Why the split: policy affects the prompt prefix and the cache; if the client sent policy with every request the cache would break and the client could widen retention/budget itself. The server must be the source of truth for policy.

---

## 2. Process config

Precedence: **flag > env > default**. Do not read `.env` automatically in production.

Main variables (full list in [operations.md](operations.md) Â§2):

```text
ONEMEM_AUTH_MODE=embedded|federated|hub_managed
ONEMEM_LISTEN_ADDR=127.0.0.1:8080
ONEMEM_DB_URL=postgres://...            # required in every mode
ONEMEM_DATA_DIR=~/.onemem
ONEMEM_TENANT_SLUG=local
ONEMEM_USER_EXTERNAL_REF=local
ONEMEM_JWT_ISSUER=https://a.example.com,https://b.example.com
ONEMEM_JWT_AUDIENCE=onemem
ONEMEM_JWKS_URL=https://a.example.com/jwks.json,https://b.example.com/jwks.json
ONEMEM_READONLY_DB_URL=postgres://...   # optional; onemem doctor probes
ONEMEM_JIT_TENANT_REGEX=^corp-[a-z0-9-]+$
ONEMEM_SCIM_TOKEN=...
ONEMEM_SCIM_TENANT=corp-acme
ONEMEM_SCIM_ISSUER=https://idp.example.com
ONEMEM_RATE_LIMIT_ENABLED=true
ONEMEM_RATE_LIMIT_IP_RPS=50
ONEMEM_RATE_LIMIT_USER_RPS=20
ONEMEM_ENCRYPTION_ENABLED=false
ONEMEM_ENCRYPTION_KEY=<32-byte base64>
ONEMEM_CACHE_DRIVER=auto|bbolt|lru|none
ONEMEM_EXTRACT_ENABLED=true
ONEMEM_LOG_LEVEL=info
```

**Invariant:** `embedded` binds loopback only; otherwise refuse to start (except tests with `ONEMEM_ALLOW_INSECURE_EMBEDDED=1`).

**Issuers and key sets.** `ONEMEM_JWT_ISSUER` and `ONEMEM_JWKS_URL` are comma-separated lists of the same length, matched by position: entry *i* of `ONEMEM_JWKS_URL` (an HTTPS JWKS URL or a PEM file path) is the only key set that verifies tokens whose `iss` is entry *i* of `ONEMEM_JWT_ISSUER`. A key trusted for one issuer cannot sign for another. `serve` refuses to start when several issuers would share one key set, when the counts differ, or when a list entry is empty.

**`ONEMEM_READONLY_DB_URL`** (PostgreSQL, optional) is the connection `onemem doctor` uses for its catalog and schema probes; `ONEMEM_DB_URL` is then only inspected as the identity `serve` runs with. It must be a login that is a member of `onemem_readonly` and not of `onemem_app`, with no SUPERUSER, BYPASSRLS or table ownership, otherwise doctor fails `readonly-role`. Without it, doctor probes through `ONEMEM_DB_URL` and switches to `onemem_readonly` when that login is `NOINHERIT`. Row level security still applies to the read-only role, so tenant-scoped probes (`tenant-policy`, `epochs`) see no rows through it. `onemem stats` does not read this variable yet.

**`/readyz` auth check** follows `ONEMEM_AUTH_MODE`: `embedded` reports `ok`; `hub_managed` follows the database check (`ok` or `down`, API keys live there); `federated` reports `ok` while the key sets refresh and `degraded` while a JWKS refresh keeps failing. `degraded` does not make `/readyz` return 503: cached keys keep verifying and unknown `kid`s fail closed, and failing readiness on every replica would turn an IdP outage into a hub outage. Alert on `checks.auth != "ok"` instead.

`ONEMEM_ENCRYPTION_ENABLED` seals non-indexed blobs only: `events.extra` is written as `enc:v1:...` with AES-GCM (key derived per tenant and field), while `content`, the search text and every indexed column stay plaintext so full-text search and dedup keep working. Off by default; a deployment without a key still reads rows written in plaintext.

`ONEMEM_DB_URL` (or `--db-url`) is required in every mode, `embedded` included; startup fails without it. The database needs the `vector` extension and the migrations applied with `onemem migrate`.

`ONEMEM_DATA_DIR` (default `~/.onemem`) is a local working directory. It holds no database: `onemem doctor` checks that it is writable and has free disk space.

`ONEMEM_EXTRACT_ENABLED` (default `true`) enables the extraction worker and the enqueue after a successful batch of events. Both this flag and the policy's `capture.extract_enabled` must be true. Even then the worker starts only when a chat model is configured (`ONEMEM_LLM_BASE_URL`/`_MODEL`); without one, `onemem serve` logs `extract worker not started: ONEMEM_LLM_BASE_URL is not set` and the queue stays empty rather than filling with work it cannot drain. Extraction is still reachable on demand with `onemem extract --session <id>`.

`~` in a path is expanded by onemem via `os.UserHomeDir()`; the shell expands it too if unquoted. Prefer absolute paths in production.

---

## 3. `onemem.json` â€” memory policy

### 3.1 Location and discovery

- Name: `onemem.json` (exactly this name; `.onemem.json` is not supported in P0).
- Local: `--policy <path>` > `ONEMEM_POLICY_FILE` > `./onemem.json` walk-up to git root/home > default.
- Server: the file is **not** read at `serve`; use `onemem policy apply`.
- Strict JSON: unknown field â†’ error; no comments; no YAML/TOML.

### 3.2 Schema

```json
{
  "schema_version": 1,
  "project": "onemem",
  "storage": {
    "dir": "~/.onemem",
    "export": {
      "enabled": true,
      "format": "markdown"
    }
  },
  "context": {
    "model_window_tokens": 32000,
    "reserved_output_tokens": 4000,
    "max_input_tokens": 28000,
    "recall_budget_tokens": 8000,
    "history_keep_tokens": 12000,
    "block_budget_pct": {
      "skills": 2,
      "procedures": 5,
      "profile": 3,
      "summary": 15,
      "facts": 10
    }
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

### 3.3 Meaning of each group

| Group | Field | Meaning |
|---|---|---|
| `storage` | `dir` | Validated but not used by the hub: data lives in `ONEMEM_DB_URL`, and `onemem export` writes to `--out` |
| `storage.export` | `enabled`, `format` | Validated only; there is no periodic export. Run `onemem export --format markdown` or `json` |
| `context` | `model_window_tokens` | The model's context window; **not** something OneMem enforces on the host |
| `context` | `max_input_tokens` | Cap for the part OneMem packs; must be â‰¤ window âˆ’ reserved |
| `context` | `recall_budget_tokens` | Default budget for `/v1/recall`; the client may ask lower, never higher |
| `context` | `block_budget_pct` | % of budget for skills/procedures/profile/summary/facts; history gets the remainder |
| `compaction` | `mode` | `host` (host summarizes), `hub` (hub summarizes on request, never inline on write), `off` |
| `compaction` | `trigger_tokens` | **advisory** threshold for the client; no client is forced |
| `compaction` | `target_tokens` | Desired summary size |
| `compaction` | `keep_recent_tokens` | History kept after compaction |
| `retrieval` | `top_k`, `candidate_k`, `rrf_k`, `mmr_lambda` | Recall parameters |
| `retrieval.rerank` | `enabled`, `top_in`, `top_out`, `timeout_ms`, `max_doc_chars` | Optional cross-encoder stage; absent or `enabled: false` keeps the P0 hash. `max_doc_chars` (default 240, 64–2000; unset keeps the hash) bounds the excerpt of each candidate the reranker scores |
| `retrieval.rewrite` | `enabled`, `budget_tokens_per_day` | Optional query rewrite; off unless enabled and the budget is positive |
| `retrieval.c6` | `enabled` | Optional semantic recall cache; every tenant must opt in |
| `capture` | `strict_capture` | Fail-closed for compaction when the hub fails |
| `capture` | `extract_enabled` | Enable the extractor; without a chat profile it runs the heuristic tiers only |
| `extract` | `budget_tokens_per_day` | Model tokens one user may spend per day on extraction; `0` (or absent) is unlimited |
| `extract` | `auto_accept`, `min_confidence` | Promote a candidate without review when it clears the threshold; default holds everything |
| `extract` | `novelty_threshold`, `dedupe_threshold` | Tier-2/3 similarity floors; the defaults are `0.80` and `0.92` |
| `extract` | `reinforce_rate` | Share of remaining doubt one new confirmation of a live fact removes, `0 < rate ≤ 1`, default `0.15` ([memory-model.md](memory-model.md) §3.2.2); a project may only lower it |

The `extract` block is a pointer like the retrieval stages: leave it out and `policy_version` is byte-identical to P0. It is opt-in per tenant:

```json
"extract": {
  "budget_tokens_per_day": 50000,
  "auto_accept": false,
  "min_confidence": 0.9,
  "novelty_threshold": 0.8,
  "dedupe_threshold": 0.92,
  "reinforce_rate": 0.15
}
```

With `auto_accept: false` (the default) every candidate waits in `memory_candidates` for `onemem candidates approve`. Turning it on is a real decision: an auto-accepted fact enters recall without a human reading it, which is why the default is the conservative one. `budget_tokens_per_day` is charged before each model call; when it is exhausted the window is still extracted on the heuristic tiers and the job records `model_budget_exhausted` — a turn is never blocked.

The three optional stages are pointers with `omitempty`: leave them out and the marshalled policy is byte-identical to P0, so `policy_version` does not change. A tenant opts in explicitly:

```json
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

`rerank` falls back to the Phase 4 RRF order and adds `rerank_disabled` on any error or timeout; it never fails or retries the request. Recall with nothing to rerank (no candidates) reports no code. The reranker scores a bounded excerpt of each candidate, at most `max_doc_chars` characters around the query terms ([context-pipeline.md §4.3](context-pipeline.md)); a project policy can only lower it. `c6` keeps recall results for 30 minutes and is dropped by a forget and by any `epoch_hot` change. A missing rerank profile is not an error: the step logs nothing and the items keep their fused order.

The rerank endpoint comes from the environment, not from the policy: set `ONEMEM_RERANK_BASE_URL` and `ONEMEM_RERANK_MODEL`. `ONEMEM_RERANK_PATH` (default `/rerank`) and `ONEMEM_RERANK_FORMAT` (`cohere`, the default, posting `{model,query,documents,top_n}`; or `tei`, posting `{query,texts}`) select the wire shape. Without a rerank endpoint the server still starts and recall stays on the Phase 4 path. Rewrite uses `ONEMEM_LLM_*`; without it, enabling rewrite only skips the stage.

**Not in the file:** API key, DSN, JWT secret, embedding API key, bearer token. Secrets only via env/secret manager.

### 3.4 Validation

Reject the policy if:

- `schema_version != 1`.
- `max_input_tokens < 1024` or `recall_budget_tokens > max_input_tokens`.
- `target_tokens >= trigger_tokens` or `keep_recent_tokens > max_input_tokens`.
- Total `block_budget_pct` of the listed blocks > 100.
- `compaction.mode` outside `host`, `hub` and `off`.
- Unknown field, wrong type.

The file does **not** declare `policy_version`; the loader computes it from **canonical JSON** (sha256, 12 hex) and returns it via CLI/API. Change the file â†’ version changes â†’ C2/C3/C6 miss as intended.

---

## 4. Local / embedded

### 4.1 CLI

```bash
onemem serve --policy ./onemem.json
# or set ONEMEM_POLICY_FILE
```

- `serve` reads policy once at start; changing the file requires a restart (P0 has no hot reload).
- `ONEMEM_DB_URL` must point to a migrated PostgreSQL database; the embedded identity is the seeded tenant and user `local`.
- `onemem doctor` checks file parse/validate, that `ONEMEM_DATA_DIR` is writable, and that the database is reachable and migrated.
- `onemem export` writes a readable copy into `--out` (default `./exports/<timestamp>`).

### 4.2 SDKs with a local hub

```python
with OneMem(db_url="postgres://...", policy="./onemem.json") as hub:
    hub.client.retain("I prefer short answers")
```

- Python `OneMem` runs `onemem migrate` and `onemem serve` in `embedded` mode; `db_url` falls back to `ONEMEM_DB_URL`. `close()` keeps the database.
- The Go SDK is an HTTP client only (`onemem.NewClient(baseURL, token)`); start `onemem serve` yourself. The in-process client was removed on 2026-12-22.

### 4.3 Export

```bash
onemem export --format markdown --out ./exports   # ONEMEM_AUTH_MODE=embedded
```

- Read-only; no import in P0.
- Markdown has frontmatter (`id`, `kind`, `valid_from`, `confidence`); events are exported as JSONL.
- `rg` over `exports/` is a debugging tool, **not** a recall path.

---

## 5. Server

### 5.1 Policy apply

```bash
onemem policy apply --tenant default --file ./onemem.json
onemem policy show --tenant default
```

- Validate against the same schema; store `tenant_policies(policy jsonb, policy_version, updated_at, updated_by)`. The canonical encoding is stored, not the operator's formatting.
- No admin HTTP in P0; the CLI connects with `ONEMEM_DB_URL` (or `--db-url`) and works in every mode. In `embedded`, target the tenant `local`; without a stored row the hub uses the `onemem serve --policy` file.
- Apply is idempotent by hash; same hash â†’ no-op and no audit row. A change writes one `audit_log` row (`policy.apply`).
- `onemem policy show --file <path>` validates a local file without a database; `--tenant` prints what the tenant runs on (the built-in default when no row exists).
- Clients may not send policy over HTTP.

### 5.1.1 Project policy

A project policy narrows the tenant policy for one project scope key:

```bash
onemem policy project apply --tenant default --scope-key prj_0123456789abcdef --file ./project.json
onemem policy project show  --tenant default --scope-key prj_0123456789abcdef
```

- Stored in `project_policies(tenant_id, scope_key, policy, policy_version, updated_at, updated_by)`, PK `(tenant_id, scope_key)`, RLS forced.
- The file is a full validated policy document, but the resolver applies it with `Narrow`: budget/limit fields become `min(tenant, project)`, confidence floors become `max`, and enable flags are ANDed. A project can only be stricter; a widening value in the file is clamped, never accepted.
- Effective `policy_version` is a hash over both layers, so a project policy change invalidates C2/C3/C6 for that project key only.
- Requesters select it with `scope.scope_key`; no key means the tenant policy alone.
- The in-process resolver cache is bounded (1024 entries, LRU + TTL); a hub with many projects cannot grow it without limit.

### 5.2 What may a request override?

Only **narrowing**:

- `budget_tokens` â‰¤ `context.recall_budget_tokens`.
- `kinds`, `filters`, `top_k` â‰¤ policy.
- May not change `trigger_tokens`, retention, `strict_capture`, `extract_enabled`.

### 5.3 Cache

- C2: add `pv:{policy_version}`.
- C3: add `sk:{scope_key}:` before `qh` and `pv:{policy_version}` (policy changes top_k/retrieval; the scope key separates projects).
- C6: key carries `t:{tenant}:u:{user}:a:{agent}:sk:{scope_key}` plus `qh`, `iv`, `f` and `pv:{policy_version}`, with `epoch_hot` in the envelope.
- The server resolves the policy per tenant and caches it in-process for 5 s, so a `policy apply` reaches every instance within that window without a restart. A stored policy that is unreadable or fails validation never fails a request: the server keeps serving the last good policy, or the `--policy` file / built-in default if there was none, and logs a warning. `policy_version` feeds the C2 key, so a changed policy misses the cache.

### 5.4 Relationship with `tenant_policies`

- The table exists in every mode. `embedded` normally has no row and uses the file; a stored row wins over the file.
- `tenant_policies` has `tenant_id`, RLS; the app role is granted DML so the CLI `policy apply` can use the same DSN, but the API has **no** policy route â€” only the CLI writes. A separate admin role is deferred to P1.
- No row â†’ the server uses the `--policy` file, or the built-in default if none was given; `doctor` warns for tenants that would run on the built-in default and fails when a stored policy does not parse or its recorded hash is stale.

---

## 6. Precedence

### Local

```text
defaults < ./onemem.json (nearest) < `ONEMEM_POLICY_FILE` < `--policy` < `tenant_policies` row, if any
```

### Server

```text
defaults < tenant_policies < request narrowing
```

Process config always: `flag > env > default`.

---

## 7. What is not done in P0

- No YAML/TOML, no JSONC/comments.
- No policy hot reload.
- No Markdown/JSON import.
- No admin HTTP/UI.
- No secrets in `onemem.json`.
- No `ripgrep` in `/v1/recall`.

### 7.1 Retention purge

```bash
onemem serve --purge-interval 1h --retention-window 168h
onemem purge --older-than 168h --batch 1000
```

- `--purge-interval` (default `1h`, `0` disables) runs the short-retention purge inside `serve`; `onemem purge` runs one pass for cron-style scheduling.
- `--retention-window` (default `168h`) sets how old a `short` row must be before it is redacted; batches default to 1000 rows per tenant.
- `legal_hold` rows are never purged and never matched by `forget --before`.

---

## 8. Minimum testing

1. Valid policy â†’ start; invalid policy â†’ exit 2, printing the failing field.
2. Unknown field is rejected.
3. `max_input_tokens`/`recall_budget` exceeded â†’ rejected.
4. Local file change â†’ version changes; C2/C3 miss.
5. Server apply â†’ `policy show` matches; a request asking for a larger budget is capped.
6. `tenant_policies` RLS: tenant 2 cannot read tenant 1's policy.
7. Export creates files; `rg` finds them; `serve` does not depend on export.
8. `doctor` reports a missing/invalid policy.

---

## 9. Review when

- Per-project/monorepo policy is needed.
- Admin HTTP/UI or SCIM is needed.
- A canonical file (vault mode) is needed.
- Hot reload/remote config is needed.


