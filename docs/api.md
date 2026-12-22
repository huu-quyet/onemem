# HTTP API v1

**Status:** P0 shipped; P1 in delivery · **Base path:** `/v1` · **Transport:** HTTPS (except `embedded` loopback) · **Content-Type:** `application/json`
**Canonical event shape:** [event-envelope.md](event-envelope.md) + [schemas/event-v1.schema.json](schemas/event-v1.schema.json) · **Policy:** [configuration.md](configuration.md) (Q18)

This is the client contract with the core ([client-contract.md](client-contract.md) explains how any agent plugs in). The memory verbs are `remember` (`/v1/events`), `retain` (`/v1/memories`), `recall`, `forget` and `compact`, plus health. There are no admin endpoints in P0; admin uses the CLI.

---

## 1. Common conventions

### 1.1 Auth

| Mode | Credential | Tenant/user taken from |
|---|---|---|
| `embedded` | No header; loopback only | Server config (`ONEMEM_TENANT_SLUG`, `ONEMEM_USER_EXTERNAL_REF`) |
| `federated` | `Authorization: Bearer <JWT>` | JWT `iss` + `tenant` + `sub`, mapped via `tenant_links`/`user_links`; JIT if absent |
| `hub-managed` | `Authorization: Bearer om_...` | API key → `api_tokens` → tenant/user |

**Invariant:** `tenant_id`/`user_id` in the body (if present) must match the credential; a mismatch → `403 tenant_mismatch`. Never trust `X-Tenant-Id`.

Required JWT:

```json
{
  "iss": "https://idp.example.com",
  "sub": "user-123",
  "aud": "onemem",
  "exp": 1767225600,
  "tenant": "acme"
}
```

- Signature per the issuer's JWKS; `alg` only RS256/ES256 (no `none`, no HS256 with a public key).
- `exp`/`nbf` checked; clock skew ≤ 60 s.
- `tenant` is the **external tenant id**, not the internal UUID; resolved via the link.
- Default scope `memory.read memory.write`; P0 has no complex roles.

### 1.2 Headers

| Header | Required | Meaning |
|---|---|---|
| `Authorization` | Depends on mode | Bearer JWT/API key |
| `Content-Type` | Yes | `application/json` |
| `X-Request-Id` | No | Sent by the client; echoed by the server; generated if absent |
| `Idempotency-Key` | No | For `/v1/forget`, `/v1/compact`; events already have `event_id` |
| `X-Onemem-Client` | No | `client-name/version` for tracing |

### 1.3 Error envelope

```json
{
  "error": {
    "code": "invalid_request",
    "message": "event 3: turn requires role",
    "details": [{"index": 3, "field": "role"}],
    "request_id": "req_01J..."
  }
}
```

| HTTP | `code` | When |
|---|---|---|
| 400 | `invalid_request` | JSON/schema/field is wrong |
| 401 | `unauthenticated` | Credential missing/wrong/expired |
| 403 | `forbidden` | Token valid but missing scope |
| 403 | `tenant_mismatch` | Body/scope does not match the token |
| 403 | `forbidden_host` | Embedded mode received a non-loopback `Host` (DNS rebinding) |
| 403 | `forbidden_origin` | Embedded mode received a non-loopback or `null` `Origin` |
| 403 | `jit_denied` | The tenant claim is not allowed to auto-provision |
| 404 | `not_found` | Session/fact/request does not exist in the tenant |
| 409 | `seq_conflict` | `(session, seq)` collides with a different event |
| 409 | `idempotency_conflict` | Same `Idempotency-Key`, different payload |
| 413 | `payload_too_large` | Event/batch exceeds the limit |
| 422 | `unprocessable_event` | Envelope is valid JSON but violates its kind |
| 429 | `rate_limited` | Per-IP or per-(tenant,user) budget exhausted; `Retry-After` says when to retry |
| 503 | `unavailable` | DB/auth/cache not ready |
| 500 | `internal` | Error that leaks no detail |

Never return stack traces, SQL, or another tenant's memory content.

### 1.4 Rate limits

Every `/v1/*` request passes two token buckets:

| Bucket | Key | When | Default |
|---|---|---|---|
| Pre-auth | client IP from the TCP peer (never `X-Forwarded-For`) | before credential lookup | 50 rps, burst 100 |
| Authenticated | `(tenant_id, user_id)` | after authentication | 20 rps, burst 40 |

The pre-auth bucket runs first so a flood of bad keys cannot force token
lookups. The authenticated bucket is per user, not per token, so rotation or a
second token does not buy extra budget; a tenant policy may override it with
`rate_limit.per_user_rps` / `rate_limit.per_user_burst`. `ONEMEM_RATE_LIMIT_*`
controls the process defaults and `ONEMEM_RATE_LIMIT_ENABLED=0` turns the
middleware off. A rejection is `429 rate_limited` with `Retry-After` in whole
seconds (at least 1).

### 1.5 P0 limits (fixed in config)

| Limit | Value |
|---|---|
| `content` per event | ≤ 256 KiB UTF-8 |
| Envelope (excluding `content`) | ≤ 8 KiB |
| `/v1/events` batch | ≤ 100 events or 8 MiB/request |
| recall `budget_tokens` | 1.024–28.000 |
| Request timeout | 30 s (ingest), 10 s (recall) |
| Idempotency TTL | 24 h |

---

## 2. `POST /v1/events` — remember

Write a batch of events into the journal. **Atomic per batch**: one invalid event → no event is written; a duplicate `event_id` is not an error.

### Request

```json
{
  "events": [
    {
      "schema_version": 1,
      "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c05",
      "tenant_id": "00000000-0000-0000-0000-000000000001",
      "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
      "agent_id": "my-agent",
      "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
      "seq": 5,
      "ts": "2026-11-03T10:31:05.220Z",
      "kind": "turn",
      "role": "user",
      "content": "Research settled the remaining options.",
      "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0"}
    }
  ]
}
```

### Response `200`

```json
{
  "accepted": [{"event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c05", "seq": 5}],
  "duplicates": [],
  "received_at": "2026-11-03T10:31:05.900Z",
  "request_id": "req_01J..."
}
```

- `accepted`: newly written events, each with the `event_id` and the `seq` it holds (the client marks these acked).
- `duplicates`: events that already existed (idempotent, does not increment seq); same shape.
- `rejected` (only when present): `{index, code, message}` per invalid item.
- Whole batch invalid → `422`/`400`, `accepted=0`; no partial write.
- `seq_conflict` → `409`, batch not written; the client must reconcile the session.

### Validation

Per JSON Schema + additional rules:

| Code | Condition |
|---|---|
| `schema_version_unsupported` | `schema_version != 1` |
| `tenant_mismatch` | `tenant_id`/`user_id` differ from the token |
| `agent_unknown` | `agent_id` outside the 4 hosts (P0) |
| `seq_conflict` | same seq, different id |
| `kind_invalid` | kind outside the 8 |
| `role_required` | `turn` missing role |
| `content_required` | kind needs content but both content/ref are missing |
| `tool_fields_required` | tool_call/result missing call_id/name/ok |
| `compaction_fields_required` | missing phase/actor/trigger |
| `content_too_large` | > 256 KiB |
| `timestamp_skew` | `ts` differs from hub time by more than 24h and the request is not in replay mode |

### Curated kinds

`note` and `decision` events are curated memory, not captured chatter, so they
also require the `memory.curate` scope; the batch is rejected with
`403 insufficient_scope` when the token lacks it.

A decision's `confirmed_by` is always the authenticated user the server fills
in. A value placed in `extra["x-exp.confirmed_by"]` by a client is discarded,
so a decision cannot claim someone else confirmed it.

### Replay mode — `X-OneMem-Replay: true`

Re-sending a recorded transcript (backfill, migration, fixtures) sets the
`X-OneMem-Replay: true` request header. In replay mode the hub skips the 24h
`timestamp_skew` check, keeps the `seq` supplied by the client when the events
are already numbered, and stores `extra["host.replay"] = true` on every accepted
event so projections can tell replayed history from live turns. All other
validation is unchanged; a `seq` that collides with an existing one still
returns `409 seq_conflict`.

---

## 2.1 `POST /v1/memories` — retain plain messages

The framework-neutral write path: send conversation messages, and the hub builds
the Event v1 envelopes (session start, one `turn` per message, ids, timestamps,
provenance `<agent>/memories`). Requires `memory.write`.

```json
{
  "agent_id": "my-agent",
  "session_id": "thread-42",
  "messages": [
    {"id": "m1", "role": "user", "content": "We deploy on Fridays."},
    {"id": "m2", "role": "assistant", "content": "Noted."}
  ],
  "metadata": {"channel": "support"}
}
```

- Send `messages` (1–99) or a single `content` string (stored as one user turn), not both. Unknown fields are rejected.
- `agent_id` defaults to the principal's agent, then `api-client`; `session_id` defaults to `default`. The hub session is derived from `(tenant, agent_id, session_id)`, so repeated calls land in the same session.
- A message `id` makes its event id deterministic: a retried call stores nothing twice. Without `id` every call stores new turns.
- `metadata` is stored on each turn as `extra["x-metadata"]`. `X-OneMem-Replay: true` works as on `/v1/events`.
- Every built event passes the same validation as `/v1/events`; a credential or an invalid message returns 422 `unprocessable_event` with `details.index` = the message index.

Response `200`:

```json
{"session_id": "0190…", "agent_id": "my-agent", "accepted": 3, "duplicates": 0, "rejected": 0,
 "received_at": "2026-12-17T10:00:00Z", "request_id": "…"}
```

`accepted` counts the session start on the first call.

## 3. `POST /v1/recall` — recall

Return relevant memory + packed context. Sync, may hit the C3 cache.

### Request

```json
{
  "query": "which decision is settled for the backend?",
  "scope": {"agent_id": "my-agent", "session_id": "0190...", "scope_key": null},
  "budget_tokens": 8000,
  "kinds": ["fact", "profile", "skill", "procedure"],
  "filters": {
    "min_confidence": 0.5,
    "valid_at": "2026-11-03T00:00:00Z",
    "tags": ["backend"]
  },
  "top_k": 12,
  "include_context": true
}
```

- `scope.tenant_id`/`user_id` are **not** sent; taken from the token. `agent_id`/`session_id` optional.
- `scope.scope_key` is the project key (`prj_` + 16 lowercase hex) sent by clients as `extra["x-exp.scope_key"]`. It adds project-scoped facts for that project only; omitting it returns no project facts. A malformed key is `400 invalid_request`, and the key is part of the C3/C6 cache keys, so two projects never share a cached recall.
- `kinds` defaults to `["fact","profile"]`; `procedure`/`skill` only when the client asks. In P0 there is no skill/procedure store to search, so asking for them returns no items and adds `skill_unavailable` / `procedure_unavailable` to `degraded`. `fact` returns every stored fact kind; `preference`, `entity`, `relation` and `event` narrow to that stored kind. An unknown kind is `400 invalid_request`.
- `budget_tokens` must be 1024–28000 (`400 invalid_request` otherwise) and is capped by `context.recall_budget_tokens` in the tenant policy, which is resolved per tenant (`tenant_policies`, see [configuration.md](configuration.md)); the request may narrow the policy, never widen it, and may not send policy (Q18). `top_k` is capped the same way.
- `filters.valid_at` (RFC 3339) returns the facts that were in force at that instant; without it only currently valid facts are returned. `filters.min_confidence` must be within 0–1.
- `filters.tags` is applied to fact tags (stored in `memory_facts.extra.tags`): a fact matches only when it carries every requested tag, and untagged facts are skipped. `kinds` narrows the stored fact kinds and the journal (`event` items) stays in the fused ranking unless `min_confidence` is set.
- `filters.kinds` mirrors the top-level `kinds` field and is accepted for callers that keep all retrieval knobs under `filters`.
- A `profile` item (the active profile document) is returned first when the kind is requested and one exists.
- `include_context=true`: return the packed `context.rendered`; if false, items only.

### Response `200`

```json
{
  "items": [
    {
      "id": "0190...",
      "kind": "fact",
      "content": "Backend: PostgreSQL + pgvector cho cả 3 mode.",
      "score": 0.91,
      "confidence": 0.95,
      "valid_from": "2026-11-03T22:00:00Z",
      "valid_to": null,
      "provenance": {"event_ids": ["0190..."]},
      "tokens": 24
    }
  ],
  "context": {
    "rendered": "...",
    "tokens": 3120,
    "blocks": [
      {"id": "profile", "tokens": 180},
      {"id": "facts", "tokens": 420},
      {"id": "history", "tokens": 2520}
    ]
  },
  "cache": {
    "c3": "hit",
    "c6": "hit",
    "epoch_hot": 42,
    "hint": {
      "stable_blocks": ["profile"],
      "stable_tokens": 180,
      "prefix_hash": "9f2c41aa7be03d15",
      "volatile_from": "history"
    }
  },
  "degraded": [],
  "request_id": "req_01J..."
}
```

- `items[].provenance.event_ids` is required.
- `cache.hint` marks the provider-cacheable prefix of `context.rendered`. It is present only with `include_context: true` and at least one non-empty stable block (`system`, `skills`, `procedures`, `profile`, `summary`), and is provider-neutral: the hub never emits provider parameters. `prefix_hash` is the first 16 hex characters of the SHA-256 of the stable blocks joined with a blank line, which is exactly the leading part of `context.rendered`. `history` is excluded from the stable prefix because the history window slides once the budget is full. A client places that prefix first and sets its provider's cache parameters itself ([client-contract.md](client-contract.md) §7).
- Never return chain-of-thought, embeddings, or other internal scores.
- `degraded` e.g. `["no_embedding","rerank_disabled","skill_unavailable"]`. Embedding-specific codes: `no_embedding` (no model configured or healthy, recall used FTS + graph), `embed_timeout` (the query embed exceeded the query deadline, `ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS`, default 50 ms, and was abandoned without retrying), `embedding_dim_mismatch` (the model's width differs from `index_meta`; run `onemem embed init`). A degraded embedding never fails the request: the lexical and journal sources still answer. `rerank_disabled` means the tenant enabled `retrieval.rerank` but the call failed, timed out or no rerank profile is configured; the items keep their Phase 4 RRF order and the stage is not retried.
- If there is no item: `200` with `items: []`; not an error.

### Behavior

- C6 hit first, when the tenant opted into `retrieval.c6`: the recall payload is keyed on `t:{tenant}:u:{user}:a:{agent}:sk:{scope_key}:qh:{query_hash}:iv:{index_version}:f:{filters}:pv:{policy_version}` and the same `epoch_hot`; `cache.c6` reports `hit` or `miss` and is omitted when the layer is off. C6 holds recall results only, never model answers, and expires after 30 minutes.
- C3 hit if same tenant, user, query hash, filter, `index_version` and `epoch_hot`. The cache key carries `u:{user}`, so one user's entry is never served to another.
- Query rewrite runs only on a miss, and only when `retrieval.rewrite.enabled` and the tenant's daily budget allows it; it is charged separately and never delays a cache hit.
- Sources: fact full-text, journal full-text (`turn`/`note`/`decision` events) and, when an embedder is configured, fact vector search. Hits are fused with reciprocal-rank fusion, filtered for validity, then MMR-diversified.
- No embedding → FTS + journal. Lexical matching requires every query term
  (AND); if that yields nothing and the query has more than one term, the
  server retries with any term (OR) before returning an empty result.
- Budget exceeded → truncate per [context-pipeline.md](context-pipeline.md) §3.
- Tenant filter applied before retrieval; no post-filter.

---

## 4. `POST /v1/forget` — forget

Tombstone/redact by selector. Return a receipt; purge cache async.

### Request

```json
{
  "selector": {
    "event_ids": ["0190..."],
    "fact_ids": [],
    "session_id": null,
    "query": null,
    "before": null
  },
  "reason": "user_request",
  "dry_run": true
}
```

Exactly one selector per request: `event_ids`, `fact_ids`, `session_id`, `query`, or `before`.

- `query` resolves matching current facts through the text index, closes them, and redacts the journal events that produced them. `dry_run` defaults to **true** for this selector: an omitted flag previews and deletes nothing.
- `before` (RFC 3339) closes facts created before the instant and leaves journal events alone.
- The other selectors keep `dry_run` defaulting to false. `dry_run=true` returns the affected counts without writing.

### Response `200`

```json
{
  "receipt_id": "0190...",
  "tombstones": 3,
  "facts_closed": 2,
  "candidates": 1,
  "cache_purged": false,
  "purge_pending": true,
  "dry_run": false,
  "request_id": "req_01J..."
}
```

- `tombstones`: events redacted.
- `facts_closed`: facts closed via `valid_to`/`tx_to`.
- `candidates`: pending candidates closed or deleted for the same target.
- `dry_run`: echoes the mode the server used, which matters for `query`.
- `cache_purged` / `purge_pending` are booleans. `cache_purged=false` + `purge_pending=true`: the epoch was already incremented, so stale cache entries are unreachable, but the physical purge failed or is still to run; the client does not need to retry.
- Audit is not deleted; the audit records selector + actor.

### Errors

| Status | Code | Cause |
|---|---|---|
| 400 | `invalid_request` | empty selector, more than one selector, or an unparsable `before` |
| 403 | `insufficient_scope` | token lacks `memory.forget` |
| 404 | `not_found` | selector matches nothing that exists for this user |

`before` and a retention purge never touch a fact whose `privacy.retention_class` is `legal_hold`.

### Idempotency

`Idempotency-Key` (≤ 255 bytes) is honored on `/v1/forget` and `/v1/compact`. The key is scoped to the tenant and the endpoint and kept for 24 h.

- Same key + same payload returns the stored response unchanged, with the header `Idempotency-Replayed: true`. "Same payload" compares the JSON value, so key order and whitespace do not matter.
- Same key + different payload → `409 idempotency_conflict`.
- Only `2xx` responses are stored; a `4xx`/`5xx` is not, so a corrected retry under the same key runs normally.
- Two simultaneous first requests with one key may both run; both operations are themselves safe to repeat and the first stored response wins.

---

## 4.1 `GET` / `PUT /v1/profile` — profile document

The profile is the durable, agent-facing summary of the caller: preferred
languages, review style, standing instructions. Reads and writes are scoped to
the caller's user; `agent_id` selects an agent-specific profile.

### `GET /v1/profile?agent_id=my-agent`

```json
{
  "profile": {
    "id": "0190...",
    "version": 4,
    "content": {"role": "reviewer", "stack": ["go"]},
    "rendered": "- role: reviewer\n- stack: [\"go\"]",
    "token_count": 9,
    "source_event_ids": ["0190..."],
    "updated_at": "2026-11-05T09:00:00Z"
  },
  "request_id": "req_01J..."
}
```

- The default `agent_id` is the authenticated agent; one token cannot read
  another agent's profile.
- `404 profile_not_found` when no profile exists yet; the caller should `PUT`.

### `PUT /v1/profile`

```json
{
  "agent_id": "my-agent",
  "content": {"role": "reviewer", "stack": ["go"]},
  "rendered": "",
  "source_event_ids": ["0190..."]
}
```

- `content` must be a JSON object; it is stored verbatim as one profile version.
- `rendered` is optional. When empty the server renders canonical
  `- key: value` lines, sorted by key, so unchanged content keeps a stable
  prefix for provider caching.
- Every write creates a new immutable version and makes it active for
  `(tenant, user, agent)` in one transaction; existing versions are kept.
- A body `tenant_id`/`user_id` that does not match the token is rejected with
  `403 tenant_mismatch`.
- `413 payload_too_large` when the rendered profile exceeds the profile budget.

Provenance: `source_event_ids` records the journal events the profile was built
from; `version` and `updated_at` let a client detect a stale cached copy.

### Errors

| Status | Code | Cause |
|---|---|---|
| 400 | `invalid_request` | content is not a JSON object, or `agent_id` is too long |
| 403 | `insufficient_scope` | write without `memory.write` |
| 403 | `tenant_mismatch` | body names another tenant/user |
| 404 | `profile_not_found` | nothing stored for this scope yet |
| 413 | `payload_too_large` | rendered profile exceeds the budget |

---

## 5. `POST /v1/compact` — compact

Create a new summary generation for the session; does not delete events.

### Request

```json
{
  "session_id": "0190...",
  "target_tokens": 1200,
  "mode": "summary"
}
```

`mode` accepts `summary` (the default when omitted) and `truncate`. `summary` appends a summary generation; `truncate` appends a generation that covers the oldest events until the session fits `target_tokens`, without deleting anything. A `truncate` payload that cannot be represented is `400 invalid_request`. When the tenant policy sets `compaction.mode: off`, a `summary` request returns `409 compaction_disabled`. `target_tokens` must be 1024–28000. `Idempotency-Key` applies (see §4).

When the tenant sets `compaction.mode: hub` **and** a summary model is configured, the request is accepted with `202` and the summary runs on a background queue instead of inline; poll `GET /v1/compact/jobs/{id}` (see §5.0.1) for the result. With `hub` but no model, or with the `host`/`summary` default, the summary is produced synchronously by the heuristic and the response is `200`.

### Response `200`

```json
{
  "summary": "Session focused on settling the backend...",
  "generation": 2,
  "tokens": 1180,
  "strategy": "hub",
  "degraded": [],
  "event_range": {"from_seq": 0, "to_seq": 87},
  "cache_epoch_cold": 8,
  "request_id": "req_01J..."
}
```

- `generation` increases monotonically; old summaries remain queryable.
- `strategy` is `hub` for a summary generation and `truncate` for a truncation.
- `model` is the summarizer that produced the generation (`heuristic` when no
  model ran) and `prompt_version` is the prompt wording it used, so a stored
  generation can be traced to its prompt. Both are also returned by the job
  endpoint below.
- `degraded` carries the reasons a model summary fell back to the heuristic:
  `summary_timeout` (the chat call exceeded the summary timeout),
  `model_unavailable` (provider error, rejected key or empty answer),
  `model_budget_exhausted` (the daily summary token budget is spent), or
  `no_summary_model` when the tenant selects `compaction.mode: hub` and no
  summary model is configured. Embedding codes (`embed_timeout`,
  `no_embedding`) never appear here. The request still succeeds.
- `compaction.pre`/`post` are written if the client has not written them.
- If the session does not exist → `404`.

### 5.0.1 `GET /v1/compact/jobs/{id}` — poll a background compaction

A `202` from `POST /v1/compact` names a job id. Poll this route until `status`
is `done` or `failed`. The job is process-local: an unknown or pruned id is
`404`, and a restart drops in-flight jobs (compaction is idempotent, so simply
request it again).

```json
{
  "job_id": "cmp_req_01J...",
  "session_id": "0190...",
  "status": "done",
  "created_at": "2026-11-11T07:20:00Z",
  "generation": 2,
  "tokens": 1180,
  "strategy": "hub",
  "model": "qwen3.5-4b",
  "prompt_version": "summary-v1",
  "degraded": [],
  "request_id": "req_01J..."
}
```

`status` is `running`, `done` or `failed`; a failed job carries `error`.
Requires the `memory.read` scope.

### 5.1 Timeline: sessions, runs, events

| Route | Returns | Next page |
|---|---|---|
| `GET /v1/sessions` | the caller's sessions, newest first | `cursor=<next_cursor>` |
| `GET /v1/sessions/{id}/runs` | the session's events grouped by `turn_id` and `run_id`, with counts of events, tool calls, tool errors and tokens | `after_seq=<next_after_seq>` |
| `GET /v1/sessions/{id}/events` | the events, in `seq` order | `after_seq=<next_after_seq>` |

- Sessions filter by `agent_id`, `host_session_id`, `from` and `to` (start time). Runs filter by `turn_id`, events by `turn_id` and `run_id`.
- `limit` defaults to 50, at most 200. The next-page field is absent when the page was not full.
- Runs are computed from the journal on each call. Events without a `turn_id` or `run_id` appear only under `/events`.
- Forgotten content reads `[REDACTED]`. Another user's session is `404`.

A client finds the hub session behind its own session id with both `agent_id` and `host_session_id`:

```
GET /v1/sessions?agent_id=my-agent&host_session_id=6f1c...
Authorization: Bearer <token>
```

```json
{
  "sessions": [
    {
      "id": "0190f3a2-1000-7c4e-9b21-000000000001",
      "agent_id": "my-agent",
      "host_session_id": "6f1c0d2e-5a4b-4c3d-8e9f-001122334455",
      "source": "startup",
      "status": "active",
      "last_seq": 8,
      "started_at": "2026-11-03T10:00:00Z"
    }
  ]
}
```

- Tenant/user from the credential; the body does not accept `tenant_id`.
- Session not found → `200` with `sessions: []` (the client fails closed and does
  not create a new session while resuming).

---

### 5.2 `GET /v1/export` — export the caller's memory

One document with everything the credential owns: facts, the active profile, and
every session with its events.

```
GET /v1/export?format=json
Authorization: Bearer <token>
```

- Scope is the authenticated principal, never the query string: a token for user
  A gets user A's rows and nothing else, even if it names another user. There is
  no tenant-wide export.
- `format` is `json` (default), `ndjson`, or `markdown`; anything else is `400
  invalid_request`.
- Response is `Cache-Control: no-store` with an attachment filename
  `onemem-export-<UTC timestamp>.<ext>`.
- Requires `memory.read`; a token without it is `403 insufficient_scope`.

```json
{
  "tenant_id": "0190f3a2-0000-7c4e-9b21-000000000001",
  "user_id": "0190f3a2-1000-7c4e-9b21-000000000002",
  "generated_at": "2026-11-04T10:00:00Z",
  "facts": [
    {"id": "…", "content": "we deploy on Fridays", "kind": "fact", "confidence": 0.8}
  ],
  "sessions": [
    {
      "id": "0190f3a2-2000-7c4e-9b21-000000000003",
      "agent_id": "my-agent",
      "host_session_id": "6f1c…",
      "status": "active",
      "started_at": "2026-11-03T10:00:00Z",
      "events": [{"schema_version": 1, "kind": "turn", "role": "user", "…": "…"}]
    }
  ],
  "profile": {"id": "…", "version": 3, "rendered": "…", "token_count": 812}
}
```

`ndjson` writes one record per line: a `bundle` line, then `fact`, `profile`,
`session`, and `event` lines, each with a `type` field. `markdown` is the same
data as a readable document. `profile` is omitted when the user has none.

---

## 6. Health

### `GET /healthz`

Liveness; does not check dependencies.

```json
{"status":"ok","version":"0.0.1","uptime_s":123}
```

### `GET /readyz`

Readiness; checks DB, schema version, auth config, cache driver.

```json
{
  "status": "ready",
  "checks": {
    "db": "ok",
    "schema": "ok",
    "auth": "ok",
    "cache": "degraded"
  }
}
```

- `200` ready; `503` if DB/schema/auth fail.
- `cache=degraded` still ready (Redis optional).

---

## 7. Versioning and compatibility

- `/v1` is fixed for P0; adding optional fields is non-breaking.
- Removing/changing field meaning, adding a kind, changing an error code → `/v2` or event schema v2.
- Clients must ignore unknown fields; the server rejects unknown fields in the envelope (schema `additionalProperties:false`).
- Deprecation: announce ≥ 2 minor versions; no hidden feature flag toggles.

---

## 8. Not in P0

- Admin HTTP (tenant/user/token CRUD) — use the CLI.
- SCIM/OIDC discovery/token introspection/refresh.
- `/v1/profile` CRUD — P1.
- Import (the inverse of `GET /v1/export`).
- Semantic search over skill/procedure body — P3.
- Streaming recall.
- An admin HTTP surface beyond SCIM.

---

## 9. Error examples

**Seq conflict:**

```json
{
  "error": {
    "code": "seq_conflict",
    "message": "session 0190... already has seq 5 with another event_id",
    "details": [{"session_id": "0190...", "seq": 5}],
    "request_id": "req_01J..."
  }
}
```

**Tenant mismatch:**

```json
{
  "error": {
    "code": "tenant_mismatch",
    "message": "event tenant_id does not match credential",
    "request_id": "req_01J..."
  }
}
```

---

## 10. SCIM 2.0 — Users (federated only)

Enabled only in `federated` mode with `ONEMEM_SCIM_TOKEN` set; the bearer is bound
to `ONEMEM_SCIM_TENANT` and `ONEMEM_SCIM_ISSUER`, so it never acts as a general API
credential and cannot reach another tenant's users. `Content-Type` is
`application/scim+json`.

| Method | Path | Meaning |
|---|---|---|
| `GET` | `/scim/v2/ServiceProviderConfig` | Feature advertisement |
| `GET` | `/scim/v2/Users` | List users of the bound tenant |
| `POST` | `/scim/v2/Users` | Create a user (`externalId`, `userName`) |
| `GET` | `/scim/v2/Users/{id}` | Read one user |
| `PUT` | `/scim/v2/Users/{id}` | Replace `userName` / `active` |
| `PATCH` | `/scim/v2/Users/{id}` | `replace`/`add` on `active`, `userName` |
| `DELETE` | `/scim/v2/Users/{id}` | Soft delete: sets `disabled_at`, keeps the row |

- `externalId` is immutable after creation: a `PUT`/`PATCH` that changes it is
  `400` with `externalId is immutable`.
- `active: false` and `DELETE` both set `disabled_at`; a later JIT login for the
  same identity never clears it.
- Unknown `id` is `404`; a duplicate `externalId` is `409`.
- Tenants, API tokens and policies have no SCIM surface.

---

## 11. Related

- [openapi.yaml](openapi.yaml) — machine-readable version of this surface; a
  contract test keeps it in sync with the served routes.
- [event-envelope.md](event-envelope.md) — per-kind shape.
- [identity-modes.md](identity-modes.md) — JWT/API key/JIT/SCIM.
- [context-pipeline.md](context-pipeline.md) — recall/compact behavior.
- [security.md](security.md) — threat model.
- [testing.md](testing.md) — contract tests.
