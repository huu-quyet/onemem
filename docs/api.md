# HTTP API

This page explains how to use the OneMem HTTP API: how to authenticate, what
the main calls do, and what the errors mean. The exact request and response
shapes, including every field, are in the machine-readable contract,
[`api/openapi.yaml`](../api/openapi.yaml). The event format is described in
[`api/event-v1.schema.json`](../api/event-v1.schema.json).

**Base path:** `/v1`. **Format:** JSON (`Content-Type: application/json`).
**Transport:** HTTPS in production. Embedded mode listens on loopback.

The memory calls are:

| Call | Purpose |
|---|---|
| `POST /v1/memories` | Store conversation messages. The simplest way to write memory. |
| `POST /v1/events` | Store structured events, such as tool calls and decisions. |
| `POST /v1/recall` | Find relevant memory and get it packed for a prompt. |
| `POST /v1/forget` | Erase memory that matches a selector. |
| `POST /v1/compact` | Summarize a long session. |

Read [client-contract.md](client-contract.md) first if you are connecting an
agent or framework. It explains which call to use and how to handle failures.

## 1. Common conventions

### 1.1 Authentication

The credential depends on the identity mode. See [identity-modes.md](identity-modes.md).

| Mode | Credential | Tenant and user come from |
|---|---|---|
| `embedded` | None. Loopback only. | The server configuration |
| `federated` | `Authorization: Bearer <JWT>` | The token's issuer, tenant and subject claims |
| `hub_managed` | `Authorization: Bearer om_...` | The API token |

The tenant and user always come from the credential. A `tenant_id` or `user_id`
in a request body is checked against the credential and refused if it differs
(`403 tenant_mismatch`). The `X-Tenant-Id` header is never trusted.

`X-OneMem-User` and `X-OneMem-Groups` act for another user. They work only with a
service token that has the `memory.delegate` scope. See [identity-modes.md](identity-modes.md#431-service-principals-acting-for-users).

### 1.2 Headers

| Header | Required | Meaning |
|---|---|---|
| `Authorization` | Depends on the mode | Bearer token |
| `Content-Type` | Yes, for JSON bodies | `application/json` |
| `X-OneMem-User` | No | The external reference of the user a service acts for |
| `X-OneMem-Groups` | No | Groups of that user, separated by spaces, up to 32 |
| `X-OneMem-Agent` | No | On `/mcp` only: the agent label for writes. Default `mcp-client`. |
| `X-OneMem-Replay` | No | `true` re-sends recorded history. See section 2. |
| `X-Request-Id` | No | Echoed back. The server makes one if you do not send it. |
| `Idempotency-Key` | No | Makes `forget` and `compact` safe to retry. See section 4. |

### 1.3 Errors

Every error has the same envelope:

```json
{
  "error": {
    "code": "insufficient_scope",
    "message": "missing scope memory.forget",
    "request_id": "req_01J..."
  }
}
```

Validation errors for events also carry `details` with the index of the event
and the field at fault.

Branch on `error.code`, not on the message text. The codes most clients need:

| HTTP | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request` | The body or a parameter is malformed |
| 401 | `unauthenticated` | The credential is missing or not valid |
| 401 | `token_expired` | The token has expired |
| 403 | `insufficient_scope` | The token lacks the scope the call needs |
| 403 | `tenant_mismatch` | The body names another tenant or user than the credential |
| 403 | `forbidden_host`, `forbidden_origin` | Embedded mode received a request from a non-loopback host or origin |
| 403 | `tenant_disabled`, `user_disabled` | The tenant or user is disabled |
| 403 | `jit_denied` | The tenant claim is not allowed to be created automatically |
| 404 | `not_found` | The session, fact, recall or job does not exist for this user |
| 404 | `profile_not_found` | No profile is stored yet. Create one with `PUT /v1/profile`. |
| 404 | `group_not_found` | The caller is not a member of the group it named |
| 409 | `seq_conflict` | The sequence number of a session is already used by another event |
| 409 | `event_id_conflict` | The `event_id` was already stored with other content. Nothing in the batch is written. |
| 409 | `session_mismatch` | The session id belongs to another host session or user |
| 409 | `forgotten_source` | The write cites an event that has been forgotten |
| 409 | `idempotency_conflict` | The same `Idempotency-Key` was sent with a different body |
| 409 | `compaction_disabled` | The policy turns summaries off |
| 413 | `payload_too_large` | The body or the rendered profile is larger than the limit |
| 422 | `unprocessable_event` | An event is valid JSON but breaks a rule. See section 2. |
| 429 | `rate_limited` | Too many requests. `Retry-After` says when to retry. |
| 503 | `unavailable` | The database could not be reached to check the credential. `Retry-After` is set. |
| 500 | `internal` | An internal error. The message contains no details. |

The server never returns stack traces, SQL or another tenant's content.

### 1.4 Rate limits

Every `/v1` request passes two limits.

| Limit | Key | Default |
|---|---|---|
| Before authentication | Client IP address | 50 requests per second, burst 100 |
| After authentication | Tenant and user | 20 requests per second, burst 40 |

The per-user limit counts the user, not the token, so a second token does not
add budget. A tenant policy can change the per-user values. The server settings
are in [configuration.md](configuration.md#25-limits-rate-limits-and-caches). A
rejected request gets `429 rate_limited` and a `Retry-After` header of at least
one second.

### 1.5 Limits

| Limit | Value |
|---|---|
| `content` of one event | 256 KiB of UTF-8 |
| Event envelope, excluding `content` | 8 KiB |
| `extra` object of one event | 8 KiB, at most 32 keys, keys start with `host.` or `x-` |
| Tool input in one event | 32 KiB inline. Larger input goes in `tool.input_ref`. |
| `POST /v1/events` batch | 100 events or 8 MiB per request |
| `POST /v1/memories` messages | 1 to 99 messages per request |
| `budget_tokens` in recall | 1,024 to 28,000 |
| `target_tokens` in compact | 1,024 to 28,000 |
| Request body | 8 MiB by default (`ONEMEM_MAX_BODY_BYTES`) |
| Idempotency key | 255 bytes |
| Idempotency record | Kept 24 hours |

---

## 2. `POST /v1/events`: store events

Writes a batch of events to the journal. The batch is **atomic**: if one event
is invalid, none of the batch is stored. An event whose `event_id` already
exists is not an error. It is reported as a duplicate.

### 2.1 Event envelope

Every event has these fields. The full definition, including the optional
fields, is in [`api/event-v1.schema.json`](../api/event-v1.schema.json).

| Field | Meaning |
|---|---|
| `schema_version` | Must be `1` |
| `event_id` | A UUID you choose. Resending the same id is safe. |
| `tenant_id`, `user_id` | Optional. If sent, they must match the credential. |
| `agent_id` | A label for the calling agent, matching `^[a-z][a-z0-9-]{1,31}$`, such as `my-agent` |
| `session_id` | The session UUID. The SDKs derive it from your own session name. |
| `seq` | Position in the session. Used for ordering and conflict checks. |
| `ts` | RFC 3339 time. It may differ from the server time by at most 24 hours, unless the request is a replay. |
| `kind` | One of the eight kinds below |
| `provenance.adapter` | Required. A label such as `my-agent/sdk`. |

### 2.2 Event kinds

| Kind | Required fields | Notes |
|---|---|---|
| `session_start` | `session.source` (`startup`, `resume`, `clear`, `compact` or `fork`) | `fork` also needs `session.parent_session_id` |
| `session_end` | `session.reason` | |
| `turn` | `role` (`user`, `assistant`, `system` or `tool`) and `content` or `content_ref` | The usual kind for a message |
| `tool_call` | `tool.call_id`, `tool.name` | |
| `tool_result` | `tool.call_id`, `tool.ok`, and `content` or `content_ref` | A failed result also needs `tool.error` |
| `compaction` | `compaction.phase` (`pre` or `post`), `actor`, `trigger` | `pre` needs `covered_from_seq`, `covered_to_seq` and `tokens_before`. `post` needs `summary` and `tokens_after`. |
| `note` | `content` | A fact the user or agent wants kept. Needs `memory.curate` over HTTP. |
| `decision` | `content` and `decision.status` (`proposed`, `accepted`, `rejected` or `superseded`) | Needs `memory.curate`. Its `confirmed_by` is filled in by the server. |

Content that is a credential, such as an API key or a password, is refused. Redact
such values in your client before you send them.

### 2.3 Request

```json
{
  "events": [
    {
      "schema_version": 1,
      "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c05",
      "agent_id": "my-agent",
      "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
      "seq": 5,
      "ts": "2026-11-03T10:31:05.220Z",
      "kind": "turn",
      "role": "user",
      "content": "We deploy on Fridays.",
      "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0"}
    }
  ]
}
```

### 2.4 Response `200`

```json
{
  "accepted": [{"event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c05", "seq": 5}],
  "duplicates": [],
  "received_at": "2026-11-03T10:31:05.900Z",
  "request_id": "req_01J..."
}
```

- `accepted` lists the events that were newly stored.
- `duplicates` lists events that already existed. Sending them again does not change the sequence.
- `rejected`, when present, lists the invalid items with their index, code and message.
- A batch with an invalid event returns an error and stores nothing.

### 2.5 Validation errors

A rejected batch returns `422` with `error.code` and `details.index` (the position
of the event) and `details.field` (the field at fault). The codes you will see
most often:

| `error.code` | Cause |
|---|---|
| `invalid_request` | A field is missing, has the wrong type or format, or the schema version or kind is unsupported |
| `tenant_mismatch` | `tenant_id` or `user_id` differs from the credential |
| `payload_too_large` | `content` is over 256 KiB, or another size limit is exceeded |
| `unprocessable_event` | Any other rule, such as a timestamp more than 24 hours away from server time, a credential in the content, or an unsupported content reference |
| `seq_conflict` | The sequence number is already used by a different event in the session |

### 2.6 Replay

To import recorded history, send the header `X-OneMem-Replay: true`. In replay
mode the 24-hour timestamp check is skipped, the sequence numbers you send are
kept, and each stored event is marked as replayed. All other rules still apply.
A sequence number that collides with an existing event still returns `seq_conflict`.

### 2.7 Curated kinds

`note` and `decision` need the `memory.curate` scope, so a batch containing them
is refused for a token without it. A decision's `confirmed_by` is set by the
server to the authenticated user. A value sent by the client is discarded.

---

## 2.1 `POST /v1/memories`: store messages

The simplest write path. Send conversation messages, and the server builds the
events, including the session start, the ids, the timestamps and the provenance.
It needs `memory.write`.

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

- Send either `messages` (1 to 99 items) or one `content` string, which is stored as one user turn. Unknown fields are refused.
- `agent_id` defaults to the agent of the token, then to `api-client`. `session_id` defaults to `default`. The same agent and session name always map to the same session.
- A message `id` makes its event id fixed. If a call is retried, nothing is stored twice. Without an `id`, each call stores new turns.
- `entities` (up to 32) names what a turn worked with. Send a `turn_id` so that a retry is not counted as a second turn.
- `metadata` is stored with each turn.
- Every message passes the same checks as `/v1/events`. A failure returns `422` with `details.index` set to the message index.

Response `200`:

```json
{"session_id": "0190...", "agent_id": "my-agent", "accepted": 3, "duplicates": 0, "rejected": 0,
 "received_at": "2026-12-17T10:00:00Z", "request_id": "..."}
```

`accepted` includes the session start on the first call.

---

## 3. `POST /v1/recall`: find relevant memory

Returns the memory most relevant to a query, and optionally the context packed
for a prompt. It needs `memory.read`.

### 3.1 Request

```json
{
  "query": "which deployment day is settled?",
  "scope": {"agent_id": "my-agent", "session_id": "thread-42", "scope_key": null},
  "budget_tokens": 8000,
  "kinds": ["fact", "profile", "decision"],
  "filters": {
    "min_confidence": 0.5,
    "valid_at": "2026-11-03T00:00:00Z",
    "tags": ["release"]
  },
  "top_k": 12,
  "include_context": true,
  "turn_id": "turn_02",
  "run_id": "run_7"
}
```

- `scope.tenant_id` and `scope.user_id` are not sent. The server takes them from the credential.
- `scope.session_id` takes the session UUID or your own session name. A name is mapped to the same session as in `POST /v1/memories`, from `scope.agent_id` or the agent of the token. The `session_id` filter of `GET /v1/recalls` accepts both too.
- `scope.scope_key` selects a project. It has the form `prj_` followed by 16 lowercase hex characters. Without it, project-scoped facts are not returned. A malformed key is `400`.
- `kinds` defaults to facts, profile and lessons, plus accepted decisions. `procedure` and `skill` must be asked for. To get proposed decisions as well, name `decision` and check `status` on each item. `habit` returns one summary per kind of entity the user works with. An unknown kind is `400`.
- `budget_tokens` is capped by the tenant policy. A request can ask for less, never more.
- `filters.valid_at` returns the facts that were in force at that instant. Without it, only currently valid facts are returned.
- `filters.tags` keeps only facts that carry every listed tag.
- `turn_id` and `run_id` are your own identifiers. They are kept in the trace of the recall and do not change the answer.
- With `include_context: true`, the response includes the packed text in `context.rendered`. Set it to `false` to get only the items.

### 3.2 Response `200`

```json
{
  "items": [
    {
      "id": "0190...",
      "kind": "fact",
      "content": "Deploys happen on Fridays.",
      "score": 0.91,
      "confidence": 0.95,
      "valid_from": "2026-11-03T22:00:00Z",
      "valid_to": null,
      "provenance": {"event_ids": ["0190..."]},
      "tokens": 12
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

- Each item has a `kind`. `event` items are stored turns or notes that matched the query. `fact` items are facts extracted from them. `decision` items carry a `status` (`accepted`, `proposed` or `superseded`) and their `event_id`.
- Facts, stored turns, decisions and lessons are ranked separately and then merged with equal weight, so extracted facts do not push out the turns they came from. Turns of the session in `scope.session_id` come after every other item, and fill only the places in `top_k` that are left.
- When a stored note or turn says exactly what a fact written from it says, only the fact is returned. Its `provenance.event_ids` names the note or turn.
- A decision that the server extracted from a conversation, and that nobody recorded as a decision, is a fact of kind `event`. Ask for `event` to select it. Asking for `decision` returns only decisions that were recorded as such.
- `items[].provenance.event_ids` names the events the item came from.
- `valid_from` is the time a memory became true. For an `event` item it is the time the turn was said.
- `context.rendered` holds each memory as `<memory kind="…" id="…" provenance="…" date="YYYY-MM-DD">`. The date is the day of `valid_from` in the time zone of the server (`ONEMEM_TIMEZONE`). When two memories disagree, tell your model that the newer date wins.
- `context.rendered` includes stored turns of other sessions, at most 1,200 characters of each. Turns of the session named in `scope.session_id` are left out, because your own history already has them. Send `scope.session_id` to avoid repeating them.
- `cache` reports whether the answer came from a cache. `c3` and `c6` are the names of two recall caches. They are reported as `hit` or `miss`, and `c6` is omitted when that cache is off for the tenant.
- `cache.hint` marks the part of `context.rendered` that stays the same from one call to the next, so a model provider can cache it. It is present only when `include_context` is `true` and at least one stable block exists. The prefix is the first 16 hex characters of a SHA-256 over those blocks. Put that prefix first in your prompt. [client-contract.md](client-contract.md#7-prompt-caching) explains how.
- `degraded` lists what could not be used, without failing the request:

| Code | Meaning |
|---|---|
| `no_embedding` | No embedding model is configured. Recall used words and the journal only. |
| `embed_timeout` | The query embedding took longer than `ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS` (default 50 ms). |
| `embedding_dim_mismatch` | The model's vector width differs from the stored width. See [local-dev-models.md](local-dev-models.md). |
| `rerank_disabled` | The rerank step failed or timed out, so the fused order was kept |
| `graph_unavailable` | The graph source failed. The other sources answered. |
| `vector_unavailable` | Qdrant or Milvus is configured and did not answer in time. Facts were found by their words and links only. |
| `rewrite_unavailable` | The query rewrite model failed. The original query was used. |

- With no matching item the response is `200` with `items: []`. That is not an error.
- The response never includes embeddings or internal scores.

### 3.3 How recall searches

- Words must all match by default. If nothing matches and the query has several words, the search is retried with any word matching.
- Sources are full-text search over facts, decisions, lessons and turns, and, when an embedding model is configured, vector search over facts and decisions. Results are merged, checked for validity and de-duplicated.
- Tenant and user filters are applied before the search, never after.
- A repeated identical question can return a cached answer. The cache key includes the tenant, the user, the project and the policy version. A cache hit is never shared between users. When the question names a time, or query rewriting is on, the key also includes the current day.
- Query rewriting, when enabled, runs only on a cache miss and never delays a hit.

---

## 4. `POST /v1/forget`: erase memory

Erases memory that matches a selector and returns a receipt. It needs the
`memory.forget` scope. The call is safe to retry when you send an `Idempotency-Key`.

### 4.1 Request

```json
{
  "selector": {
    "event_ids": ["0190..."]
  },
  "reason": "user_request",
  "dry_run": false
}
```

Exactly one selector is allowed: `event_ids`, `fact_ids`, `session_id`, `query`
or `before`.

| Selector | Effect |
|---|---|
| `event_ids` | Erases the listed events, and everything derived from them |
| `fact_ids` | Closes the listed facts, and erases the events they came from. Other facts from the same event are erased too. |
| `session_id` | Erases the events of one session. It accepts the session UUID or the session name your client used. A name shared by several agents needs a credential bound to one agent. |
| `query` | Finds facts and turns that match every word of the query, then erases them. **`dry_run` defaults to `true`** for this selector, so a preview is the default. |
| `before` | Closes facts created before an RFC 3339 instant. It does not erase events. |

The Go, Python and TypeScript SDKs also send `dry_run: true` by default, unless
you pass `false`. Use a dry run first and check the counts.

What "erase" means:

- Erased events are redacted. Their text is no longer returned, and recall cannot find it.
- What was written from an erased event is erased too: facts, pending candidates, summaries of its session, episodes, lessons, decisions, habits, recall traces, and the profile versions, skills and procedures of the user that cite it. A profile that cited an erased event must be written again.
- Skills and procedures that belong to a group, an agent or the tenant are kept, because other people use them. Someone with `memory.share` can deprecate them. A skill or procedure that repeats an event without citing it in `source_event_ids` is not found either.
- The export files and database backups you made earlier are not changed.
- The audit log keeps a record of who asked and which selector was used. It does not keep the content.
- Legal-hold facts are never erased by `before` or by the retention purge.

### 4.2 Response `200`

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

- `tombstones` counts events redacted. `facts_closed` counts facts closed. `candidates` counts pending candidates removed.
- `dry_run` shows which mode the server used.
- `cache_purged: false` with `purge_pending: true` means the stale entries can no longer be reached, and the physical purge will run later. You do not need to retry.

### 4.3 Errors

| Status | Code | Cause |
|---|---|---|
| 400 | `invalid_request` | No selector, more than one selector, or a `before` value that is not a timestamp |
| 403 | `insufficient_scope` | The token lacks `memory.forget` |
| 404 | `not_found` | `session_id` names no session of this user. Other selectors that match nothing return `200` with zero counts. |

### 4.4 Idempotency

`Idempotency-Key` (up to 255 bytes) is honored by `POST /v1/forget` and
`POST /v1/compact`. The key is scoped to the user and the endpoint, and it is
kept for 24 hours.

- The same key with the same body returns the stored response. It carries the header `Idempotency-Replayed: true`.
- The same key with a different body returns `409 idempotency_conflict`.
- Only successful responses are stored. A failed call can be retried with the same key.
- Two identical first requests sent at the same moment may both run. Both operations are safe to repeat.

---

## 4.1 Profile: a durable summary of the user

A profile holds facts that an agent should always know about the user, such as
a preferred language or standing instructions. Reads and writes apply to the
caller's user. `agent_id` selects an agent-specific profile. If an agent has no
profile of its own, it gets the one written without an `agent_id`.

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

- `404 profile_not_found` means no profile exists yet. Create one with `PUT`.
- A token cannot read another agent's profile.

### `PUT /v1/profile`

```json
{
  "agent_id": "my-agent",
  "content": {"role": "reviewer", "stack": ["go"]},
  "rendered": "",
  "source_event_ids": ["0190..."]
}
```

- `content` must be a JSON object. It is stored as one version.
- If `rendered` is empty, the server writes the content as sorted `- key: value` lines. The same content always gives the same text.
- Each write creates a new version and makes it the active one. Older versions are kept.
- `source_event_ids` records which events the profile was built from. `version` and `updated_at` let a client notice a stale copy.
- A body that names another tenant or user is refused with `403 tenant_mismatch`.
- A rendered profile over the budget is refused with `413 payload_too_large`.

| Status | Code | Cause |
|---|---|---|
| 400 | `invalid_request` | `content` is not a JSON object, or `agent_id` is too long |
| 403 | `insufficient_scope` | The write needs `memory.write` |
| 403 | `tenant_mismatch` | The body names another tenant or user |
| 404 | `profile_not_found` | Nothing is stored for this scope yet |
| 409 | `forgotten_source` | A cited event has been erased |
| 413 | `payload_too_large` | The rendered profile is over the budget |

---

## 5. `POST /v1/compact`: summarize a session

Creates a new summary of a session. It does not delete any event.

### 5.1 Request

```json
{
  "session_id": "0190...",
  "target_tokens": 1200,
  "mode": "summary"
}
```

- `mode` is `summary` (the default) or `truncate`. A `summary` adds a summary generation. A `truncate` adds a generation that covers the oldest events until the session fits `target_tokens`. Neither removes events.
- If the tenant policy sets `compaction.mode` to `off`, a `summary` returns `409 compaction_disabled`.
- If the policy sets `compaction.mode` to `hub` and a summary model is configured, the request returns `202` and the summary is produced in the background. Poll the job (section 5.0.1). Otherwise the summary is produced at once and the response is `200`.
- A session that does not exist returns `404`.
- When 256 compactions are already waiting or running, the response is `429 rate_limited`.

### 5.2 Response `200`

```json
{
  "summary": "Session focused on settling the deployment policy...",
  "generation": 2,
  "tokens": 1180,
  "strategy": "hub",
  "degraded": [],
  "event_range": {"from_seq": 0, "to_seq": 87},
  "cache_epoch_cold": 8,
  "request_id": "req_01J..."
}
```

- `generation` goes up with each summary. Older summaries can still be read.
- `strategy` is `hub` for a summary and `truncate` for a truncation.
- `model` and `prompt_version` say which summarizer produced the generation. When no model ran, `model` is `heuristic`.
- `degraded` explains why a model summary fell back to the heuristic: `summary_timeout`, `model_unavailable`, `model_budget_exhausted`, `summary_budget_unavailable` or `no_summary_model`. The request still succeeds.

### 5.0.1 `GET /v1/compact/jobs/{id}`

Poll this route after a `202` until `status` is `done` or `failed`. Only the user
who started the job can read it. The jobs live in the server process, so a
restart drops them. Compaction is safe to request again.

```json
{
  "job_id": "cmp_req_01J...",
  "session_id": "0190...",
  "status": "done",
  "created_at": "2026-11-11T07:20:00Z",
  "generation": 2,
  "tokens": 1180,
  "strategy": "hub",
  "model": "example-model",
  "prompt_version": "summary-v1",
  "degraded": [],
  "request_id": "req_01J..."
}
```

`status` is `running`, `done` or `failed`. A failed job includes `error`. The route needs `memory.read`.

---

## 5.1 Timeline: sessions, runs and events

| Route | Returns | Next page |
|---|---|---|
| `GET /v1/sessions` | The caller's sessions, newest first | `cursor` |
| `GET /v1/sessions/{id}/runs` | The session's events grouped by `turn_id` and `run_id`, with counts | `after_seq` |
| `GET /v1/sessions/{id}/events` | The events in sequence order | `after_seq` |

- Sessions can be filtered by `agent_id`, `host_session_id`, `from` and `to`.
- `limit` defaults to 50 and is at most 200. A next-page value is present only when the page is full.
- A forgotten event shows as `[REDACTED]`.
- Another user's session returns `404`.

To find the OneMem session that belongs to your own session id:

```text
GET /v1/sessions?agent_id=my-agent&host_session_id=6f1c...
Authorization: Bearer <token>
```

If no session matches, the answer is `200` with `sessions: []`.

### 5.1.1 `GET /v1/habits`

Counts how often the user worked with each entity, most used first within each kind.
It needs `memory.read`.

- Filters: `kind`, `type`, `agent_id`, `scope_key`, `since` (RFC 3339) and `min_count`. `limit` applies per kind: 50 by default, at most 200.
- There is no default time window. Pass `since` to look at recent work.

```json
{"habits": [{"kind": "collaborator", "type": "user", "id": "42", "name": "Sam",
             "aliases": ["Sam K."], "count": 7, "last_seen": "2026-12-22T09:30:00Z"}],
 "request_id": "..."}
```

### 5.1.2 `POST /v1/explore`

Follows the connections between facts. Use it when an answer needs several of them,
such as the city of the team whose lead owns a project. It needs `memory.read` and
calls no model.

```json
{"about": "Atlas", "depth": 3}
```

```json
{"facts": [
  {"id": "0190...", "kind": "fact", "content": "Atlas is owned by Lan.", "subject": "Atlas",
   "relation": "is owned by", "object": "Lan", "step": 1, "via": "Atlas", "confidence": 0.9,
   "valid_from": "2026-12-01T08:00:00Z", "event_ids": ["0190..."]},
  {"id": "0190...", "kind": "fact", "content": "Lan works in Platform.", "step": 2, "via": "Lan", "...": "..."}],
 "request_id": "..."}
```

- `about` names people, projects or things. A question works too: the search starts at the names in it. A name counts when all of its words are there. If there is no such name, one shared word is enough. At most 500 characters.
- `depth` is how many facts away to look: 1 to 3, 2 by default. `limit` is 20 by default and at most 50. The nearest facts come first. When there are more than `limit`, facts farther away keep part of the room, so a name with many facts of its own does not hide what they lead to.
- `step` is the distance, `via` the name that led to the fact, and `replaces` the statement that was true before it.
- `min_confidence`, `valid_at` and `scope_key` work as in recall. A fact that they hide, or that was replaced or forgotten, does not connect others either.
- Only facts with a subject and an object connect names. Extraction from conversation stores both. The answer shows links between facts, not between decisions or lessons.
- At most 50 facts are followed at each step. For a name that hundreds of facts share, the most certain and newest are used.
- The whole search has 3 seconds. A question that takes longer returns `400 invalid_request`: name fewer things.

### 5.1.3 `GET /v1/memories` and `GET /v1/overview`

`GET /v1/memories` pages through what is stored, newest first. It does not rank: use
recall to find what matters for a question. Both need `memory.read`.

| Parameter | Meaning |
|---|---|
| `kind` | `fact` (default), `decision`, `lesson` or `candidate` |
| `status` | `current` or `past` for facts; the stored status for decisions and candidates; every status by default |
| `q` | text that the statement contains |
| `session_id`, `turn_id` | only what was written from the events of this session, or of this turn of it |
| `ids` | at most 200 ids separated by commas |
| `limit`, `cursor` | 50 rows by default, 200 at most; `cursor` is the `next_cursor` of the page before |

```json
{"memories": [{"id": "0190...", "kind": "fact", "status": "current", "content": "Atlas is owned by Lan.",
  "confidence": 0.9, "event_ids": ["0190..."], "created_at": "2026-12-01T08:00:00Z"}],
 "next_cursor": "...", "request_id": "..."}
```

`GET /v1/overview` counts the facts in force, the candidates that wait, accepted decisions,
lessons and recalls, and lists the agents with their sessions, events and last activity.

### 5.1.4 `GET /v1/recalls` and `POST /v1/feedback`

Every recall leaves a trace: which items were returned, from which sources, the
cache layer, the policy version and the latency. The question and the content
are not stored in the trace. `POST /v1/recall` returns the `trace_id`.

- `GET /v1/recalls` lists your traces, newest first. Filters: `session_id`, `agent_id`, `turn_id` and `run_id`. Pass `next_before` as `before` for the next page. `GET /v1/recalls/{id}` reads one. Both need `memory.read`.
- `POST /v1/feedback` takes a `trace_id`, a `verdict` (`useful`, `irrelevant`, `wrong` or `outdated`) and optional `item_ids`. Without `item_ids`, the verdict applies to the whole answer. It needs `memory.write`. A second verdict for the same item replaces the first. Feedback does not change ranking by itself.
- Traces are written after the response is sent. Under heavy load some may be dropped, and this never affects a recall.
- Traces are kept for `ONEMEM_RECALL_TRACE_RETENTION`, which defaults to 30 days. Forgetting an event or session also removes the traces that name it.

```json
{"trace_id": "0190...", "item_ids": ["0190..."], "verdict": "outdated"}
```

### 5.2 `GET /v1/export`: export your memory

Returns everything the credential owns: facts, the active profile, and every
session with its events. It needs `memory.read`.

```text
GET /v1/export?format=json
Authorization: Bearer <token>
```

- The scope is the authenticated user. A token for one user never returns another user's rows, even if the query names one. There is no tenant-wide export over HTTP.
- `format` is `json` (the default), `ndjson` or `markdown`. Any other value is `400`.
- The response is not cached and has a download file name with the export time.

`ndjson` writes one record per line, each with a `type` field: a `bundle` line,
then `fact`, `profile`, `session` and `event` lines. `profile` is omitted when the
user has none.

### 5.3 `POST /mcp`: the same memory as MCP tools

This is the Model Context Protocol endpoint over Streamable HTTP. It accepts the
same credentials as `/v1`, including `X-OneMem-User` and `X-OneMem-Groups`. The
credential decides whose memory the tools reach. `onemem mcp` offers the same
tools over standard input and output. [sdk.md](sdk.md) and
[operations.md](operations.md) cover the server side.

| Tool | Does | Scope |
|---|---|---|
| `recall` | Searches memory. A decision comes with its `event_id`. | `memory.read` |
| `retain` | Stores conversation messages | `memory.write` |
| `note` | Stores one lasting fact, or a lesson with `mistake` and `guard` | `memory.write` and `memory.curate` |
| `decide` | Proposes a decision. It is accepted only when the user confirms. | `memory.write` and `memory.curate` |
| `forget` | Previews what would be erased. It erases only after the user confirms. | `memory.forget` |
| `explore` | Follows connections from a name through several facts | `memory.read` |
| `feedback` | Says whether a recall helped | `memory.write` |

- There is no MCP session. Each request stands alone. A write joins the session named by its `session_id` argument, or a session for the current day when you give none.
- `recall` takes the same `session_id`, and optional `turn_id` and `run_id`. They work as `scope.session_id`, `turn_id` and `run_id` of `POST /v1/recall`. Without `session_id`, the recall names no session.
- Confirmation is requested from the host as an input request. If the host cannot ask the user, a decision is stored as proposed and a forget stays a preview, and the answer says so.
- Promotion, deprecation and review of candidates are not offered through MCP.

---

## 6. Health

### `GET /healthz`

Liveness only. It does not check other services.

```json
{"status": "ok", "version": "0.0.1", "uptime_s": 123}
```

### `GET /readyz`

Readiness. It checks the database, the schema version, the authentication
configuration and the cache.

```json
{
  "status": "ready",
  "checks": {"db": "ok", "schema": "ok", "auth": "ok", "cache": "ok"}
}
```

- `200` with `"status": "ready"` when ready. `503` with `"status": "unavailable"` when the database cannot be reached or the schema cannot be read or is stale.
- A schema that is behind the binary reports `schema: stale` until you run `onemem migrate`.
- `cache` can be `degraded` without making the server unready. Cached keys keep working.
- In federated mode, `auth` reports `degraded` while the key set cannot be refreshed. Alert on `checks.auth` not being `ok`.

---

## 7. Versioning and compatibility

- The `/v1` path is stable. Adding optional fields is not a breaking change.
- Removing a field, changing what it means, adding an event kind or changing an error code is a breaking change, and it starts a new major version.
- Clients must ignore response fields they do not know. The server refuses unknown fields in an event envelope.

---

## 8. Skills, procedures and episodes

The registry endpoints hold reusable instructions and records of how they were used:

- `/v1/skills` and `/v1/procedures` store versions of a skill or procedure, owned by a user, an agent, a group or the tenant. A new version starts as a draft or shadow version. Making it active needs `memory.curate` and an explicit confirmation. A procedure also needs successful runs, and a shared one needs them from three different users. The policy settings `registry.promote_min_runs`, `registry.promote_min_rate` and `registry.promote_min_users` change these limits.
- `/v1/procedure_runs` records a run of a procedure, and its outcome.
- `/v1/episodes` lists task windows built from the journal. Each one names the events it came from.

The exact requests, responses and filters are in [`api/openapi.yaml`](../api/openapi.yaml).

---

## 9. Error examples

Sequence conflict:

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

Tenant mismatch:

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

## 10. SCIM 2.0: users (federated only)

Enabled only in federated mode with `ONEMEM_SCIM_TOKEN` set. The bearer is bound
to `ONEMEM_SCIM_TENANT` and `ONEMEM_SCIM_ISSUER`. Its content type is
`application/scim+json`. Setup is in [identity-modes.md](identity-modes.md#4-set-up-each-mode).

| Method | Path | Meaning |
|---|---|---|
| `GET` | `/scim/v2/ServiceProviderConfig` | Describes what the server supports |
| `GET` | `/scim/v2/Users` | Lists users of the bound tenant. `filter` supports `userName eq "..."` and `externalId eq "..."`. Other filters return `400 invalidFilter`. Paging uses `startIndex` and `count` (at most 200). |
| `POST` | `/scim/v2/Users` | Creates a user (`externalId`, `userName`) |
| `GET` | `/scim/v2/Users/{id}` | Reads one user |
| `PUT` | `/scim/v2/Users/{id}` | Replaces `userName` and `active` |
| `PATCH` | `/scim/v2/Users/{id}` | Changes `active` and `userName` with `replace` or `add` |
| `DELETE` | `/scim/v2/Users/{id}` | Disables the user. The record is kept. |

- `externalId` cannot change after creation. A change is refused with `400`.
- `active: false` and `DELETE` both disable the user. A later sign-in does not re-enable it.
- Creating a person who has already signed in returns that same user, so disabling it also stops the sign-in.
- `PUT` keeps `active` when it is omitted. `PATCH` accepts operations without a `path`, and boolean values given as strings.
- An unknown `id` returns `404`. An `externalId` that belongs to another user returns `409`.
- Tenants, API tokens and policies cannot be managed through SCIM.

---

## 11. Related

- [`api/openapi.yaml`](../api/openapi.yaml): the complete machine-readable contract, kept in step with the served routes.
- [`api/event-v1.schema.json`](../api/event-v1.schema.json): the event format.
- [`api/fixtures`](../api/fixtures): example events for each kind.
- [client-contract.md](client-contract.md): which call to use and how to handle failures.
- [identity-modes.md](identity-modes.md): credentials, scopes and identity providers.
- [sdk.md](sdk.md): the Go, Python and TypeScript clients.
