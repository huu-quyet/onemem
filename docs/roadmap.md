# Roadmap

**Status:** v0.0.1 P0 shipped; P1 in delivery. Last updated 2026-12-22 (PostgreSQL is the only storage engine).

This file is the single source of truth for what ships when. Other docs label
work `P0`–`P4`; if a label here and a label there disagree, this file wins and
the other doc is a bug.

The P1 scope is defined by the eleven phases in
`plans/261104-0947-OneMem-complete/` and is tracked by its phase files, not by
this summary. Measured evidence lives in `docs/reports/` and is linked from the
table below; `plans/` is working state and is not shipped.

## Tiers

| Tier | Meaning |
|---|---|
| **P0** | Shipped and verified in v0.0.1. Evidence: [`docs/reports/p0-exit-gate.md`](reports/p0-exit-gate.md). |
| **P1** | Committed next release. Every item is owned by a phase of the current plan. A P1 item without a phase is a planning bug. |
| **P2** | Triggered hardening. Work starts only when its measurement crosses the stated trigger; the decision is recorded in this file. |
| **P3** | Deferred ecosystem work. Not required by any contract; picked up on demand. |
| **P4** | Not planned. Listed under Non-goals so nobody re-litigates it by accident. |

## P1 — committed

| Phase | Ships | Proof |
|---|---|---|
| 1. Close P0 | `session_end` via the real hook path, cache measurement per provider, this roadmap, docs reconciled | `docs/reports/cache-live-2026-11-04.md` |
| 2. Evaluation harness | `tools/memeval` (LongMemEval, LoCoMo, MemoryAgentBench + hand-written sets), perf gates, doctor ceilings, nightly | `docs/reports/eval-*-baseline-p0.json` |
| 3. Model client and embeddings | `internal/adapter/modelclient`, embedding worker/backfill, `onemem embed init|backfill|status`, `onemem models check`, local Unsloth/llama-server profile, migration 0006 | `docs/reports/localmodel-spike-*.md` |
| 4. Retrieval v2 | source fusion (RRF), FTS event search, fact vectors, C2/C3, compaction modes `hub`/`truncate`, semantic forget contract, migration 0007 | `docs/reports/phase-04-retrieval-v2.md` |
| 5. Extract and consolidate | three-tier extraction, background consolidation with leases and budget, candidate approval, migration 0008 | `docs/reports/phase-05-extract-consolidate.md`, `docs/reports/m5-local-judge-2026-11-13-extract-v2.md` |
| 6. Rerank and hot path | local rerank, optional query rewrite, C6, `rerank_disabled` degradation | `docs/reports/phase-06-rerank-hot-path.md` |
| 7. Memory model completion | `scope_key`/project scope, project policy layer, decision register, `/v1/profile`, semantic forget, retention purge, migration 0009 | `docs/reports/phase-07-memory-model.md` |
| 8. Skills and procedures | shadow status, guards, episodes, top-1 procedure / top-2 skills in C2, promotion gate, migration 0010 | `docs/reports/eval-2026-11-13-skill-procedure-judge-local.md` |
| 9. Security and identity | rate limits, key rotation, JWKS rotation, JIT allowlist, multi-IdP, tenant rename, SCIM Users, service principals, DB roles, audit hash chain, migration 0011 | `docs/reports/phase-09-security-and-identity.md` |
| 10. SDK and adapters | Go and Python SDKs, MCP server, Codex and Pi adapters, `/v1/export` user filter, adapter conformance | `docs/reports/phase-10-sdk-and-adapters.md` |
| 11. Ops and release | metrics, tracing, full nightly, restore drill, release build, final acceptance | `docs/reports/final-acceptance.md` |

Phases 1–11 have shipped; every phase box is ticked and the known limits are listed in [reports/final-acceptance.md](reports/final-acceptance.md). The P0 matrix is re-verified with commands in
`docs/testing.md` §16; the model client, embedding worker and migration 0006
landed in `e54f987`; the evaluation harness and the P0 lexical baseline
on SQLite (historical; removed 2026-12-22) are in `docs/reports/eval-2026-11-04-p0-baseline.json` (the files named
`eval-2026-11-04-baseline-p0*.json` were measured on post-P0 fused code and are
marked as mislabelled; the PostgreSQL P0 lexical baseline is
`docs/reports/eval-2026-11-11-baseline-p0-pg.md`); retrieval v2 (M1 94 % → 100 %,
p95 1.7 ms hit / 10.1 ms miss) is in `docs/reports/phase-04-retrieval-v2.md`;
the security controls are in `docs/reports/phase-09-security-and-identity.md`
with migration `0007_security_hardening.sql`. The local-GPU half of phase 3 was
measured on an RTX 4060 8 GB through the llama.cpp server bundled with Unsloth:
embedding, chat and co-residency in `docs/reports/localmodel-spike-2026-11-11.md`,
the chat half, vi/en quality and rerank in
`docs/reports/localmodel-spike-2026-11-13.md` (the 2026-11-04 report predates
that runtime and records only the client and stub tests).

Migration numbers moved relative to the plan because phases landed in a
different order than the plan assumed: `0007` is security hardening, `0008`
retrieval, `0009` event redaction. The plan's later numbers (0008–0011) are
therefore indicative, not literal; the ledger stays contiguous and the
`migrate` runner enforces it.

Items already present in prose elsewhere as "P1" map onto those phases:

- Rate limiting, JIT allowlist, multi-IdP linking, tenant rename, service
  principals, embedded→federated migration (its CLI, `tenant import`, was removed with
  SQLite on 2026-12-22), read-only DB role, audit chain → phase 9.
- `/v1/profile`, decision register, project scope and per-project policy,
  semantic `forget.query`, `forget.before`, retention TTL → phase 7.
- C3 lookup, C2 cold render and prewarm, `compaction.mode=hub`, `truncate`,
  FTS event search, vector search → phase 4.
- Go/Python SDKs, MCP → phase 10. The Codex/Pi/LangGraph adapters shipped in phase 10 were removed on 2026-12-17 in favour of the generic client surface ([client-contract.md](client-contract.md), [report](reports/generic-memory-and-hindsight-ontology-comparison-2026-12-17.md)).
- OpenTelemetry, metrics, release build → phase 11.
- Skill review before activation, `guards`, shadow status → phase 8.
- Self-hosted embedding and extractor → phases 3 and 5.

## P2 — triggered

None of these are scheduled. Each starts only when its trigger is observed with
numbers from `docs/reports/`, and the outcome is recorded in the last column.

| Item | Trigger | Evaluated in | Decision |
|---|---|---|---|
| Redis driver for C3/C4/C5 | Postgres-only misses the C3 hit target, or a profile shows cache is the bottleneck | phase 11 | **not activated.** No trigger observed: `TestPerfRecall` on PostgreSQL 16 (Docker, Windows 11, one run, 2026-12-22) measured sequential p95 31.8 ms and concurrent p95 122.3 ms (ceilings 100 ms and 150 ms). Historical, on SQLite (removed 2026-12-22): 21 ms and 53 ms, 2026-11-06. The C3 hit rate on a Postgres-only deployment has not been measured, so the trigger stays unobserved; re-evaluate when that is measured. |
| `sqlite-vec` and `mattn/go-sqlite3` | Historical: SQLite vector search or driver too slow | phases 2 and 4 | **closed 2026-12-22: SQLite was removed.** Neither was activated. Vector search runs on pgvector. |
| Python sidecar for the extractor | The Go extractor misses M5 after the documented prompt iterations | phase 5 | **not activated: the trigger is not observed.** Measured 2026-11-13 (i7-13620H + RTX 4060 Laptop, extractor and judge both local Qwen3.5-4B, [m5-local-judge-2026-11-13-extract-v2.md](reports/m5-local-judge-2026-11-13-extract-v2.md)): with the Go extractor on prompt `extract-v2`, abstention graded on the recalled items and a calibrated judge, M5 is **76.7%** fused and **85.7%** from extracted facts alone (target 70%). The earlier 40.8% ([m5-local-judge-2026-11-13.md](reports/m5-local-judge-2026-11-13.md)) was a grading artefact (abstention graded on a context that always carries the user block) plus a judge that accepted 32% of superseded answers. Knowledge update is the weak half (62.0% fused, 73.3% facts only, notes reference 99.3%); its main loss is update statements held at confidence 0.8 below the 0.90 auto-accept floor, a consolidation threshold question, not a Go-versus-Python one. Caveat: the judge is the same 4B model; re-evaluate with a stronger judge. |
| OIDC discovery | A real client requires discovery | phase 9 | **not activated.** No client requires OIDC discovery; issuers and JWKS URLs are configured explicitly. |
| Embeddings for event chunks | M1 misses its target with FTS-event + vector-fact only | phase 4 | **not activated.** LongMemEval_S (cleaned, 500 instances, 2026-11-13, [external-datasets-2026-11-13.md](reports/external-datasets-2026-11-13.md)) scores M1 Recall@10 **87.6%** with FTS-event + fact recall and no vectors at all, above the 85% target, so the trigger is not observed. LoCoMo, an M2 set, scores 82.1% on the same path; cross-lingual vi↔en recall is where vectors matter (52–60% lexical → 98% with EmbeddingGemma on facts, [localmodel-spike-2026-11-13.md](reports/localmodel-spike-2026-11-13.md)). |

## P3 — deferred

- Background observations (entity summaries), as in Hindsight's observation
  network. Deferred after the MVP (2026-12-17).
- Model-backed before/after of the quote gate, entity graph and reinforcement
  (M5, LongMemEval_S), recorded with a `memeval` cassette.
- Multi-instance high availability and shared cache topology.

## P4 — non-goals

Control plane, billing, SLA/DPA, admin UI, multi-modal memory, fine-tuning
(including Unsloth training), a second storage engine next to PostgreSQL
(decided 2026-12-22), and a per-event `observation` kind.

## Standing exceptions

- **LoCoMo is CC BY-NC.** Nothing downloads it: the operator places the file in
  the harness data directory (`-data-dir`, default `.tmp/eval-data`) and the
  loader only reads that local copy, for evaluation only; the dataset is never
  redistributed with this repository. On 2026-11-13 the maintainer authorised a
  download into `.tmp/eval-data/` (gitignored); reports carry aggregate metrics
  only. LongMemEval (cleaned) and MemoryAgentBench declare MIT.
- **LongMemEval isolation.** Each harness instance uses its own PostgreSQL database, so a
  dataset case cannot read another case's memory.
