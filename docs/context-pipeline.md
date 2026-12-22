# Context pipeline — retrieval, assembly, cache

**Status:** P0 shipped; C3 and full assembly P1; rerank/graph P2 · **Decisions:** Q1, Q1b, Q4, Q12, Q18
**Related:** [memory-model.md](memory-model.md), [api.md](api.md), [architecture.md](architecture.md)

---

## 1. Where a recall turn goes

```text
request
  → auth + scope (tenant/user/agent/session)
  → query normalize (no LLM rewrite on the hot path)
  → C3 lookup (P1; P0 goes straight to retrieval)
  → FTS + vector + graph (in parallel)
  → RRF + temporal filter + MMR
  → rerank (P2, top-20 → 8)
  → pack by budget + provenance
  → C2 cold render for blocks [2]–[4]
  → return items + rendered context
```

**Principle:** retrieval is read-only; no side effects; no tool-result caching; every result carries `provenance.event_ids`.

---

## 2. Block order in the prompt (invariant)

```text
[1] system            constant
[2] skills active     changes very rarely (metadata)
[3] procedures active changes very rarely (top-1)
[4] profile           changes very rarely
[5] old session summary  changes on compact
[6] recent history    append-only
[7] related facts     changes every turn  ← PLACED LAST
[8] user message
```

Two goals coincide:

1. `[1]–[6]` is a stable prefix → provider cache (C1) hits most tokens.
2. `[7]` sits next to the question → better attention ("lost in the middle"), and cheapest for cache.

**Forbidden:** injecting dynamic facts/profile into `[1]–[6]`; reordering blocks; editing a summary in place. `compact()` produces a new generation so that `[5]` does not disturb `[6]`.

---

## 3. Token budget

`recall(query, scope, budget_tokens, kinds)` takes the budget from the client. P0 defaults: 8k for a coding agent, 16k for long chat; capped by `context.max_input_tokens` (example 28k). The total budget splits as:

| Block | Budget | Rule |
|---|---|---|
| `[1]` system | remainder | Never truncated |
| `[2]` skills | ≤ 2% | Metadata only (name + 1 line); body loaded on call |
| `[3]` procedures | ≤ 5% | **Top-1**; cut `branches` first, keep `guards` |
| `[4]` profile | ≤ 3% | Always loaded; stable render |
| `[5]` summary | ≤ 15% | Latest generation |
| `[6]` history | remainder | Newest first; cut oldest first |
| `[7]` facts | 8–12% | Top-k with timestamp; never cache the render |
| `[8]` user message | never truncated | Always complete |

**Cut order when over budget:**

1. Procedure `branches` (keep `guards`).
2. Facts outside top-k / low confidence.
3. Oldest history.
4. Old summary (keep the latest generation).
5. Skill metadata outside top-2.

**Never cut:** `guards`, system, user message, provenance of any retained item.

---

## 4. Retrieval pipeline

### 4.1 Query normalize

- Trim, normalize Unicode, tokenize; preserve the language.
- Tokens keep only letters, digits, and combining marks, so no user text can
  inject FTS operators (`&`, `|`, `*`, `:`). Terms shorter than two runes and
  stopwords (Vietnamese and English function words) are dropped, duplicates
  are removed, and at most 12 terms are used.
- Matching is **AND first**: every term must occur. When a natural-language
  question matches nothing and more than one term remains, retrieval retries
  as **OR** (any term) for that query. Negations (`không`, `not`) are kept as
  terms so `không dùng Redis` does not degrade into `dùng Redis`.
- PostgreSQL receives the terms as `to_tsquery('simple', 'a & b')` / `'a | b'`;
  the raw text is never wrapped in quotes.
- No LLM rewrite on the P0/P1 hot path; if enabled in P2, cache by query hash and charge it to a separate budget.
- Query hash = SHA-256(normalized query + filters + scope + index_version).

### 4.2 Three candidate sources

| Source | What it fetches | Count | Notes |
|---|---|---|---|
| **FTS/BM25** | `events.content_tsv`, `memory_facts.statement_tsv` | top 50 per source | PG `to_tsquery('simple', ...)` over normalized terms, AND then OR fallback |
| **Vector** | `memory_facts.embedding`, `entities.embedding`, skills/procedures | top 50 | cosine; **pre-filter tenant/user**; HNSW `ef_search` tunable |
| **Graph** | fact/entity 1–2 hops | top 30 | recursive CTE; expand only from candidates that passed the tenant filter |

Without an embedding API: drop vector, use FTS + graph, log `degraded=no_embedding`.

### 4.3 Merge

1. **RRF** (Reciprocal Rank Fusion), `k=60`: `score = Σ 1/(k + rank_i)`.
2. **Temporal filter:** by default only facts with `valid_to IS NULL AND tx_to IS NULL`; if the query carries time, filter by `valid_from/to`.
3. **MMR** (λ=0.7) to reduce content duplication.
4. **Rerank** (P2): cross-encoder top-20 → 8; p95 60–150ms; if it exceeds the latency budget, skip rerank and use RRF.
   - **Bounded excerpt.** The reranker scores at most `retrieval.rerank.max_doc_chars` characters of each candidate (default 240, allowed 64–2000), not the whole text. Cross-encoder cost grows with the tokens of every (query, document) pair, and one long conversation turn can exceed the server's batch size and fail the whole call. The excerpt is the window of whole words that holds the most distinct query terms (then the most occurrences, then the earliest), so a long turn is scored on the part that matches the query; text within the bound is sent unchanged. Items keep their full content: only what the reranker reads is bounded. Measured on the local `bge-reranker-v2-m3` Q8_0 (20 LongMemEval turns, ~850 chars each): p95 319 ms full text, 129–144 ms at 240 characters ([phase-06-rerank-hot-path.md](reports/phase-06-rerank-hot-path.md)).
   - **Degrade semantics.** A call that should run and does not (no rerank profile, a model error, the `timeout_ms` deadline, a malformed score list) returns the fused MMR order and reports `rerank_disabled`; it never retries or fails the recall. An empty fused list is not a degradation: nothing is sent and no code is reported.
5. **Pack:** select by budget, keep kind diversity, prefer recent/high-confidence facts.

The query is embedded **once per recall**: the fused retrieval (vector source) and the skill/procedure registry share one request-scoped memo over the C5-wrapped embedder, so a recall that renders context makes one provider call for the query, not one per consumer. A failure is shared too, so a timed-out query embedding is not retried by the second consumer.

### 4.4 Filter

`filters`:

```json
{
  "kinds": ["fact", "profile", "skill", "procedure"],
  "agent_id": "my-agent",
  "session_id": null,
  "valid_at": "2026-11-03T00:00:00Z",
  "min_confidence": 0.5,
  "tags": ["billing"]
}
```

Filters must be applied **before** ANN/BM25 where possible; do not post-filter the whole index.

### 4.5 Result

Each item:

```json
{
  "id": "uuid",
  "kind": "fact",
  "content": "User prefers Vietnamese for docs.",
  "score": 0.87,
  "confidence": 0.9,
  "valid_from": "2026-11-01T...",
  "valid_to": null,
  "provenance": {"event_ids": ["..."]},
  "tokens": 18
}
```

`provenance.event_ids` is mandatory; without it, trace/forget cannot be exact.

---

## 5. Cache fabric C1–C6

| ID | Cache | Key | Invalidate | Hit target | Where |
|---|---|---|---|---|---|
| **C1** | Provider prefix | prefix bytes | provider TTL 5–60' | ≥ 60% input tokens | Provider |
| **C2** | Cold render `[2]–[4]` | `t:{tenant}:u:{user}:p:{purpose}:ce:{epoch_cold}:sel:{selected_skill_and_procedure_ids}:b:{budget}:pv:{policy_version}` | `epoch_cold++`, policy change | ≥ 90% | Redis + bbolt/LMDB |
| **C3** | Retrieval | `t:{tenant}:u:{user}:sk:{scope_key}:qh:{query_hash}:iv:{index_version}:f:{filters}:pv:{policy_version}` | `index_version`, `epoch_hot`, policy change, TTL 10' | 30–50% | Redis |
| **C4** | Extraction | `t:{tenant}:u:{user}:m:{model}:prv:{prompt_version}:ch:{content_hash}` | `epoch_hot` | 40–70% | Redis |
| **C5** | Embedding | `t:{tenant}:e:{model}:d:{dim}:r:{query\|doc}:pv:{prefix_ver}:g:{index_version}:ch:{hash(final_input)}` | `index_version`, model/width/prefix change | ≥ 85% | Redis |
| **C6** | Semantic Q&A | `t:{tenant}:u:{user}:a:{agent}:sk:{scope_key}:c6:qh:{query_hash}:iv:{index_version}:f:{filters_hash}:pv:{policy_version}` | `epoch_hot`, policy/procedure version, TTL 30' | limited | Redis/LRU |

### 5.1 Two epochs

```text
users.epoch_cold  ++ when profile/skill/procedure changes
users.epoch_hot   ++ on a new fact, new session, forget
```

- **C2** depends only on `epoch_cold`, `policy_version` and the skills and procedure selected for the query → lives for hours/days.
- **C3** depends on `epoch_hot` + `policy_version`; **check the epoch on read**: if it differs from write time → miss. No bulk deletion needed.
- **C4** is content-addressed but not immutable: extraction tiers 2–3 compare a window against the live fact set, so an entry written before a fact was accepted or forgotten would suppress the wrong candidate. Its envelope carries `epoch_hot` for that reason. The content hash is the exact window text, so an overlapping window after a restart recomputes only what changed.
- **C6** carries `epoch_hot` in the envelope and the user in the key; a forget bumps the epoch and drops the tenant prefix, so a forgotten fact cannot be replayed from the semantic layer.
- `policy_version` is the canonical hash of the memory policy (Q18); a policy change makes C2/C3/C6 miss, no manual flush needed. When a project policy applies, the version is the combined hash of the tenant policy and the narrowed project policy, so a project policy change invalidates exactly that project's keys.
- `scope_key` in C3/C6 is the project key from the request (`prj_` + 16 hex, empty for a workspace-less call). It is part of the key because project facts differ per key; two projects in the same tenant must not share a cached result.
- The resolver itself is bounded (1024 entries, LRU with TTL): a long-lived hub cannot accumulate one cache entry per project forever.
- **Never cache the render of block `[7]`.** It is only a few hundred tokens already available from C3.

### 5.2 Guarding against cache failures

| Failure | Mitigation |
|---|---|
| Stampede | `singleflight` per key; TTL jitter ±10% |
| Stale memory | `epoch_hot` in C3; tombstone check before pack |
| Cross-tenant | Every key carries `t:{tenant}` and, from P1, `u:{user}`; the 10k test asserts zero leaks |
| Cache tool result | **Absolutely forbidden**; cache only read data |
| Semantic cache wrong tool | C6 stores recall results only (ids, snippets, provenance), never model answers, and only for tenants opting into `retrieval.c6.enabled` |

### 5.3 Driver fallback

```text
redis → bbolt/LMDB → in-process LRU → no cache
```

- No Redis: C3 hits in-process, TTL ~30 s; C4/C5 LRU 50k; C2 uses bbolt.
- Redis is a design slot: no driver exists yet and `ONEMEM_CACHE_DRIVER=redis` is refused at startup.
- No driver: run without cache, log `cache=off`; do not panic.
- PG-only must still meet the hit target; Redis only adds speed.

### 5.4 Prewarm

`session_start(source=resume|startup)` → load C2 for `(user, purpose)` + C3 for the 3 most recent queries of the previous session. Cost: one DB query; benefit: the first turn is not cold.

---

## 6. Compaction

### 6.1 When

- The client reports `compaction/pre` and `compaction/post` around its own compaction.
- The hub calls it itself when history exceeds the budget (P1), or the client calls `/v1/compact`.
- `target_tokens` comes from the client or the policy.
- `compaction.mode=host` in P0: `trigger_tokens`/`target_tokens` are **advisory**, Claude decides when to compact; `mode=off` disables it; `mode=hub` is left to P1.
- Policy lives in `onemem.json` (local) or `tenant_policies` (server), not sent with the request (Q18).

### 6.2 How

```text
read old summary + event range
  → generate a new summary generation (LLM or P0 heuristic)
  → write compaction.pre (if the host has not written it)
  → write compaction.post {summary, source_event_ids, generation}
  → epoch_cold++ (summary changed)
  → do not delete the original events
```

- Summary is **append-only by generation**: `summary_gen_1`, `summary_gen_2`…
- Block `[5]` uses the latest generation; block `[6]` is still the history after the compact milestone.
- If a host compact is not lossless, the client writes `extra.host.lossy=true`; the hub does not pretend it has everything.

### 6.3 What not to do

- Do not edit an old summary in place.
- Do not put a new summary into `[1]–[4]`.
- Do not delete events to "save space" — the journal is the rebuild source.

---

## 7. Measuring prefix cache

**P0 regression test:**

1. Build a synthetic 20-turn session, same system/profile, facts change every turn.
2. Run it through a real provider or a proxy that measures `cached_tokens`.
3. `prefix_cache_ratio = cached_tokens / input_tokens`.
4. Assert `≥ 0.60`; if lower, check block order and volatile elements placed too early.

**Do not replace it with a dashboard** — this is a CI-failing test. Without a provider key, use the proxy/prefix-stability test (hash the prefix across turns) and state clearly that it is a proxy, not real numbers.

---

## 8. Performance

`recall` budget p95 ≤ 100ms (excluding LLM rewrite):

| Step | p50 | p95 |
|---|---|---|
| FTS | 2–5ms | 8–15ms |
| ANN 1M/1536d | 5–12ms | 20ms |
| Graph 1–2 hops | 5–10ms | 20ms |
| RRF/temporal/MMR | 1ms | 2ms |
| Rerank 20→8 | 15–30ms | 60–150ms |
| Pack | 1ms | 1ms |

Rerank dominates; it is enabled only in P2. If p95 exceeds 100ms, remove rerank from the hot path or use C3.

---

## 9. Degradation

| Missing | Behavior |
|---|---|
| Redis | C3 TTL ~30s; C2 bbolt; log `cache=degraded` |
| Embedding API | FTS + graph; `degraded=no_embedding` |
| Rerank model | RRF top-k; do not fail the request |
| LLM extractor | Events are still written; candidates lag; `hub stats` backlog |
| Provider cache | Out of our control; still measure prefix shape; C2 compensates |

---

## 10. P0 / P1 / P2

| Item | P0 | P1 | P2 |
|---|---|---|---|
| Block order | ✅ fixed | ✅ | ✅ |
| C2 cold render | skeleton | full | full |
| C3 retrieval | ❌ (interface) | full | full |
| C4/C5 | skeleton | full | full |
| FTS + vector | lexical AND→OR fallback, no vector | full | + graph/RRF/MMR |
| Rerank | ❌ | ❌ | ✅ opt-in, RRF fallback |
| Query rewrite | ❌ | ❌ | ✅ opt-in, own budget |
| C6 semantic recall cache | ❌ | ❌ | ✅ opt-in, per user |
| Compact append-only | ✅ schema/event | ✅ | ✅ |
| Prefix test | ✅ 20 turns | ✅ | ✅ |
| Prewarm | ❌ | ✅ | ✅ |

---

## 11. Related

- [memory-model.md](memory-model.md) — the data that is retrieved.
- [api.md](api.md) — request/response of `/v1/recall`, `/v1/compact`.
- [architecture.md](architecture.md) — the overall flow.
