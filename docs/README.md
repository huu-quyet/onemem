# OneMem — Technical documentation

**Status:** P0 shipped (code + tests, exit gate met) · **Date:** 2026-11-04
**Language:** English is the canonical language in the repository; translations are produced at release time.

This is the entry point for the OneMem **technical solution**. Product framing, decision records, and the roadmap live in the internal docs tree; the files below go into implementation detail.

---

## 1. Documentation map

| Document | Answers | Audience | Phase |
|---|---|---|---|
| [assets/architecture.svg](assets/architecture.svg) | What the blocks are, how they talk, where the boundaries sit | Engineer, reviewer | P0 |
| [assets/data-flow.svg](assets/data-flow.svg) | One write and one recall, step by step | Adapter, backend | P0 |
| [architecture.md](architecture.md) | What the system is made of, how the parts talk, where the boundary is | Engineer, reviewer | P0 |
| [memory-model.md](memory-model.md) | What the five stores + journal hold, how they relate, how extract/consolidate/forget work | Backend, data | P0 |
| [context-pipeline.md](context-pipeline.md) | What a recall pass goes through, how the prompt is assembled, how C1–C6 cache | Backend, AI engineer | P0–P2 |
| [api.md](api.md) | HTTP API v1: endpoints, auth, request/response, errors, idempotency | Client, QA | P0 |
| [identity-modes.md](identity-modes.md) | The 3 modes `embedded`/`federated`/`hub-managed`, JWT/JIT, API keys, CLI, topology | Backend, operator | P0 |
| [event-envelope.md](event-envelope.md) | The 8 event kinds, fields, validation, idempotency, privacy | Client, backend | P0 |
| [client-contract.md](client-contract.md) | How any agent, framework or harness plugs in: retain / recall / forget, identity, idempotency, failures | Client | P0 |
| [0001_init.sql](../internal/adapter/postgres/migrate/sql/0001_init.sql) | PostgreSQL 16 + pgvector + RLS DDL | Backend, DBA | P0 |
| [configuration.md](configuration.md) | Process config, `onemem.json`, `tenant_policies`, SDK, export | Engineer, operator | P0 |
| [operations.md](operations.md) | Deploy, config, migrate, backup/restore, doctor, runbook, capacity | Operator, SRE | P0 |
| [local-dev-models.md](local-dev-models.md) | Model endpoints (LLM, embedding, rerank), local servers, `embed init/backfill/status`, `models check` | Engineer | P1 |
| [sdk.md](sdk.md) | Go and Python SDKs: retain, recall, forget, retry and error classes | Engineer | P1 |
| [changelog.md](changelog.md) | Release notes | Everyone | P1 |
| [security.md](security.md) | Threat model, tenant isolation, secrets/PII, audit, incident | Security, backend | P0 |
| [testing.md](testing.md) | Test pyramid, fixtures/conformance, benchmarks, CI gate, acceptance | QA, backend | P0–P4 |
| [tech-stack.md](tech-stack.md) | Language, libraries, settled choices, rationale | Engineer | P0 |
| [roadmap.md](roadmap.md) | What ships in P0–P4, the trigger behind every deferred item, non-goals | Everyone | living |
| [reports/](reports/) | Measured evidence behind each acceptance claim | Reviewer, operator | living |

The **canonical** decision record is Q1–Q19 in the internal decision log. Its SQLite parts (Q11, Q17, Q19) were superseded on 2026-12-22 by the PostgreSQL-only decision ([tech-stack.md](tech-stack.md) §3). Where a technical doc conflicts with a decision, the decision wins; fix the doc, not the decision history.

---

## 2. Reading paths by role

**New engineer, day one:**
1. Product overview (internal) §1–§6 — problem, scope, success measures.
2. [architecture.md](architecture.md) — the whole picture.
3. [memory-model.md](memory-model.md) — data and lifecycle.
4. [event-envelope.md](event-envelope.md) — the input contract.
5. [api.md](api.md) — the client surface.

**Before writing the first line of P0 code:**
1. [event-envelope.md](event-envelope.md) + [schemas/event-v1.schema.json](schemas/event-v1.schema.json).
2. [0001_init.sql](../internal/adapter/postgres/migrate/sql/0001_init.sql), the whole schema in one file.
3. [identity-modes.md](identity-modes.md) §5–§12.
4. [context-pipeline.md](context-pipeline.md) §2–§7.
5. [testing.md](testing.md) §4–§7.

**Operator/self-host:**
1. [operations.md](operations.md) §2–§6.
2. [identity-modes.md](identity-modes.md) §4.5, §11.
3. [security.md](security.md) §6–§9.

**Reviewer/architect:**
1. [architecture.md](architecture.md) §2–§8.
2. [context-pipeline.md](context-pipeline.md) §3–§8.
3. [security.md](security.md) §3–§8.

---

## 3. P0 invariants (read once, remember forever)

1. **One input contract:** every host emits `Event` v1; an adapter writes no store and calls no memory LLM (Q12).
2. **Append-only journal:** a recorded event is immutable; edit = new event; delete = tombstone + rebuild (Q12/Q15).
3. **Five stores:** episode log (events), temporal graph (facts), profile document, skill registry, procedure registry. Never collapsed into one vector store.
4. **Cache-first:** the block order `[1]–[8]` is fixed; `prefix_cache_ratio ≥ 0.60` is a P0 regression test.
5. **Tenant from the token, not from a header:** every business table carries `tenant_id` (except `index_meta`/`schema_migrations`); PostgreSQL uses `FORCE` RLS.
6. **One backend:** all 3 modes, including local `embedded`, use PostgreSQL + pgvector (decided 2026-12-22; supersedes Q11/Q17/Q19 on SQLite).
7. **No control plane, no phone-home, no SaaS:** the client owns infrastructure, LLM keys, backups, and PII policy (Q7).
8. **No SLO promise:** publish ceilings per profile plus a benchmark matrix; `hub doctor` warns when a ceiling is exceeded.
9. **Policy does not travel with the request:** process config comes from env/flags; memory policy is local in `onemem.json`, server-side in `tenant_policies`; a client may only narrow budget/filters (Q18).

---

## 4. Document status

| Documents | Status | Notes |
|---|---|---|
| architecture, memory-model, context-pipeline, api, configuration, operations, security, testing | **v1 — P0 shipped** | Exit gate met on 2026-11-04 ([reports/p0-exit-gate.md](reports/p0-exit-gate.md)); P1 scope in [roadmap.md](roadmap.md) |
| event-envelope, client-contract, PG schema, fixtures | **v1 — frozen for P0** | Validated; a breaking change ⇒ schema v2 |
| identity-modes, tech-stack | **v1 — P0** | Q14/Q16/Q17/Q18; I1–I5 and T1–T7 settled |

---

## 5. Writing conventions

- **English.** Technical terms stay as they are (event, recall, RLS, prefix cache); identifiers are never translated.
- Every performance number states **what it was measured on**; a hypothesis is never dressed up as a measurement.
- When a detail is not settled, mark it `🟡` and say how it will be settled; do not pretend it is closed.
- Link to the canonical file instead of copying long tables or lists.
- This document does **not** replace DDL, JSON Schema, or code; when they disagree, the machine-readable file (DDL/schema) owns the data shape.
- Diagrams live in [assets/](assets/) as SVG with a PNG fallback, drawn in the brand palette. `architecture.svg` still draws a SQLite store; it was removed on 2026-12-22.

---

## 6. Open questions

No open architecture or tech-stack decisions remain. What is left is **implementation detail**, tracked in:

- [identity-modes.md](identity-modes.md) §14 — I1–I5 settled; no open item.
- [tech-stack.md](tech-stack.md) §3 — T1–T7 settled; `⏸` marks deliberate deferral only.

No item blocks the P0 plan.
