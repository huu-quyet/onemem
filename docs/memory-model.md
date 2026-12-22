# Memory model

**Status:** P0 shipped; P1 in delivery · **Canonical DDL:** `internal/adapter/postgres/migrate/sql/0001_init.sql` · **Decisions:** Q3, Q11, Q12, Q13, Q15, Q18, Q19

---

## 1. Five stores + journal

OneMem does **not** fold memory into one vector store. Each store has its own physical shape, lifecycle and query style.

| Store | Question it answers | Tables | Properties | Rebuild from events? |
|---|---|---|---|---|
| **Episode log / Journal** | "What happened in this session?" | `events`, `sessions` | Append-only, immutable | No (it is the origin) |
| **Temporal graph** | "Which facts are true, and when?" | `memory_facts`, `entities`, `fact_entities` | Facts have `valid_from/to`, `tx_from/to`, supersession | Yes |
| **Profile document** | "Who is this user, what do they like?" | `profiles` | JSONB + rendered text, version, one active | Yes |
| **Skill registry** | "What **can** the agent do?" | `skills` | Executable capability, has side effects | Partial (from events/import) |
| **Procedure registry** | "In what order **should** this be done?" | `procedures`, `procedure_runs` | Pure-data instructions, top-1 | Partial (mined from episodes) |

**Episode** in this document is a *task window* of a session (goal + actions + outcome), not a separate table in P0. P0 uses `sessions` + `events`; the `episodes` projection is P4 (Q15).

`tenant_policies` (PG) is a **configuration** table, not a memory store: it holds the memory policy and `policy_version` (Q18). It exists in every mode; a tenant without a row (the usual case in `embedded`) runs on the `--policy` file (`onemem.json`) or the built-in default.

---

## 2. Journal — events are the source of truth

### 2.1 `events` table

| Column | Meaning | Main constraint |
|---|---|---|
| `id` | `event_id` | PK; unique within tenant |
| `tenant_id`, `user_id`, `agent_id`, `session_id` | scope | composite FK; `agent_id` ∈ 4 hosts |
| `branch_id` | reserved | always zero UUID (Q13) |
| `seq` | order within the session | `UNIQUE (tenant_id, session_id, seq)`; `seq >= 0` |
| `kind` | 8 kinds | CHECK enum |
| `role` | user/assistant/system/tool | required with `turn` |
| `ts`, `received_at` | host clock / hub clock | `ts` normalized to UTC; read by `seq` |
| `content`, `content_ref`, `content_bytes`, `content_sha256` | content or reference | `content` ≤ 256 KiB; larger uses a ref |
| `tool`, `tokens`, `session`, `compaction`, `decision`, `note` | payload by kind | JSONB object |
| `provenance` | client/host | required |
| `privacy` | PII/retention | defaults to `{}` |
| `caused_by` | causality | event within the same tenant |
| `extra` | host extension | `host.*`/`x-*`; `x-exp.*` reserved (Q15) |
| `content_tsv` | FTS | generated `to_tsvector('simple', content)` |

### 2.2 Write rules

1. **Append-only.** No `UPDATE` of normal content; only `content`, `content_ref`, `content_bytes`, `content_sha256`, `privacy` may be updated for redaction.
2. **Idempotent by `event_id`.** Duplicate insert → `INSERT 0 0`, seq is not incremented, returns duplicate.
3. **Seq conflict.** Same `(tenant, session, seq)` with a different `event_id` → `seq_conflict` (409); the client must reconcile and must not change seq itself.
4. **Hub assigns `seq` if missing.** Clients should send the host seq when available; the hub normalizes per session.
5. **No secrets in the journal.** The client redacts first; the hub redacts a second time and sets `privacy.pii`.
6. **Replayable.** `events` + `sessions` are enough to rebuild facts/profile/embeddings/FTS; projections can be dropped and rebuilt.

### 2.3 Sessions and branches

- `sessions` holds `source` (`startup|resume|clear|compact|fork`), `parent_session_id`, `cwd`, `model`, `last_seq`, status.
- `branch_id` is a reserved zero; fork/clear create a **new session**, not a branch within the same session (Q13).
- A tree-shaped session history is **flattened along the active path**; off-path branches emit no events, or emit with `extra.host.off_path=true` and are not injected.
- Subagent: its own session, `parent_session_id` points at the parent session; `extra.host.agent_type` describes the type.

### 2.4 Kinds and their role in memory

| Kind | Written to the journal | Can produce a projection |
|---|---|---|
| `session_start/end` | Yes | Session lifecycle; reconcile |
| `turn` | Yes | Fact/profile candidate; episode |
| `tool_call/result` | Yes | Guard/outcome; procedure mining |
| `compaction` | Yes | Summary generation; does not delete old events |
| `note` | Yes | Deliberate profile/fact candidate |
| `decision` | Yes | Decision register (P1); `x-exp.confirmed_by` |

`note`/`decision` come **only** from the CLI/MCP/explicit tool; a host's permission decision is **not** a memory decision (Q12).

---

## 3. Temporal graph — facts have time

### 3.1 `memory_facts` table

| Column | Meaning |
|---|---|
| `subject`, `predicate`, `object` | triple; may be NULL if only `statement` exists |
| `statement` | human-readable sentence, always present |
| `kind` | `fact|preference|entity|relation|event` |
| `scope` | `user|agent|session|project|global` |
| `scope_key` | project key (`prj_` + 16 hex), empty unless `scope = 'project'` |
| `confidence` | 0..1 |
| `valid_from`, `valid_to` | time the **fact** is true |
| `tx_from`, `tx_to` | time the **system knows** (bitemporal) |
| `supersedes_id` | fact being replaced |
| `source_event_ids` | provenance, at most 128 |
| `embedding` | vector(1536) or NULL |
| `privacy`, `extra` | PII/retention/extension |

**Current** = `valid_to IS NULL AND tx_to IS NULL`; the `v_active_facts` view filters by tenant + this condition.

### 3.1.1 Project scope

`scope = 'project'` groups facts by `scope_key` instead of by workspace. The key
is derived client-side from the checkout, never from a stored path:

```
scope_key = "prj_" + hex(sha256(git_remote + "\x00" + lowercase_clean(cwd))[:8])
```

The same repository cloned into two directories produces one key; two remotes
in one directory produce two keys. Clients send the precomputed key in
`extra["x-exp.scope_key"]`, and clients may pass it to recall as
`scope.scope_key`. Project facts stay user-private: a read with no key returns
no project facts, and a key only ever matches its own facts. The database
enforces the pairing with `CHECK (scope <> 'project' OR scope_key <> '')`.

Writes follow the key end to end:

- A `note` with a well-formed `x-exp.scope_key` projects a fact with
  `scope = 'project'` and that key; without a key, or with a malformed one, the
  fact is `scope = 'user'`. A malformed key is dropped, not stored.
- An accepted candidate takes the key of its `source_event_ids`: one distinct
  well-formed key makes it a project fact; no key, or keys from several
  projects, keep it user-scoped (`store.ResolveScopeKey`).
- Merge (same statement) and supersede (same subject/predicate) only look at
  live facts with the same `(scope, scope_key)`, so a project never strengthens
  or closes another project's fact or a user-wide one.
- Recall, lexical and vector alike, filters with
  `scope <> 'project' OR scope_key = <request key>`: user facts are visible
  everywhere, project facts only inside their project.

### 3.1.2 Decisions and lessons

Decisions and lessons are projections over the journal (`note`/`decision`
events), rebuildable from `events` at any time.

| Table | Columns that matter |
|---|---|
| `decisions` | `scope` (`user|project`), `scope_key`, `topic`, `status` (`proposed|accepted|rejected|superseded`), `statement`, `rationale`, `alternatives ≤16`, `confirmed_by`, `confirmed_at`, `supersedes_id`, `source_event_ids` |
| `lessons` | `statement`, `mistake`, `guard`, `confidence`, `decision_id`, `scope_key`, `source_event_ids` |

`confirmed_by` is filled by the server from the authenticated principal; a
value in `extra["x-exp.confirmed_by"]` from a client is discarded on write, so
a decision can never name someone else as its confirmer. `event.Decision.Scope`
is free-text (`storage`, `retrieval`, …) and lands in `topic`, while the row's
`scope` column describes visibility. Both tables are tenant-isolated with RLS
`ENABLE`+`FORCE`.
Lessons attach through `x-exp.lesson = {"mistake": "...", "guard": "..."}`.

### 3.2 Contradiction and supersession rules

When a new fact is extracted:

1. **Dedupe:** the same `(subject, predicate, object)` already exists with comparable confidence → raise confidence/`source_event_ids`, do not create a new fact.
2. **Contradiction:** the same `(subject, predicate)` but a different object, with overlapping `valid_from` ranges → create a new fact, close the old one with `valid_to = new.valid_from`, `tx_to = now()`, `supersedes_id`.
3. **Time-based update:** the new fact has a `valid_from` after the old one → keep both; the "current" query returns the latest fact.
4. **No hard delete** of a fact on supersede; only close its time range. `forget` is the only exception, with tombstone/redaction.
5. **Low confidence** does not automatically overwrite high confidence; it needs a source/confirmation.

### 3.2.1 Confidence decay

A fact that nothing re-confirms loses confidence over time. After every
successful extraction job the consolidator calls `DecayFacts` for that user:

```text
c' = max(floor, c · 2^(−Δt / half_life))      only when c > floor
```

`Δt` is the time since the fact was last decayed (`extra.decayed_at`), or since
it was created the first time. A fact is touched at most once per `min_step`;
because the factor is multiplicative, steps compose to the same value as one
step over the whole interval. A fact at or below the floor is never changed, so
decay never raises a confidence, and redacted or closed facts are skipped. Any
change bumps `epoch_hot`, because recall ranks by confidence.

| Dial (`consolidate.Config`) | Default |
|---|---|
| `DecayHalfLife` | 180 days (negative disables decay) |
| `DecayFloor` | 0.2 |
| `DecayStep` (`min_step`) | 24 h |

A merge (rule 1) reinforces the fact, so a fact that keeps being restated
recovers. One call decays at most 500 facts of one user, oldest step first.

### 3.2.2 Confidence reinforcement

When an accepted candidate restates a live fact (rule 1), the fact gains
confidence only from **new** evidence, meaning source events it did not cite yet:

```text
c' = max(proposed, c + rate · (1 − c))    when the candidate adds new source events
c' = max(proposed, c)                     when it re-proposes the same events
```

Repeated confirmation approaches 1 with diminishing returns, and extracting the
same conversation twice is not two confirmations. `rate` is the policy's
`extract.reinforce_rate` (default 0.15, which lifts a 0.7 fact to 0.745). A
project may lower it but not raise it. Implemented in
`store.ReinforceConfidence`; Hindsight updates opinion confidence the same way
(its own description; not measured here).

### 3.3 Entities and relations

- `entities`: `(tenant, user, entity_type, name)` unique; `aliases[]`; embedding for fuzzy matching.
- `fact_entities`: links facts to entities by `role` `subject|object|context`.
- **Written at accept time.** Accepting a candidate links its `subject` and `object` as entities in the same transaction as the fact (`store.FactEntities`). The id is `UUIDv5(tenant, user, type, lowercased name)`, so the same name in two facts is one node. Self-references (`the user`, `I`, `tôi`, `người dùng`…) and long values (over 6 words or 80 characters) are not entities: one "user" node would join every profile fact.
- **Recall (`fact_graph` source).** Two-level spreading activation: entities whose name matches a query term activate their facts (score 1). Those facts activate their other entities, whose facts score `store.GraphHopDecay` (0.5). A fact keeps its best score and the list enters RRF like the other sources. Bounded CTE, run under the tenant's RLS setting.
- **Forget.** A redaction clears `subject`/`predicate`/`object`, drops the fact's edges, and deletes entities no fact links any more: an entity name is derived content.
- Graph expansion only extends from entities/facts that already passed the tenant filter; no cross-tenant expansion.

### 3.4 Indexes

| Index | Used for |
|---|---|
| `facts_current_idx` | Current facts by user/kind/time |
| `facts_subject_idx` | Lookup by subject/predicate |
| `facts_statement_tsv_idx` | FTS |
| `facts_embedding_idx` | HNSW cosine, `WHERE embedding IS NOT NULL` |
| `facts_source_events_idx` | GIN, provenance/forget |

**PG note:** vector search must **pre-filter by tenant**; with a global HNSW + post-filter, a small tenant can come back empty. Above 100k vectors/tenant, partition by tenant.

---

## 4. Profile document

`profiles`:

| Column | Meaning |
|---|---|
| `version` | incremented on every edit; unique `(tenant, user, agent, version)` |
| `content` | structured JSONB (preferences, stable facts, style) |
| `rendered` | rendered text for injection |
| `token_count` | token count of `rendered` |
| `source_event_ids` | provenance |
| `is_active` | one active per `(tenant,user,agent)` |

Rules:

- The profile is **always loaded** (block `[4]`), not queried by query.
- Resolution order: the row for the request's `agent_id`, then the user-level
  row with `agent_id = ''`. Never fall back to a different, non-empty
  `agent_id`: memory from another agent is out of scope. `is_active` is unique
  per `(tenant, user, agent)`, so both levels can be active at once. P0 has no
  profile writer; the P1 profile API implements this rule.
- Editing the profile = create a new version + set active in a transaction; never edit an old version.
- Sources: `note`, `decision`, extraction from turns, or manual user edit (CLI/export-import; profile API is P1).
- `rendered` must be stable across turns when nothing changes — this is part of the prefix cache.
- Do not put unnecessary secrets/PII into the profile; `privacy` follows the tenant policy.

---

## 5. Skill registry

`skills`:

| Column | Meaning |
|---|---|
| `owner_kind`, `user_id`, `owner_agent` | whose row it is: a user's, an agent's or the tenant's (below) |
| `created_by` | who wrote it; cleared when that user is deleted |
| `name`, `version` | unique per owner; each owner counts its own versions |
| `description`, `when_to_use` | metadata for selection/injection |
| `content`, `content_ref` | `SKILL.md` + scripts/resources |
| `tags[]` | classification |
| `embedding` | selection by capability/intent |
| `status` | `draft|active|deprecated` (current DDL) |
| `supersedes_id`, `source_event_ids` | versioning/provenance |

**Skill = executable capability**, with side effects. Inject at most metadata (name + 1 line) in block `[2]`; the body loads on invocation. Do not inject the whole `SKILL.md` every turn.

**Owner (skills and procedures).** A row belongs to one user (default), to every user of one agent, or to the whole tenant.

- Search returns the caller's own rows, the tenant's, and those of the agent it acts as. When active rows share a name, the narrower owner wins: user, then agent, then tenant.
- Any user of the tenant can read a shared row by id. The agent id is a routing label that the caller chooses, not a security boundary.
- Creating, promoting or deprecating a shared row needs `memory.share`; promotion and deprecation need `memory.curate` as well. Any user may run a shared procedure, and those runs count toward its promotion gate. Runs are listed only to the user who made them.
- Deleting a user deletes their own rows and keeps the ones they shared.

`agent_ids[]` (`agents[]` on procedures) is a different thing: it narrows which agents a row applies to, whoever owns it.

**Embeddings (skills and procedures).** `embedding.RegistryWorker` drains
versions with `embedding IS NULL AND status <> 'deprecated'`, oldest first. The
queue read is cross-tenant and returns coordinates only
(`onemem.pending_registry_work(max_rows)`, a `SECURITY DEFINER`
function); the worker then re-enters each
tenant scope to read the row. The embedded text is the selection signal, never
the body: skill = `name, description, when_to_use`; procedure =
`name, goal, steps`. `SetSkillEmbedding`/`SetProcedureEmbedding` only write a
live row that has no vector yet and return `ErrNotFound` otherwise, so a slow
worker cannot overwrite newer state. A pass that wrote vectors bumps
`epoch_cold` once per user; a shared row has no user, so it bumps nothing.

Until a row has a vector, a vector search scores it lexically
(`store.SkillSearchText` / `store.ProcedureSearchText`, term containment)
instead of dropping it. On PostgreSQL the lexical fallback scans at most the
200 newest pending rows that match the filters.

---

## 6. Procedure registry

`procedures`:

| Column | Meaning |
|---|---|
| `owner_kind`, `user_id`, `owner_agent` | whose row it is: a user's, an agent's or the tenant's (below) |
| `created_by` | who wrote it; cleared when that user is deleted |
| `name`, `version` | unique per owner; each owner counts its own versions |
| `goal` | human-readable objective |
| `steps` | JSONB array: steps, conditions, checkpoints, branches |
| `preconditions` | JSONB array |
| `success_criteria` | JSONB array |
| `status` | `draft|active|deprecated` |
| `embedding` | selection by intent/domain |
| `source_event_ids` | provenance |

`procedure_runs`: every procedure run, `status` (`running|succeeded|failed|abandoned`), `outcome`, `event_ids`, `session_id` (nullable when the session is deleted).

**Procedure = pure-data instructions**, no side effects. Choose **top-1** by intent + domain; never inject 2 procedures at once. `guards` are never truncated when the budget runs out.

**Lifecycle:** `draft → shadow → active → deprecated`. Only `shadow` and `active` versions can record runs; `shadow` runs move `shadow_runs` and `shadow_success_rate`. Activation needs `memory.curate` (or the CLI with `--yes`) and the policy gate `registry.promote_min_runs` / `registry.promote_min_rate` (default 3 runs at 0.6). A `draft` has no runs, so it passes only a zero gate. `guards`, `domains[]` and `agents[]` exist on procedures (`agent_ids[]`, `domains[]` on skills); guards are never truncated.

---

## 7. Candidates and consolidation

### 7.1 `memory_candidates`

The extractor does not write directly to `memory_facts`/`profiles`. It writes a candidate:

| Column | Meaning |
|---|---|
| `proposed_kind` | `fact|profile|decision|...` |
| `payload` | proposed JSONB |
| `confidence` | 0..1 |
| `dedupe_key` | unique per user, to prevent duplicates |
| `status` | `pending|accepted|rejected|merged` |
| `source_event_ids`, `session_id` | provenance |
| `prompt_version`, `model` | which extractor produced it |

The consolidator reads candidates, checks duplicates/contradictions, then accepts/rejects/merges.

`dedupe_key` is unique on `(tenant_id, user_id, dedupe_key)` across **all** statuses, not only `pending`: a replayed window must not create a second row, and an accepted candidate must not be re-proposed later. `prompt_version` and `model` are recorded so a change in either can be told apart from a change in the conversation.

`payload` is the JSON shape written by `internal/usecase/consolidate.Payload`:

```json
{"statement": "...", "subject": "...", "predicate": "...", "object": "...", "tier": "t1|t4", "valid_from": "RFC3339Nano"}
```

`subject`/`predicate`/`object` are optional; a candidate without them can still merge by `statement` but cannot supersede.

### 7.2 `consolidation_jobs`

```text
consolidation_jobs(id, tenant_id, user_id, kind, trigger, session_id,
                   window_start, window_end, status, attempts, stats, error,
                   lease_owner, lease_until, started_at, finished_at, created_at)
```

`kind` ∈ `extract|consolidate`; `trigger` ∈ `turn|session_end|manual|scheduled`; `status` queued/running/done/failed; `stats` JSONB; `error`. Each job carries a tenant **and** a user; a job must never run cross-tenant.

`window_start`/`window_end` bound the turns one job covers. Both are nullable: a NULL bound means the whole session, and a job enqueued from the write path carries the timestamp range of the batch that triggered it. The worker extracts **every** window (8 turns, 1 overlap) inside the job's bounds, not only the last one.

A partial unique index on `(tenant_id, user_id, kind)` where `status IN ('queued','running')` collapses a burst of turns into one open job instead of a queue per turn. A re-enqueue never loses turns:

- open job **queued for the same session** → its window is widened (`least`/`greatest`, a NULL bound stays NULL, `session_end` trigger sticks);
- open job **running**, or queued for **another session** → the window is parked in `consolidation_followups` (one row per `(tenant, user, kind, session)`, widened the same way);
- the next claim promotes the oldest follow-up of every user that has no open job into a queued job.

Claiming leases the row (`lease_owner`, `lease_until`, `attempts`). The hub claims through `onemem.claim_jobs(kind, limit, lease_seconds, owner, max_attempts)`, a `SECURITY DEFINER` function that returns only `(job_id, tenant_id, user_id)` so the worker never holds a cross-tenant read; it also fails expired leases that already used `max_attempts` and promotes follow-ups. A job is processed in three separate steps — claim and commit, call the model, write — so no transaction is ever held open across a model call.

**Retry.** A failed job goes back to `queued` with `next_attempt_at = now + base·2^(attempts−1)` (base 30 s, cap 10 min) through `RetryJob`, and is not claimable before then. After `store.MaxJobAttempts` (5) attempts — or for a permanent failure such as a job with no session — it ends `failed`. A worker that dies mid-job leaves an expired lease; the claim re-leases it under the same cap and fails it once the cap is used. A shutdown in the middle of a job does not consume a retry.

### 7.3 Extract pipeline

```text
new event
  → enqueue a job (window of N turns + 1 overlap)
  → tier 1: regex/parse — "remember that…", names, emails, decisions, notes
  → tier 2: near-duplicate suppression (cosine > 0.92 when an embedder exists)
  → tier 3: novelty + confidence floor against the live fact set
  → tier 4: LLM extraction of the remainder (only when a chat profile exists)
  → candidate {statement, subject, predicate, object, t_valid, confidence, tier}
  → rules: accept | hold for review | reject
  → accept → fact (closing any superseded fact) + embedding
```

The heuristic tiers are not an optimization detail: a batch of 8 turns costs 40–50k tokens when every window reaches the model (1.3–1.6× the conversation), and 0.5–0.6× with tiering. Tiers 1–3 exist so that most windows never need tier 4.

**Budget.** `model_usage(tenant_id, user_id, capability, day, tokens, budget)` is charged atomically before a model call (`UPDATE ... WHERE tokens + $n <= budget` through `onemem.take_budget`). On refusal the extraction continues on tiers 1–3 and records `model_budget_exhausted`; a turn is never blocked. `budget_tokens_per_day` lives in the `policy` document (`extract.budget_tokens_per_day`), and `0` means unlimited.

**Quote gate (`extract-v3`).** The model also returns `evidence`, a verbatim quote (2–20 words) from a cited turn. The hub checks it against the full text of the window's turns after folding case and punctuation; diacritics are kept, because `hôm qua` and `hom qua` are different words. A quote found in another turn re-points the provenance there. Without a quote, a ≥ 3-character `object` found in a cited turn also grounds the candidate. A candidate that fails is still stored, with `grounding: "ungrounded"` and a reason (`quote_not_found`, `no_evidence`) in its payload, and auto-accept holds it (`ungrounded_<reason>`) for a person to review. Tier-1 regex candidates are grounded by construction. The idea comes from ontology-anything's quote-grounded extraction (its own description), applied as a review gate rather than a drop.

**Tier-4 prompt (`extract-v2`, now `extract-v3`).** The window is sent as JSON data, each turn numbered `{"i", "role", "text"}`; the model returns candidates with `source_turns: [i, …]`, which the parser maps back to the events behind those numbers. A number the window never sent (out of range, or past the window's character budget) is dropped; when nothing valid remains the candidate cites the whole window. `extract-v1` asked for `source_event_ids`, which the window never carried, so every v1 candidate cited the whole window. A changed prompt version changes the C4 key, so v1 results are never reused for v2.

**Caching.** C4 (`internal/adapter/cache/c4.go`) stores one window's result under `t:{tenant}:u:{user}:m:{model}:prv:{prompt_version}:ch:{sha256(window text)}`. Entries are stamped with `epoch_hot` because tiers 2–3 compare against the live fact set: accepting or forgetting a fact must invalidate them.

**Never extract from:** secrets, tool output without semantics, `privacy.retention_class=short` events.

**Provenance.** A candidate's `source_event_ids` are restricted to the identifiers of the window that produced it: the model's answer is untrusted, so an id it invents is dropped rather than stored. `InsertCandidate` refuses a candidate whose sources are missing from the user's journal or redacted (`ErrForgottenSource`, nothing written), so a forget that lands between the worker's read and its write leaves nothing in the review queue; the worker counts it as rejected. An accepted candidate re-checks its sources inside the accepting transaction and is rejected with `forgotten_source` if any event was redacted after the candidate was written.

**Approval.** Nothing is promoted without either the policy's `extract.auto_accept` (with `min_confidence`) or an explicit `onemem candidates approve <id>`. The default policy holds every candidate for review, because a wrong fact that is recalled is worse than a late one.


---

## 8. Forget, retention, audit

### 8.1 `forget`

Selectors (exactly one per request):

- `event_ids[]` — redact content + tombstone.
- `fact_ids[]` — close `valid_to`/`tx_to`, tombstone.
- `session_id` — redact all events + source facts.
- `query` — semantic forget: resolve matching current facts through FTS, close
  them, redact the journal events that produced them, and drop derived cache.
  `dry_run` defaults to **true** for this selector, so an accidental call is a
  preview that returns a receipt with counts and deletes nothing.
- `before` — close facts created before the instant, leaving journal events
  untouched. Never matches a fact whose retention class is `legal_hold`.

`forget_requests` records the selector (`event|session|fact|query|before`),
status, number of affected records, timestamp. `audit_log` records who/why.

Episodes quote the goal and actions of the turns they were built from, so they
go with them, in the same transaction (counted in `derived`):

| Selector | Episodes deleted |
|---|---|
| `session_id` | every episode of the session |
| `event_ids`, `query` | every episode whose `event_ids` cite a selected or tombstoned event |
| `before` | every episode that started before the instant |
| `fact_ids` | none (the journal is left intact) |

Episodes are rebuilt off the request path: a `session_end` accepted by
`POST /v1/events` schedules the rebuild on a background projector with bounded
concurrency (4); the receipt does not wait for it. `httpserver.DrainEpisodeProjections`
waits for scheduled rebuilds at shutdown.

### 8.2 Retention

- `privacy.retention_class` ∈ `standard|short|legal_hold`; the class is copied
  from the event onto the fact it projects.
- `short`: purged after the tenant's shortcut retention window by
  `onemem serve --purge-interval` (default `1h`, window default `168h`).
- `legal_hold`: no automatic purge and no `before` forget; requires an admin.
- A purge also deletes the episodes that cite a short-retention event past the
  cutoff (redacted in this batch or an earlier one), counted as `episodes` in
  the result and the `memory.purge` audit detail.
- A purge redacts in batches of ~1000 rows per tenant. `tenants_due_for_purge()`
  lists only tenants that actually hold short-retention rows, so an idle hub
  does no work.
- Backups are not deleted automatically; the client must have a process to delete backups per policy (stated in security).

### 8.3 Audit

`audit_log` is append-only: actor, action, target, tenant, timestamp, metadata (no full content). Used for forget/export/admin/token.

---

## 9. Data invariants

1. Every business table has `tenant_id`; the first index contains tenant.
2. Events are never hard-deleted; facts are never hard-deleted (except forget with audit).
3. `source_event_ids` must trace from fact/profile/skill/procedure back to events.
4. `event_id` unique within tenant; `(tenant, session, seq)` unique.
5. Profile/skill/procedure are versioned; active is unique within scope.
6. Cache is not the source of truth; deleting cache is always safe.
7. All 3 auth modes run on the same PostgreSQL store and must return the **same result** on the same fixture.

---

## 10. Schema gaps to settle before the corresponding phase

| Gap | Required phase | Proposal |
|---|---|---|
| `skills.agent_ids[]` | done | — |
| `procedures.guards`, `domains[]`, `agents[]` | done |guards never truncated |
| `status='shadow'` for skill/procedure | done |CHECK widened, `shadow_runs`, `shadow_success_rate` |
| `memory_facts.scope='project'`/`scope_key` | done | `scope_key` + `CHECK (scope <> 'project' OR scope_key <> '')` |
| `episodes` table | done |rebuilt from events when a session ends |
| `decisions`/`lessons` | done | Separate projections, RLS-forced |

---

## 11. Related

- [architecture.md](architecture.md) — blocks and flows.
- [context-pipeline.md](context-pipeline.md) — how fact/profile/skill/procedure are selected and packed.
- [0001_init.sql](../internal/adapter/postgres/migrate/sql/0001_init.sql) — canonical DDL.
- [event-envelope.md](event-envelope.md) — payload per kind.
- [security.md](security.md) — tenant/PII/forget.
