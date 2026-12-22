# OneMem architecture

**Status:** P0 shipped; P1 in delivery · **Scope:** core + generic client surface (HTTP, Go/Python SDK, MCP) + 3 identity modes (P0 Mode MVP) · **Canonical decisions:** Q1–Q19 (internal decision log)

---

## 1. Architectural goals

OneMem is a **framework-neutral, self-hosted external memory layer** for AI agents. It is not an agent runtime, not an identity provider, not a SaaS.

Three architectural questions must be answered correctly:

1. **How does any agent, framework or harness plug in without host-specific code?**
   → One `Event` v1 contract plus plain-message `POST /v1/memories`; clients only report what happened, all memory logic is in the hub.
2. **How does memory not break the prompt cache?**
   → Fixed block order, volatile parts at the end, C1–C6 caches with their own key/epoch.
3. **How does one deployment serve many users without leakage?**
   → `tenant_id` from the token, RLS in PostgreSQL, cache key carries tenant and database.

---

## 2. Architectural invariants

| # | Invariant | Consequence |
|---|---|---|
| A1 | **Event is the only input** | No per-host endpoint; everything else is a projection from events + source stores |
| A2 | **Append-only journal** | Events immutable; edit = new event with `caused_by`; delete = tombstone + rebuild |
| A3 | **Five stores, not one** | Episode log, temporal graph, profile document, skill registry, procedure registry |
| A4 | **Cache-first** | C1–C6 have their own key scheme; blocks `[1]–[6]` stable, `[7]` facts at the end |
| A5 | **Tenant from token** | Do not trust `X-Tenant-Id`; body only cross-checks; PG RLS `FORCE` |
| A6 | **No host-specific code** | Clients use HTTP, the SDKs or MCP; the hub never branches on which agent is calling |
| A7 | **Controlled degradation** | Missing Redis/embedding API still runs, slower/less accurate, logs clearly |
| A8 | **No control plane** | No phone-home, no telemetry by default, no SaaS billing/SLA |

---

## 3. Context diagram

```mermaid
flowchart LR
  subgraph Clients["Any agent, framework or harness"]
    HTTP["HTTP client<br/>/v1/memories, /v1/events"]
    SDK["Go / Python SDK<br/>retain, recall, forget"]
    MCP["MCP host<br/>onemem mcp (stdio)"]
  end

  subgraph Hub["OneMem server"]
    API["HTTP API<br/>/v1/events, /v1/recall<br/>/v1/forget, /v1/compact"]
    AUTH["Auth<br/>embedded | federated | hub-managed"]
    EV["Event ingest<br/>validate + seq + idempotency"]
    J["Journal<br/>append-only"]
    PR["Projection<br/>extract + consolidate"]
    ST["Stores<br/>episode / fact / profile<br/>skill / procedure"]
    RT["Retrieval<br/>FTS + vector + graph + RRF"]
    AS["Context assembly<br/>block order + budget"]
    CA["Cache fabric C1–C6"]
  end

  subgraph Data["Client infrastructure"]
    PG[("PostgreSQL 16<br/>pgvector + RLS")]
    RD[("Redis<br/>optional")]
    LLM["LLM / embedding API<br/>client key"]
  end

  HTTP -->|"HTTPS + Bearer"| API
  SDK -->|"HTTPS + Bearer"| API
  MCP -->|"HTTPS + Bearer"| API
  API --> AUTH
  AUTH --> EV
  EV --> J
  J --> PR
  PR --> ST
  ST --> RT
  RT --> AS
  AS --> CA
  API --> RT
  J --> PG
  ST --> PG
  CA --> RD
  PR --> LLM
  RT --> LLM
```

**Notes:**

- A client calls the hub directly (HTTP, SDK, MCP); there is no in-process hub. Buffering during an outage is the client's choice.
- The hub does not call an LLM on the recall hot path (except rerank/rewrite if enabled; not required in P0).
- Redis is an accelerator, not a requirement; PG-only must meet the hit target.

---

## 4. Blocks and responsibilities

| Block | Responsibility | Does not | Phase |
|---|---|---|---|
| **Client** (any agent) | Send messages or `Event`s; recall; forget | No extract, no store write, no memory decisions | Any time; no hub change needed |
| **HTTP API** | Validate request, auth, scope, idempotency, return result | No deep business logic | P0 |
| **Auth** | Resolve `tenant_id`/`user_id` from JWT/API key; JIT; `SET LOCAL` | Does not manage client login/membership | P0 |
| **Policy** | Validate `onemem.json`/`tenant_policies`; compute `policy_version`; cap request | Does not let clients send policy; does not raise budget on its own | P0 |
| **Event ingest** | Validate envelope, `seq`, `event_id`, write journal, emit projection job | Does not modify already-written events | P0 |
| **Journal** | Store events by `(tenant, session, seq)`; replay; redaction | Is not the source of truth for fact/profile | P0 |
| **Extractor** | Turn an event window → candidate fact/profile/decision | Does not auto-promote procedures; does not block the write path | P2 (P0 skeleton only) |
| **Consolidator** | Dedupe, contradiction, supersession, confidence, decay | Does not delete events | P2 |
| **Stores** | 5 stores + index/FTS/vector | No schema mixing between stores | P0 schema, P2 full |
| **Retrieval** | FTS + vector + graph + RRF + temporal + MMR + rerank | No LLM rewrite on the hot path | P0 skeleton, P2 full |
| **Context assembly** | Choose blocks, budget, render, C2 cache, pack provenance | Does not cache block `[7]` | P0 skeleton, P1 full |
| **Cache fabric** | C1–C6 driver chain, epoch, single-flight | Does not cache tool results/side effects | P0 C2/C4/C5 |
| **Governance** | `forget`, export, audit, privacy, retention | Does not replace the client's handling of PII policy | P0 forget + local export |
| **Observability** | JSON logs, metrics, redacted trace, `hub stats` | Does not send memory content out | P0 |
| **CLI** | `serve`, `migrate`, `doctor`, `tenant`, `user`, `token`, `policy`, `export` | No admin HTTP in P0 | P0 |
| **Go SDK** | HTTP client (`pkg/onemem`) | No store access, no logic fork | P1 |

---

## 5. Write flow (write path)

```mermaid
sequenceDiagram
  participant C as Client (any agent)
  participant API as Hub API
  participant AU as Auth
  participant E as Event ingest
  participant J as Journal
  participant Q as Projection queue
  C->>API: POST /v1/memories (messages) or /v1/events (batch)
  API->>AU: verify token
  AU-->>API: tenant/user/scope
  API->>E: validate envelope
  E->>J: INSERT ... ON CONFLICT DO NOTHING
  J-->>E: accepted / duplicate / seq_conflict
  E->>Q: enqueue projection (async)
  API-->>C: 200 accepted/duplicates/rejected
```

**Rules:**

- The hub has no knowledge of any particular client. A client that must not lose turns during an outage buffers and resends; `event_id` makes resending safe ([client-contract.md](client-contract.md)).
- Batch of at most 500 events/request (proposed; finalized in plan), each event already has an `event_id`.
- Duplicate `event_id` → no write, return `duplicate: true`; same `seq` with a different id → `seq_conflict` (409), the client must reconcile.
- Projection is async; the write path does not wait for extract/consolidate.
- If the hub is down: the client retries with backoff (the SDKs do); recall is fail-open, so the agent answers without memory.

---

## 6. Read flow (recall path)

```mermaid
sequenceDiagram
  participant C as Client/agent
  participant API as Hub API
  participant AU as Auth
  participant R as Retrieval
  participant CA as Cache
  participant AS as Assembly
  C->>API: POST /v1/recall
  API->>AU: verify + scope
  AU-->>API: tenant/user/agent
  API->>CA: C3 lookup (query_hash, index_version, epoch_hot)
  alt C3 hit
    CA-->>API: items
  else C3 miss
    API->>R: FTS + vector + graph
    R->>R: RRF + temporal + MMR + rerank
    R-->>API: ranked items + provenance
    API->>CA: C3 set (TTL 10m, epoch_hot)
  end
  API->>AS: pack by budget + block order
  AS->>CA: C2 cold render lookup
  AS-->>API: blocks + token counts
  API-->>C: items + rendered context + provenance
```

**P0 hot path:** auth → C3 → retrieval skeleton → pack; no LLM rewrite.
**P1:** C2 cold render, prewarm, compact; **P2:** rerank, full graph expansion.

---

## 7. Compaction and forget flow

### 7.1 Compaction

```mermaid
sequenceDiagram
  participant H as Host/Hub
  participant API as API
  participant J as Journal
  participant C as Cache
  H->>API: POST /v1/compact {session_id, target_tokens}
  API->>J: read event range + old summary
  API->>API: produce new summary generation
  API->>J: write compaction(pre) + compaction(post)
  API->>C: epoch_cold++ (summary changed)
  API-->>H: summary + generation + event range
```

- Summaries are **append-only by generation** (`summary_gen_1`, `summary_gen_2`…), not edited in place.
- `compaction.pre` and `compaction.post` are events; post carries the summary + `source_event_ids`.
- Original events are not deleted; compaction only changes the part that is injected.

### 7.2 Forget

```mermaid
sequenceDiagram
  participant C as Client
  participant API as API
  participant J as Journal
  participant S as Stores
  participant K as Cache
  C->>API: POST /v1/forget {selector}
  API->>J: tombstone event(s)
  API->>S: soft-delete fact/profile/skill/procedure
  API->>K: epoch_hot++ / purge tenant keys
  API-->>C: receipt {tombstones, affected, purge_pending}
```

- Original events remain but `content` is redacted; facts carry `valid_to`/`tx_to`; the audit records the reason.
- Cache purge is async; the response returns `purge_pending` if it is not done yet.
- Old backups are not deleted automatically — stated in [security.md](security.md) §7.

---

## 8. Module boundaries (Go)

```text
cmd/onemem/        main
internal/
  domain/          entities, errors, pure rules; event, policy, identity, llm ports
  usecase/         assemble, retrieve, memory, extract, consolidate, embedding, export
  adapter/         httpserver, mcp, auth, postgres (+ migrate), cache, modelclient, doctor, stats
  platform/        config, crypto, metrics, tracing, version
  app/             composition root: picks adapters, starts workers, serves
  cli/             cobra commands
  testkit/         store contract suite, PostgreSQL test databases
pkg/onemem/        Go SDK: HTTP client
sdk/python/        Python SDK: HTTP client
```

**Dependency rules**, enforced by `internal/architecture_test.go`:

| Layer | May import |
|---|---|
| `domain` | `domain` |
| `usecase` | `usecase`, `domain`, `platform/tracing` |
| `platform` | `platform`, `domain` |
| `adapter` | `adapter`, `usecase`, `domain`, `platform`; `httpserver` never imports `postgres` |
| `app` | everything except `cli` |
| `cli` | everything |

- A use case declares the store methods it needs as a small interface next to its code. `adapter/postgres` implements them all; `testkit/storetest` holds the full contract and its test suite.
- A model is a port in `domain/llm`; `adapter/modelclient` is the OpenAI-compatible implementation.
- Clients (SDKs, MCP) talk HTTP and never open the store.

---

## 9. Deployment (summary; details in operations)

| Topology | Backend | Mode | When to use |
|---|---|---|---|
| Local/desktop | PG + pgvector (local or Docker) | `embedded` | One user, a local agent or desktop app |
| 1 VM + Docker Compose + PG | PG + pgvector | `federated` or `hub-managed` | Default self-host, 3 server modes |
| 1 VM + binary + managed PG | PG | all 3 server modes | Do not want Docker |
| K8s + managed PG | PG | federated/hub-managed | Many replicas/tenants; not needed in P0 |
| 1 VM/tenant appliance | PG | embedded/federated | Air-gapped, physical isolation |

**All 3 modes use PostgreSQL + pgvector** (2026-12-22, supersedes Q17). One process runs only one `ONEMEM_AUTH_MODE`.

---

## 10. Failure modes and degradation

| Failure | Behavior | Data lost? | Note |
|---|---|---|---|
| Hub down | Client retries; events it does not buffer are lost | Client's choice | Recall fails open; the agent answers without memory |
| PG down | API 503; ingest fails; recall fails | Client's choice (retry) | `/readyz` fails; there is no fallback store |
| Redis down | C3 TTL drops ~30 s; C2 uses bbolt/LRU | No | Log `cache=degraded` |
| Embedding API down | Recall uses FTS; extract stops | No | `degraded=true`; does not block turns |
| Extractor down | New facts delayed; events still written | No | Queue backlog; `hub stats` |
| JWKS unreachable | Auth fail-closed | No | JWKS cache; `readyz` degrades |
| Disk full | Ingest fails; spool retains | No | Doctor warns; events are not deleted |

---

## 11. Architectural non-goals

- No control plane, billing, commercial quota, SLA/DPA.
- No admin UI/HTTP in P0; local CLI.
- No multi-modal, no fine-tuning, no replacing the vector DB/search engine.
- No host-specific adapters: integration goes through the generic client contract.
- No automatic procedure promotion in P0 (Q15).
- No second storage engine next to PostgreSQL (2026-12-22).

---

## 12. Known gaps

The five gaps this section used to list are closed in code: `skills`/`procedures`
carry `agent_ids`, `domains`, `guards` and the `shadow` status; `episodes`,
`decisions` and `lessons` are projections; facts carry `scope_key`; and
`docs/openapi.yaml` is checked by a drift test. What remains open:

| Gap | Impact | Resolution |
|---|---|---|
| No adapter sends `scope_key` | Project-scoped facts are reachable through the API but not from a host | Adapters set it when a host exposes a project root |
| Hub-mode `/v1/compact` runs the LLM summary inline | A slow model holds the request until its timeout (20 s default) and then degrades to the heuristic | A background job or 202 response is not implemented |

---

## 13. Related documents

- Data and lifecycle: [memory-model.md](memory-model.md)
- Prompt/cache/retrieval: [context-pipeline.md](context-pipeline.md)
- HTTP contract: [api.md](api.md)
- Operations: [operations.md](operations.md)
- Security: [security.md](security.md)
- Testing: [testing.md](testing.md)
