# Event Envelope v1 — the single input contract

Status: **frozen for P0** · Date: 2026-11-03 · Canonical source: this document + `docs/schemas/event-v1.schema.json`

Every client (any agent, framework or harness) goes through a single contract: one JSON `Event`, or plain messages through `POST /v1/memories`, which the hub turns into Events. A client only reports what happened; all memory inference (extract, consolidate, retrieve) sits behind this contract.

## 1. Invariant principles

1. **One envelope for four hosts.** No per-host endpoint, no per-host table.
2. **Append-only.** A written event is immutable. Edit = write a new event with `caused_by` pointing at the old event; delete = tombstone + index rebuild.
3. **Identity comes from the token, not the body.** `tenant_id`/`user_id` in the envelope must match the credential scope; a mismatch ⇒ reject.
4. **Two clocks.** `ts` is host time (with offset, normalized to UTC on write); `received_at` is assigned by the hub. Read order follows `seq`, not `ts`.
5. **Large content goes out of line.** Envelope ≤ 8 KiB (excluding `content`); `content` ≤ 256 KiB UTF-8; anything larger must use `content_ref` + preview.
6. **No secrets in the journal.** The adapter redacts before sending; the hub redacts a second time and tags PII.
7. **Projections are rebuildable.** Fact, episode, profile, embedding, FTS are all rebuildable from events + the source store.
8. **v1 freezes at the first deployment.** After that, adding a field/kind breaks v1 ⇒ `schema_version: 2`. Per-host extensions live in `extra`.

## 2. General structure

| Field | Type | Required | Constraint | Notes |
|---|---|---|---|---|
| `schema_version` | integer | ✓ | `= 1` | Only bumped on a breaking change |
| `event_id` | UUID string | ✓ | unique within tenant | Immutable, used for idempotency |
| `tenant_id` | UUID string | ✓ | matches token | |
| `user_id` | UUID string | ✓ | matches token | |
| `agent_id` | string | ✓ | `^[a-z][a-z0-9-]{1,31}$` | `my-agent`, `support-bot`, `python-sdk` (any id; registered on first use) |
| `session_id` | UUID string | ✓ | hub session | Not the host's raw id |
| `branch_id` | UUID string | – | defaults to `00000000-0000-0000-0000-000000000000` | **Reserved v1**: always zero; a real branch = new session (Q13) |
| `seq` | integer | – | `≥ 0` | Hub assigns if missing; unique per `(session, seq)` |
| `turn_id` | string | – | `^[A-Za-z0-9._:/-]{1,128}$` | Host id of one user request |
| `run_id` | string | – | same | Host id of one agent execution within the turn |
| `parent_run_id` | string | – | same; needs a different `run_id` | The run that started this one |
| `ts` | RFC 3339 | ✓ | has offset | Hub normalizes to UTC |
| `kind` | enum | ✓ | 8 values | See §3 |
| `role` | enum | – | `user\|assistant\|system\|tool` | Required for `turn` |
| `content` | string | – | ≤ 256 KiB UTF-8 | Text displayed/indexed |
| `content_ref` | object | – | see §7 | Points at the full payload |
| `content_truncated` | boolean | – | defaults to `false` | `content` is only a preview |
| `tool` | object | – | see §3.4–3.5 | |
| `tokens` | object | – | `{input,output,cached_input?}` ≥ 0 | Tokens reported by the host |
| `session` | object | – | see §3.1–3.2 | |
| `compaction` | object | – | see §3.6 | |
| `decision` | object | – | see §3.8 | |
| `note` | object | – | see §3.7 | |
| `provenance` | object | ✓ | `adapter` required | Host provenance |
| `privacy` | object | – | defaults to `{}` | PII/retention |
| `caused_by` | UUID string | – | event in the same tenant | Causality |
| `extra` | object | – | ≤ 8 KiB, key `host.*`/`x-*` | Host-specific data |

`provenance`:

```json
{
  "adapter": "my-agent/sdk",
  "adapter_version": "1.0.0",
  "host_version": "2.1.234",
  "host_event_id": "evt_...",
  "host_session_id": "6f0c...",
  "raw_ref": {"uri": "artifact://raw/6f0c/00012.json", "sha256": "…", "bytes": 812}
}
```

`privacy`:

```json
{"pii": ["email"], "redacted": true, "retention_class": "standard"}
```

`pii` ∈ `email|phone|address|government_id|financial|health|credential|other`; `retention_class` ∈ `standard|short|legal_hold`.

## 3. The eight kinds

Summary table:

| Kind | Used when | Additional required | Content |
|---|---|---|---|
| `session_start` | Host opens/resumes/clears/compacts/forks | `session.source` | Not required |
| `session_end` | Host closes the session | `session.reason` | Not required |
| `turn` | One user/assistant/system turn | `role`, `content` or `content_ref` | Yes |
| `tool_call` | Before the tool runs | `tool.call_id`, `tool.name` | Not required |
| `tool_result` | After the tool runs | `tool.call_id`, `tool.ok`, content | Yes |
| `compaction` | Host/hub compacts context | `compaction.phase/actor/trigger` | Pre: optional; post: summary |
| `note` | User/agent deliberately records a memory | `content` | Yes |
| `decision` | A decision is settled | `decision.status`, `content` | Yes |

### 3.1 `session_start`

`session.source` ∈ `startup|resume|clear|compact|fork`. `session` may contain `cwd`, `model`, `parent_session_id`. For subagents: create a separate session, `parent_session_id` points at the parent session; `agent_id` stays the host, `extra.host.agent_type` describes the subagent type.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c01",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "my-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
  "ts": "2026-11-03T10:31:02.114Z",
  "kind": "session_start",
  "session": {"source": "startup", "cwd": "/work/onemem", "model": "claude-sonnet-4-6"},
  "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0", "host_version": "2.1.234", "host_session_id": "6f0c9a1e"}
}
```

### 3.2 `session_end`

`session.reason` is the reason the client reports (for example `clear`, `resume`, `logout`, `quit`, `new`, `fork`, `other`). A crash sends nothing: the client reconciles on the next `session_start` and emits a compensating `session_end` with `extra.host.reconciled=true`.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c04",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "my-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
  "ts": "2026-11-03T11:02:44.000Z",
  "kind": "session_end",
  "session": {"reason": "prompt_input_exit"},
  "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0", "host_session_id": "6f0c9a1e"}
}
```

### 3.3 `turn`

`role` is required. `content` is the final text the host shows the model (not the token stream). For assistant turns it may carry `tokens`; for system turns the adapter synthesizes from the system prompt and writes `extra.host.synthetic=true` if the host emits no event.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c05",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "my-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
  "ts": "2026-11-03T10:31:05.220Z",
  "kind": "turn",
  "role": "user",
  "turn_id": "turn_01",
  "content": "Research settled the remaining options for planning.",
  "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0", "host_session_id": "6f0c9a1e"}
}
```

### 3.4 `tool_call`

`tool.call_id` is the id the host uses to pair the result; `tool.input` is a normalized JSON object (command, path, query…). Input larger than 32 KiB goes in `tool.input_ref`. `content` may hold a short rendering for human readers.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c06",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "support-bot",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c07",
  "ts": "2026-11-03T10:32:11.004Z",
  "kind": "tool_call",
  "turn_id": "turn_02",
  "run_id": "run_7",
  "tool": {"call_id": "call_9f2", "name": "Bash", "input": {"command": "go test ./..."}},
  "provenance": {"adapter": "support-bot/sdk", "adapter_version": "1.0.0", "host_session_id": "thr_0190"}
}
```

### 3.5 `tool_result`

`tool.ok` is required; `ok=false` ⇒ `tool.error` is required. Output lives in `content`/`content_ref`; `tool.duration_ms` if the host has it. Results may arrive later than `tool_call`; pair them by `tool.call_id`, not by order.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c08",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "support-bot",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c07",
  "ts": "2026-11-03T10:32:19.771Z",
  "kind": "tool_result",
  "content": "ok  github.com/huu-quyet/onemem/internal/domain  0.42s",
  "turn_id": "turn_02",
  "run_id": "run_7",
  "tool": {"call_id": "call_9f2", "name": "Bash", "ok": true, "duration_ms": 8770},
  "caused_by": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c06",
  "provenance": {"adapter": "support-bot/sdk", "adapter_version": "1.0.0", "host_session_id": "thr_0190"}
}
```

### 3.6 `compaction`

`compaction.phase` ∈ `pre|post`; `actor` ∈ `host|hub`; `trigger` ∈ `manual|auto|threshold|overflow|unknown`; `capture` ∈ `synchronous|posthoc`; `strategy` ∈ `host|hub|hybrid`.

- `pre`: must be written **before** the host compacts. `covered_from_seq`, `covered_to_seq`, `tokens_before` are required. `summary` may not exist yet (many hosts compact without exposing a summary first); the hub generates it later.
- `post`: `summary` and `tokens_after` are required; add `generation` (integer ≥ 1, monotonically increasing within the session) because summaries have no table of their own — block [5] picks the highest generation. For clients with no pre-compaction hook, the client writes `capture=posthoc` and takes the summary from the checkpoint/fingerprint.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c09",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "my-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
  "ts": "2026-11-03T10:40:00.000Z",
  "kind": "compaction",
  "compaction": {
    "phase": "pre",
    "actor": "host",
    "trigger": "auto",
    "capture": "synchronous",
    "strategy": "host",
    "covered_from_seq": 1,
    "covered_to_seq": 118,
    "tokens_before": 61240
  },
  "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0", "host_session_id": "6f0c9a1e"}
}
```

### 3.7 `note`

A deliberate memory, not inference from the conversation. `note.tags` ≤ 32; `visibility` ∈ `private|shared`; `expires_at` optional. A note is also an event and has a `notes` projection for recall.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c0a",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "research-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c0b",
  "ts": "2026-11-03T10:45:00.000Z",
  "kind": "note",
  "content": "The customer prefers recall latency over long-term coverage.",
  "note": {"tags": ["preference", "latency"], "visibility": "private"},
  "provenance": {"adapter": "research-agent/sdk", "adapter_version": "1.0.0", "host_session_id": "pi_6f0c"}
}
```

### 3.8 `decision`

A settled decision, with rationale and rejected options. `decision.status` ∈ `proposed|accepted|rejected|superseded`; `supersedes_event_id` points at the old decision. This is the source for block [3] procedures and for contradiction defense.

```json
{
  "schema_version": 1,
  "event_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c0c",
  "tenant_id": "00000000-0000-0000-0000-000000000001",
  "user_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
  "agent_id": "my-agent",
  "session_id": "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03",
  "ts": "2026-11-03T10:50:00.000Z",
  "kind": "decision",
  "content": "Settled PostgreSQL + pgvector as the only storage engine.",
  "decision": {"status": "accepted", "scope": "storage", "alternatives": ["a separate vector database"], "rationale": "RLS, full-text search and vectors live in one database."},
  "provenance": {"adapter": "my-agent/sdk", "adapter_version": "1.0.0", "host_session_id": "6f0c9a1e"}
}
```

### 3.9 Reserved extension namespace for experience memory

Envelope v1 adds no kind for decision/lesson/outcome. Future signals live in `extra` under the `x-exp.*` namespace (already matching the `x-` pattern), at most 8 KiB:

```json
{
  "extra": {
    "x-exp.outcome": {"status": "failure", "evidence_event_ids": ["..."], "confidence": 0.8},
    "x-exp.confirmed_by": "user",
    "x-exp.scope_key": "repo:github.com/acme/api",
    "x-exp.lesson": {"mistake": "...", "guard": "..."}
  }
}
```

- `x-exp.outcome`: success/failure signal of a task, with evidence; used for lessons/procedures later.
- `x-exp.confirmed_by`: who confirmed the decision; a `status=accepted` decision event emitted by the user keeps the old `proposed` event.
- `x-exp.scope_key`: project/repo key for decisions/lessons; not a DDL column at P0.
- `x-exp.lesson`: raw lesson payload; the `lessons` projection will read it later.

None of the fields here are injected directly into the prompt at P0. Future projections must be rebuildable from `events`; no side-writing into other tables.

## 4. Validation rules

Error codes are stable; adapters and tests use them as contract:

| Code | Condition |
|---|---|
| `invalid_json` | Cannot be parsed or is not an object |
| `unsupported_schema_version` | `schema_version != 1` |
| `unsupported_kind` | `kind` outside the 8 values |
| `missing_field` | Missing a required field of the kind |
| `invalid_field` | Wrong type/range/pattern |
| `content_too_large` | `content` > 256 KiB or `extra` > 8 KiB |
| `tenant_mismatch` | `tenant_id`/`user_id` differ from the token scope |
| `session_mismatch` | `session_id` does not belong to the tenant/user |
| `event_id_conflict` | Same `event_id`, different payload |
| `seq_conflict` | `(session, seq)` already exists with another event |
| `timestamp_skew` | Off by > 24h from hub time (except `replay=true`) |
| `unsupported_content_ref` | Scheme not allowed |
| `secret_detected` | Secret still present after redaction (rejected, raw not stored) |

Validation order: parse → schema → tenant/user → kind semantics → content/secret → idempotency → assign seq → write.

## 5. Identity and sessions

- `tenant_id`, `user_id`: issued by the hub; the adapter stores them in config and never derives them from a directory name or `cwd`.
- `session_id`: hub UUID. A client derives it from its own session id with `event.DeterministicID("session", tenant, user, agent_id, host_session_id)` (UUIDv5; the SDKs do this), so no map has to survive restarts. `GET /v1/sessions` looks a session up; do not create a duplicate session.
- Subagent: separate session, `session.parent_session_id`; `agent_id` is still the host. `branch_id` is reserved, always zero in v1.
- `fork`: new session, `source=fork`, `parent_session_id`; history is copied by the host, the hub does not copy events. A tree-shaped history within one session is flattened along the **active path**; entries outside the path are not emitted (Q13).
- `clear`: new session (`source=clear`), no link to the old history.
- `compact`: same `session_id`, `source=compact`; old events stay untouched.

## 6. Idempotency, ordering, replay

**event_id.** Prefer the host id if it is a UUID. If not, the adapter generates a UUIDv5 over a stable tuple:

```
uuidv5(namespace, tenant_id | agent_id | host_session_id | host_event_id)
# or when the host has no id:
uuidv5(namespace, tenant_id | agent_id | host_session_id | ordinal | kind | tool.call_id | ts)
```

The adapter must persist `event_id` into the spool **before** sending; a retry reuses the same id. Same id + identical payload ⇒ `duplicate` (200); same id + different payload ⇒ `event_id_conflict` (409).

**seq.** The hub assigns it inside a transaction:

```sql
SELECT COALESCE(MAX(seq), 0) + 1
FROM events
WHERE tenant_id = $1 AND session_id = $2;
```

Lock the session (`SELECT ... FOR UPDATE`) to serialize; for a batch of events, assign consecutively. The adapter does not send `seq`; it only accepts a `seq` when replaying with admin rights.

**Read order.** `ORDER BY seq`. `ts` is only for filtering/display. Do not use `ts` to sort late-arriving events.

**Replay.** Older transcripts can be loaded again with `replay=true`; the hub skips the skew check, keeps the `seq` supplied by the adapter if already numbered, and marks `extra.host.replay=true`.

## 7. Content and `content_ref`

```json
{"uri": "artifact://sessions/6f0c/00012.txt", "sha256": "9f2c…", "bytes": 91234, "media_type": "text/plain"}
```

- Allowed schemes: `artifact://`, `file://`, `s3://`, `gs://`, `https://`.
- The hub only reads `artifact://` and `file://` under a configured root itself; it **does not fetch** `http(s)://` (SSRF prevention). Other schemes are pointers for a human/agent.
- `sha256` required; `bytes` required; `media_type` optional.
- When `content_ref` is present, `content` may be a preview ≤ 4 KiB and must set `content_truncated=true`.
- Redact **before** offloading; a written artifact must not contain secrets.

## 8. Catching compaction without data loss

This is where memory is most easily lost. The contract:

1. The client must write `compaction/pre` **before** the host compacts, with `covered_from_seq`/`covered_to_seq` and `tokens_before`.
2. If the hub is unreachable: buffer locally and retry (`event_id` makes the resend safe); a client that can delay its own compaction should wait for the hub. A client that cannot delay it writes `capture=posthoc` and takes the history from its own checkpoint before summaries are cleared.
3. After the host compacts, write `compaction/post` with the real `summary` + `tokens_after`; if the host returns no summary, the hub generates one from `covered_*` and writes `strategy=hub`.
4. The journal keeps the original events; `summaries` is only a projection for block [5]. Never delete original events on compaction.
5. `summaries.generation` increases monotonically; block [5] uses the highest generation ≤ the token budget.

## 9. Privacy, secrets, forget

- The adapter redacts by configured pattern (email, phone, national ID, card, key) before sending; the hub redacts a second time and sets `privacy.pii`.
- Secret recognizer: `sk-…`, `ghp_…`, `AKIA…`, PEM private key, JWT. If a secret remains after redaction ⇒ `secret_detected`, raw is not written.
- `forget(target)` creates a tombstone; the event is marked `redacted_at`, content is replaced with `[REDACTED]`, fact/note/episode are `t_invalid`, embeddings are deleted, indexes rebuild. The journal still records "this event existed" but keeps no content.
- `retention_class=short`: purge job after 30 days; `legal_hold`: no automatic purge.
- Audit every `recall/remember/forget/export`; do not log content, only id + size.

## 10. Versioning

- `schema_version=1` is the frozen contract for P0–P1.
- Adding an optional field or a new kind ⇒ `schema_version=2` (one controlled change). In v1, host-specific data lives only in `extra`.
- Readers ignore unknown keys in `extra`; reject unknown kinds (`unsupported_kind`) instead of storing blindly.
- Every change must update the JSON Schema + fixtures + conformance tests.

## 11. Adapter checklist

- [ ] Emit events for exactly the 8 kinds; do not invent new kinds.
- [ ] `event_id` stable across retries; spool before sending.
- [ ] Durable `session_id` map; no duplicate session on resume/compact.
- [ ] Write `compaction/pre` before the host compacts; `post` after the summary exists.
- [ ] Redact secrets/PII before sending.
- [ ] Do not send `seq`; handle the `seq` the hub returns.
- [ ] Batch ≤ 100 events per call; backoff; bounded spool size.
- [ ] Test with the fixtures in `docs/fixtures/events-v1.jsonl`.

## 12. Storage and API mapping

- The `events` table keeps the envelope; the `content`, `tool`, `compaction`, `decision`, `session`, `provenance`, `privacy` columns are JSONB.
- `content_tsv` indexes `content` for full-text search.
- The `POST /v1/events` API returns a `WriteReceipt`:

```json
{
  "accepted": [{"event_id": "…", "seq": 119}],
  "duplicates": [{"event_id": "…", "seq": 118}],
  "rejected": [{"index": 2, "code": "invalid_field", "message": "tool.call_id is required"}]
}
```

- `remember()` = validate + append + enqueue extract; `note()` = create note event + projection; `recall()` reads projections; `forget()` = tombstone + rebuild; `compact()` = create a new summary generation.

## 13. Open questions (not blocking P0)

**Settled (Q13):** `branch_id` is reserved, always zero in v1; fork/clear create a new session; a tree-shaped history is flattened along the active path. Reopen only if a client needs branch switching remembered as part of memory.

- Should the per-host default `strict_capture` threshold be configurable per tenant?
- Should we add an `observation` kind for tool output already summarized at P2? (currently `tool_result` + `extra`).
