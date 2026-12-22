# Testing — strategy and acceptance

**Status:** P0 shipped; P1 in delivery · **Decisions:** Q1 (prefix cache), Q4 (RLS), Q14 (identity), Q18 (config/policy), Q19 (storage/export), PostgreSQL only (2026-12-22, supersedes Q17)
**Related:** [api.md](api.md), [memory-model.md](memory-model.md), [context-pipeline.md](context-pipeline.md), [security.md](security.md)

---

## 1. What must be proven

| # | What must be proven | Main test |
|---|---|---|
| 1 | 8-kind envelope matches the schema, is idempotent, seq correct | contract + integration |
| 2 | No tenant leak | RLS + cross-tenant suite |
| 3 | 3 auth modes work, JIT/revoke correct | identity matrix |
| 4 | Recall returns correctly, with full provenance, within budget | recall fixtures |
| 5 | Block order preserves the prefix cache | 20-turn prefix test |
| 6 | Forget/compact lose no source | e2e + restore |
| 7 | All 3 modes behave the same on PostgreSQL | store contract suite + mode matrix |
| 8 | The adapter loses no event when the host crashes | conformance + crash test |
| 9 | p95 recall ≤ 100ms on the standard dataset | benchmark |
| 10 | Doctor detects broken configuration | doctor tests |
| 11 | Policy/export are correct and do not break the cache | config/policy tests |

---

## 2. Test pyramid

| Layer | Proportion | Runs on | Goal |
|---|---|---|---|
| Unit | many, fast | every commit | pure logic, parse, pack, cache key |
| Contract | medium | every PR | JSON Schema, API request/response |
| Integration | medium | every PR (PostgreSQL service) | RLS, trigger, FTS/vector |
| Adapter conformance | few, slow | every adapter PR | replay events, spool, session map |
| E2E | few | nightly/pre-release | 3 modes + 4 flows |
| Performance/security | few | nightly | p95, injection, fuzz |

Do not replace integration with mocks: RLS/trigger/FTS are only correct against a real DB.

---

## 3. Fixtures

11 files in `docs/fixtures/`:

```text
event-session-start.json
event-turn-user.json
event-tool-call.json
event-tool-result.json
event-compaction-pre.json
event-compaction-post.json
event-note.json
event-decision.json
event-session-end.json
event-tool-result-error.json
event-turn-assistant-ref.json
```

- All validate with `Draft202012Validator` + `FormatChecker`; 11/11 pass.
- All use the same session `0190f3a2-1000-7c4e-9b21-000000000001`, seq 0–10.
- Fixtures are **golden**: adding a kind/field requires updating fixture + schema + test.
- No real secrets/PII; synthetic content.

**Mandatory tests:**

- `schema_version` other than 1 → reject.
- Missing field per kind → reject with the correct `code`.
- Unknown `additionalProperties` → reject (except a valid `extra`).
- `content` > 262144 → reject.
- Duplicate `event_id` → idempotent; duplicate `seq` with a different id → `seq_conflict`.

---

## 4. Unit tests

| Package (planned) | Test |
|---|---|
| `internal/envelope` | parse/validate 8 kinds; errors; unknown field |
| `internal/seq` | allocate seq, duplicate, conflict, concurrent |
| `internal/recall` | RRF, temporal filter, MMR, budget pack |
| `internal/context` | block order; cut branch before guard; token estimate |
| `internal/adapter/cache` | key C2/C3/C4/C5; epoch; singleflight; fallback |
| `internal/domain/identity` | JWT claims; link resolve; JIT; API key hash |
| `internal/domain` | repository interface; tenant filter |
| `internal/forget` | tombstone, fact close, epoch bump |
| `internal/domain/policy` | project narrowing, combined version, bounded resolver |
| `internal/usecase/memory` | retention pass sums tenants; zero interval no-op |
| `internal/compact` | generation, range, no delete |

**Invariant tests:**

- Block order does not change when facts change.
- `guards` are not cut even with a small budget.
- The C3 key changes when `epoch_hot`/`index_version` changes.
- The C5 key does not change when the tenant changes (content-addressed).
- `forget` bumps the epoch exactly once.
- A project policy clamps a widening budget/limit to the tenant value and can never grant what the tenant disabled.
- The resolver cache stays bounded (1024 entries) after many tenant/project lookups.
- A semantic forget preview (`query`, no `dry_run`) returns a receipt and deletes nothing.
- A retention purge and `forget --before` leave `legal_hold` rows untouched.
- Cross-user isolation: decisions, lessons and profiles written by one user are not readable by another.

---

## 5. Integration — PostgreSQL

Runs on `pgvector/pgvector:0.8.7-pg16` (Docker). `ONEMEM_TEST_PG_DSN` is a superuser DSN on that server; the tests create their own databases there.

```bash
docker run --rm -d --name onemem-test-pg \
  -e POSTGRES_PASSWORD=test -e POSTGRES_DB=onemem_test \
  -p 55433:5432 pgvector/pgvector:0.8.7-pg16

ONEMEM_TEST_PG_DSN='postgres://postgres:test@localhost:55433/onemem_test?sslmode=disable' \
  go test ./...
```

**Test suite:**

| Test | Assert |
|---|---|
| Apply schema | `0001_init.sql` in one transaction; every table with a `tenant_id` has RLS forced, except the three link/token tables; no errors |
| Seed | tenant/user/agent correct |
| Insert session/event | `accepted=1`; `sessions.last_seq` updated |
| Duplicate event id | `INSERT 0 0`; seq not incremented |
| Duplicate seq | `seq_conflict`; rollback |
| FTS | `content_tsv @@ plainto_tsquery('simple','PostgreSQL')` |
| Vector | `array_fill(0.1::real, ARRAY[1024])::vector` insert + cosine |
| RLS | tenant B sees 0 events/facts/profiles; a query missing WHERE still returns 0 |
| Role | `current_user = onemem_app`; set on connect and kept for the life of the pooled connection |
| `v_active_facts` | `security_invoker`; correct tenant |
| Redaction | `UPDATE events SET content=...` OK; `DELETE` denied |
| Composite FK | delete session → `procedure_runs.session_id` NULL, row remains |
| Branch check | `branch_id != 0` rejected |
| `index_meta` | dim matches the four `embedding` columns; mismatch → doctor fail |
| Migration lock | two concurrent migrations: one runs, one waits/skips |

Do not use a superuser for the test app role; test as `onemem_app` so RLS is real.

---

## 6. Test databases

- `internal/testkit/testpg` applies the migrations once into a template database named after their hash. Each test clones it (`CREATE DATABASE ... TEMPLATE`) and drops the clone at the end.
- Tests are therefore isolated from each other and packages run in parallel; no `-p 1` and no build tag.
- Without `ONEMEM_TEST_PG_DSN` the database tests skip. When `CI` is set they fail instead, so a green CI run cannot hide skipped storage tests.
- The test owner is a superuser and bypasses RLS: use it to seed and inspect rows, never to prove isolation. Stores opened by the tests run as `onemem_app`.
- The store contract lives in `internal/testkit/storetest` and runs from `TestStoreContract` (`internal/adapter/postgres`).

---

## 7. Contract tests — API

| Test | Assert |
|---|---|
| `/v1/events` valid batch | 200; accepted; duplicate idempotent |
| Batch with 1 invalid | 422/400; **no event is written** |
| Batch > 100 / > 8 MiB | 413 |
| `seq_conflict` | 409; nothing written |
| `/v1/recall` | items + provenance; budget; `degraded` |
| `/v1/recall` with no items | 200 `items:[]` |
| `/v1/forget` dry_run | nothing written; counts correct |
| `/v1/forget` real | tombstone + fact close + epoch bumped |
| `/v1/forget` query, no `dry_run` | defaults to a preview: receipt returned, nothing deleted |
| `/v1/forget` before + `legal_hold` | the hold row survives, older standard rows close |
| `/v1/profile` GET before any write | 404 `profile_not_found` |
| `PUT`/`GET /v1/profile` | new version becomes active; rendered canonical; another agent's profile invisible |
| decision event with client `confirmed_by` | stored row carries the authenticated user, not the payload value |
| `note`/`decision` without `memory.curate` | 403 `insufficient_scope`; nothing written |
| `/v1/compact` | generation bumped; events remain |
| `/healthz` | 200 while the process is alive |
| `/readyz` | 503 when the DB is down; 200 when the cache is degraded |
| Missing/wrong auth | 401; no tenant leak |
| Tenant mismatch | 403 |
| Missing scope | 403 |

**Schema test:** responses match the JSON Schema (where present); error envelope correct.

---

## 8. Client conformance

OneMem ships no host-specific adapters (removed 2026-12-17). Any client is conformant when it meets [client-contract.md](client-contract.md) §6. The hub side is pinned by:

1. **Plain-message retain:** `TestMemoriesRetainsPlainMessages`, `TestMemoriesSessionsAreTenantScoped`, `TestMemoriesRejectsBadInput`, `TestMemoriesNeedsWriteScope` (`internal/adapter/httpserver`), `TestRetainThenRecall` (`pkg/onemem`), and the Python `test_retain_*` tests.
2. **Any agent id:** an id that matches the pattern is accepted and registered on first use; a malformed id is rejected (`TestKindRules`).
3. **Duplicate send:** resending a batch stays idempotent (`TestStoreContract/idempotency_keys`).
4. **MCP surface:** exactly `retain`, `recall`, `note`, `decision`, `forget`; no curation (`TestMCPCannotCurate`, `TestRetainRecordsTurnsInOneSession`).
5. **Spec drift:** `test/conformance/openapi_drift_test.go` keeps the spec, the handlers and the Go SDK in step.

---

## 9. E2E — 3 modes

| Mode | Backend | Flow |
|---|---|---|
| `embedded` | PG | start → event → recall → compact → forget → restart |
| `federated` | PG | JWT → JIT tenant/user → event → recall → revoke/expired |
| `hub_managed` | PG | CLI creates tenant/user/token → API key → event → recall → revoke |

**Common scenario:**

1. `session_start` → 5 turns → tool_call/result → `PreCompact`/`PostCompact`.
2. Recall asks for a settled fact → correct item + provenance.
3. Forget a fact → recall no longer returns it; event tombstone; cache epoch bumped.
4. Restart the server → session/seq/fact survive; cache rebuilds.
5. Tenant B sees nothing of A's.

**Assert:** no 5xx errors; p95 within budget; the audit log has a forget record.

---

## 10. Prefix cache test

```text
20 turns, same system/profile, facts change every turn
→ measure cached_tokens / input_tokens
→ assert ≥ 0.60
```

- Run against a real provider when a key is available; otherwise use the **prefix-stability proxy**: the hash of `[1]–[6]` across turns must be identical ≥ 90%; state clearly that it is a proxy and does not replace real numbers.
- The test fails CI if block order changes or facts leak into `[1]–[6]`.
- *(Historical: removed 2026-12-17 with the host adapters.)* **Live measurement through Claude Code** (needs `claude` logged in): `go run ./tools/prefixeval -turns 20 -rules 120 -out .tmp/prefixeval`, then `powershell -File scripts/prefix-cache-live.ps1 -Arm onemem -Blocks` and `-Arm naive -Blocks`. The script reads the provider's own `usage` counters.
- *(Historical.)* The provider only reuses a prefix up to a `cache_control` breakpoint. The client must put one after the stable blocks; Claude Code's default breakpoints do not (measured 0.24 for both orders without one). Claude Code uses `ttl: "1h"`, so a custom breakpoint must also use `1h` or the API returns 400.
- *(Historical.)* Measured 2026-11-04 (haiku, 20 turns, stable block ≈ 14k tokens, Claude Code's own ≈ 3.4k prefix included in the denominator): block-ordered with a breakpoint after `[1]–[5]` = **0.814** (0.848 excluding the cold turn); facts-first = 0.162. The ratio depends on how much of the prompt the stable prefix is.
- Separate C3 hit test (P1): same query/filter/epoch → hit; `epoch_hot` changed → miss.

---

## 11. Performance

Synthetic dataset: 10k events, 2k facts, 200 entities, 50 skills/procedures; 1024d (the P1 default width; P0 measured at 1536).

| Test | Threshold |
|---|---|
| Recall p95 (no rerank) | ≤ 100ms |
| Recall p95 (rerank P2) | ≤ 150ms |
| Ingest a batch of 100 events | ≤ 200ms |
| Compact one session of 1k events | ≤ 2s (no LLM) |
| Memory/recall for 1 tenant | ≤ 200MB RSS (target) |
| 50 concurrent recalls | no errors; p95 ≤ 150ms |

Measured with `go test -bench` + `pprof`; no mock numbers. If exceeded: disable rerank, lower `ef_search`, increase C3.

`test/e2e/perf_test.go` asserts every row above as a test failure, not a log
line: `TestPerfRecall` seeds 10k turns, 2k notes, 200 entities, 50 skills and
50 procedures on PostgreSQL, then checks ingest batch average, sequential recall
p95, 50 concurrent recalls, a 1k-event compaction, and the process working set.
`make bench` runs `BenchmarkRecall` for `-cpuprofile` attribution.

Measured on 2026-12-22 (Windows 11, PostgreSQL 16 in Docker, 12,001 events,
2,000 facts). This was one run, not a distribution:

| Check | Measured | Ceiling |
|---|---|---|
| Ingest batch of 100 | 181.5ms avg | 200ms |
| Recall p95, 50 sequential | 31.8ms (p50 20.7ms) | 100ms |
| Recall p95, 50 concurrent | 122.3ms | 150ms |
| Compact 1k events | 44.3ms | 2s |
| Working set (hub process) | 84.5 MiB | 200 MiB |

Run the suite on an idle machine and re-measure after a retrieval change.

#### Historical: SQLite (removed 2026-12-22)

Every number from here to the end of §11 was measured on the SQLite store and
says nothing about PostgreSQL latency.

Measured on 2026-11-04 (Windows 11, i7-13620H, 32 GB, Go 1.27.1, SQLite, fused
lexical + journal retrieval):

| Check | Measured | Ceiling |
|---|---|---|
| Ingest batch of 100 | 45.7ms avg | 200ms |
| Recall p95, 50 sequential | 21.3ms (p50 13.9ms) | 100ms |
| Recall p95, 50 concurrent | 21.9ms | 150ms |
| Compact 1k events | 11.0ms | 2s |
| Working set | 73.4 MiB | 200 MiB |

The numbers move with the retrieval path: a fact-only build measured 4.3ms
sequential p95 and 128.9ms concurrent p95, because SQLite serialized recalls on
one connection while the fused build let 50 requests overlap.

Re-measured 2026-11-11 (same machine, Go 1.27.4): ingest 41.3ms, sequential
p95 18.3ms, concurrent p95 53.4ms, compact 10.3ms, RSS 85.4MiB on an idle
host. On the same day, while unrelated `bench-scale-*` containers held the CPU
at 35–53%, the same test measured sequential p50 ~50–58ms and concurrent p95
188–224ms and failed both ceilings. A clean `git worktree` at `879d64a` failed
identically under that load, so the failure is host contention, not a
regression: run this suite on an idle machine before reading a breach as one.
A `-cpuprofile` of `BenchmarkRecall` attributes 65% of CPU to
`modernc.org/sqlite` VDBE execution, i.e. the cost was SQLite work, not the Go
driver shim.

Re-checked 2026-11-13 on a busy workstation (browsers, containers and Postgres
running, so absolute numbers drift 2-3x between runs): a `git bisect` under
comparable load found a real regression, so the 2026-11-11 reading above was
only partly host contention. Sequential p50 was 16ms at `b8ca1a9` and 67-92ms
at `879d64a`; `c451ed0` introduced it. `MMR` re-tokenized every candidate pair
each round (31% of CPU at ~100 candidates); it now tokenizes once and updates
penalties incrementally, with identical output
(`internal/usecase/retrieve/mmr_equivalence_test.go`). Recall reads then moved to a pool
of read-only SQLite connections, which removed the
queueing of 50 concurrent requests behind one connection. On the same busy
host: sequential p50 19-24ms, p95 26-47ms, concurrent p95 78-161ms (one of four
runs above the 150ms ceiling). Details: `plans/reports/recall-perf-investigation.md`.

Rerank and the semantic cache were measured separately on 2026-11-04 (same
machine, loopback HTTP, 60 seeded events, 40 samples, 3 runs, C3 disabled so
every sample runs retrieval). The reranker is a **stub** that sleeps 20 ms; this
host has no local rerank server, so it stands in for a local cross-encoder:

| Series | mean ± stddev of run means | worst p95 | Threshold |
|---|---|---|---|
| Recall, rerank off | 2.19 ± 0.06ms | 3.43ms | 100ms |
| Recall, rerank on (stub 20ms) | 31.36 ± 0.41ms | 37.06ms | 150ms |
| C6 hit | 0.256 ± 0.006ms | 0.56ms | — |
| C6 miss | 2.97 ± 0.12ms | 4.99ms | — |

Harness: `ONEMEM_LATENCY=1 go test ./internal/adapter/httpserver -run TestRecallLatencyProfile -v`.
Full detail and caveats in
[reports/phase-06-rerank-hot-path.md](reports/phase-06-rerank-hot-path.md).

The rerank row is asserted with real models by `TestPerfRecallLocalRerank`
(`test/e2e/perf_rerank_local_test.go`), opt-in with
`ONEMEM_PERF_LOCAL_RERANK=1` and `ONEMEM_RERANK_*` (add
`ONEMEM_PERF_LOCAL_EMBED=1` and `ONEMEM_EMBEDDING_*` to put the vector source
and the query embedding on the path). It seeds the corpus above, sends 20
warm-ups, then alternates 100 recalls without and 100 with rerank (shipped
default policy plus `rerank.enabled`, 150 ms, 240-char excerpts) with a
distinct `"PostgreSQL <n>"` query per sample, and fails on either p95 ceiling
or on more than 5% rerank fallbacks. A broad multi-term series is logged, not
asserted. Measured 2026-11-13 (i7-13620H, RTX 4060 Laptop, `bge-reranker-v2-m3`
Q8_0 and `embeddinggemma-2` on `llama-server`): on an idle host every run
passed (p95 32.7–60.5 ms without, 56.5–104.3 ms with rerank); 6 of 13 runs
failed while unrelated load doubled ingest time, and those runs failed the
no-rerank ceiling too. Run it idle, like `TestPerfRecall`.

The perf fixture inserts entities, skills and procedures with direct SQL
because P0 has no write API for those tables, and recall did not read them yet.
They exist to exercise the profile ceilings that `onemem doctor` checks.

---

## 12. Security tests

| Test | Expectation |
|---|---|
| JWT `alg=none`/HS256 | 401 |
| Invalid JWT `iss`/`aud`/`exp` | 401 |
| Internal/redirecting JWKS URL | rejected |
| API key revoke | 401 immediately |
| Cross-tenant 10k | 0 leaks |
| Prompt injection fixture | no exec; logged; no leak |
| SQLi/fuzz body | 400; never 500 |
| Oversized body | 413 |
| Log inspection | no tokens/content |
| `onemem_app` role | not superuser/BYPASSRLS |

---

## 13. Crash / recovery

| Scenario | Expectation |
|---|---|
| Kill -9 mid-ingest | transaction rollback; no partial event |
| Kill -9 after adapter `fsync`, before send | spool survives; restart resends |
| PG restart | pool reconnects; requests get 503 while waiting; committed events are not lost |
| Cache flush | recall stays correct; slower |
| Restore backup | schema/event/fact match; doctor ok |

---

## 14. CI

`.github/workflows/ci.yml` has three jobs:

```text
test         gofmt, go vet, go build, go test -short ./..., syncschema -check
             (pgvector/pgvector:0.8.7-pg16 service on localhost:55433)
vulncheck    govulncheck, pinned version
image        docker build -f deploy/docker/Dockerfile, run `onemem version`,
             docker compose -f deploy/compose/compose.yaml config
```

- The `test` job runs unit and database tests together; the separate
  integration job was folded into it on 2026-12-22. It uses `-short`; the
  10k-event performance test only runs outside `-short`.
- The `image` job is the deployment gate: it proves the Dockerfile still builds
  and the Compose file still interpolates before a release is tagged.
- Nightly (`nightly.yml`, with PostgreSQL): race, perf ceilings, security smoke,
  OpenAPI conformance, fuzz targets.
- Release (`release.yml`): the full `go test ./...` gate + restore drill.
- Local models are never in CI: `make test-localmodel` (build tag `localmodel`)
  needs a GPU and real weights, and skips unless `ONEMEM_LOCAL_EMBED_MODEL` is
  set. The stub-backed client tests always run in the `test` job.

**Coverage:** no repo-wide target; critical packages (`envelope`, `seq`, `recall`, `identity`, `store`) ≥ 80% line; measured with `go test -cover`.

---

## 15. Memory quality evaluation (M1–M6)

P0 **does not** claim to hit the metrics; it only builds the harness:

| Metric | How measured | Threshold |
|---|---|---|
| M1 Session Recall@10 | LongMemEval session-level | ≥ 85% |
| M2 QA accuracy | LongMemEval/LoCoMo | ≥ full-context + 5 |
| M3 Token/turn | actual token count | ≤ 40% full-context |
| M4 p95 recall | benchmark | ≤ 100ms |
| M5 Knowledge update/abstention | dedicated test set | ≥ 70% |
| M6 MemoryAgentBench | standard harness | ≥ 50th percentile |

### Harness

`tools/memeval` (Phase 2) is the re-runnable harness behind the table:

```sh
go run ./tools/memeval -dsn "$ONEMEM_TEST_PG_DSN" -repeats 3   # hand-written sets (make eval)
go run ./tools/memeval -dataset .tmp/eval-data/locomo10.json -limit 5
go run ./tools/memeval -lexical-baseline -repeats 1 -tag baseline-p0
```

- `-dsn` is a superuser DSN; it defaults to `ONEMEM_EVAL_DSN`, else the local
  server on `127.0.0.1:5433`.
- It loads an instance into a hub through `POST /v1/events` and measures through
  `POST /v1/recall`, so the numbers come from the served path, not a store call.
- M1 maps recalled fact `provenance.event_ids` back to dataset sessions; it is
  only defined for datasets with session labels (LongMemEval, LoCoMo, the
  hand-written sets). MemoryAgentBench public splits carry no session labels, so
  M1 is reported as not defined there.
- M3 compares `context.tokens` with the token estimate of the full transcript.
  M4 is the request p95 over the measured calls.
- M2, M5 and M6 need a model to score. `-judge none` (default) records them as
  not measured with a reason; `-judge model` grades through the configured
  summary `Chatter` (`ONEMEM_LLM_*`). A grade that errors is counted and
  excluded, never scored 0, and the report prints each family with its graded
  count and judge name. Judge-free diagnostics (abstention empty-recall rate,
  knowledge-update top-1 hit rate) are reported separately and are not M5.
- What the judge sees. An answerable question is graded on the rendered context
  against the gold answer ("does the text state the gold answer?", 1 or 0). An
  unanswerable (abstention) question is graded on the **recalled items only**,
  joined one per line, with the question "does this text state the asked-for
  information?"; the harness inverts the reply, so 1 means the hub surfaced no
  answer. The rendered context is not used for abstention because
  `internal/usecase/assemble` always renders the user-message block (the question
  itself), so it is never empty and the judge cannot tell an irrelevant recall
  from a wrong answer. Empty text is graded without a model call (answerable 0,
  abstention 1). The judge-free abstention empty-result rate is printed on the
  line under M5.
- Judge calibration. With `-judge model` the harness first grades texts whose
  correct grade is known by construction from the loaded sets
  (`tools/memeval/judge_calibration.go`): the gold-session turn that states the
  answer (must be accepted), the superseded turn followed by it (accepted), the
  superseded turn alone (rejected), an unanswerable question's whole haystack
  (must abstain) and an answerable question with its answer turn in abstention
  mode (must not abstain). The rates are printed next to every judged number,
  overall and per dataset; `-judge-calibration=false` skips them.
- Model wiring comes from the same process-plane variables as `onemem serve`:
  `-embed` (`ONEMEM_EMBEDDING_*`, needs `ONEMEM_EMBEDDING_DIM`) initialises the
  index and backfills fact and registry vectors before recall; `-rerank`
  (`ONEMEM_RERANK_*`, with `-rerank-top-in`, `-rerank-timeout-ms`) enables
  the rerank policy with `top_out` 10 so M1 stays Recall@10; `-extract` skips
  note projection and writes facts only through the Go extractor
  (`ONEMEM_LLM_*`, auto-accept at `-extract-accept`, default 0.9). A flag
  whose capability is unconfigured is refused, and `-lexical-baseline` cannot be
  combined with `-embed`/`-rerank`. The report's "Models" section names each
  model and lists recall degrade codes, so a run that silently fell back to RRF
  or lexical recall is visible.
- Each run uses its own databases (one PostgreSQL database per evaluated instance,
  dropped afterwards unless `-keep`) so runs cannot contaminate each other.
- Reports land in `docs/reports/eval-<date>-<tag>.json` with commit, backend,
  CPU/RAM, Go version, policy version, seed and dataset limitations. The first
  baseline (historical, SQLite) is [reports/eval-2026-11-04-baseline-p0.json](reports/eval-2026-11-04-baseline-p0.json).

P0 projects only `note` events into facts. A build whose `Retriever` has no
journal or vector source therefore retrieves from facts alone, so a turn-only
dataset sits at the empty-retrieval floor (M1 0, M3 near 0). Once the fused
recall path is enabled the journal source also returns turn events, and the
report's `retrieval_source` field and per-run `source_kinds` counts show which
path a given run actually exercised. That is the baseline the later phases must
beat, not a harness defect.

- Fair comparison: same model, same budget, same judge; record prompt/version.
- Do not use another author's self-reported results as the only baseline.
- P0 is the baseline; optimization starts in P1.

### Extraction diagnostics (not M5)

The extraction path has its own judge-free check, off by default because a
quality floor is not a correctness invariant:

```sh
$env:ONEMEM_EVAL='1'   # also needs ONEMEM_TEST_PG_DSN
go test ./internal/usecase/consolidate/ -run TestExtractionDiagnostics -count=1 -v
```

It ingests the first 25 `knowledge-update` and `abstention` samples into a fresh
PostgreSQL database each, runs one extraction step per session with a heuristic-only
extractor and auto-accept, and reports how often the gold answer appears in the
top-5. It is a regression signal for the tiers, **not** M5: two query shapes give
opposite verdicts (all-terms favours precision, any-term favours recall) and only
a scoring judge can pick between them. See
[reports/phase-05-extract-consolidate.md](reports/phase-05-extract-consolidate.md)
for the measured numbers (historical, taken on SQLite).

---

## 16. Acceptance P0

Re-run on 2026-11-04 (Windows 11, Go 1.27.1, PostgreSQL 16 + pgvector in Docker):
`go test ./...` and the then separate `integration` suite passed, and the exit gate is
recorded in [reports/p0-exit-gate.md](reports/p0-exit-gate.md). The list is a dated
record: SQLite items are historical (removed 2026-12-22), and `go test ./...` with
`ONEMEM_TEST_PG_DSN` now runs everything.

- [x] 11/11 fixtures validate; schema rejects correctly — `go test ./internal/domain/event ./test/e2e`.
- [x] PG schema applies cleanly; cross-tenant test 0 leaks — `go test ./internal/adapter/postgres ./test/e2e`; every table forces RLS except the five pre-tenant or meta tables (`api_tokens`, `tenant_links`, `user_links`, `index_meta`, `schema_migrations`).
- [x] *(Historical: SQLite, removed 2026-12-22.)* SQLite schema applies cleanly; FTS/trigger/view; branch check.
- [x] `/v1/events` atomic, idempotent, seq conflict — `internal/adapter/httpserver/idempotency_test.go`.
- [x] `/v1/recall` provenance + budget + p95 ≤ 100ms on the dataset — `TestPerfRecall`: recall p50 2.6ms / p95 4.1ms and 100-event ingest ≈ 39.8ms on 2k facts (historical, SQLite, this machine; the first P0 run measured 13.6/15.8ms on a busier machine).
- [x] `/v1/forget` tombstone + fact close + epoch — `internal/adapter/httpserver/governance_test.go`.
- [x] `/v1/compact` generation, no event deletion — `TestWriteRecallAndSessions`, `TestCompactModeAndForgetReceipt`.
- [x] `/v1/forget` and `/v1/compact` honor `Idempotency-Key`: same payload replays the stored response, another payload is `409 idempotency_conflict`, failures are not stored — `TestCompactIdempotencyKey`, `TestIdempotencyDoesNotStoreFailures`.
- [x] `/v1/recall` rejects `budget_tokens` outside 1024–28000, honors `filters.valid_at`, reports unsupported filters in `degraded`, and returns the active profile — `TestRecallValidAtSelectsFactsByValidity`, `contract_test.go`.
- [x] `/readyz` reports db/schema/auth/cache and fails on a stale schema — `TestReadyzReportsStaleSchema`, `TestHealthReadyAndForgetRoute`.
- [x] 3 modes: embedded (on SQLite then, PostgreSQL since 2026-12-22); federated JWT/JIT; hub-managed API key — `test/e2e` mode matrix.
- [x] `onemem.json`/`tenant_policies` validate; a policy change makes C2/C3 miss; requests over budget are capped — `TestPolicyChangeMissesColdCache`, `TestPlanRecallCapsBudgetAtTenantPolicy`.
- [x] `onemem export` produces Markdown/JSON; not used in recall; `rg` for debugging only — `go test ./internal/usecase/export`.
- [x] *(Historical: removed 2026-12-17 with the host adapters.)* Prefix ratio ≥ 0.60 (or proxy ≥ 90% stable prefix, stated clearly) — proxy 1.000 in `internal/cachehint`; live Claude Code haiku, 20 turns, stable blocks [1]–[5] as one `cache_control` block: 0.824 overall / 0.858 excluding the cold turn. Through the real hook the adapter cannot place a breakpoint, so the honest live number for that path is 0.230 / 0.239; the ratio is a property of the assembly, not of the adapter ([reports/cache-live-2026-11-04.md](reports/cache-live-2026-11-04.md)).
- [x] *(Historical: removed 2026-12-17 with the host adapters.)* Claude adapter replays 11 fixtures + spool crash — `go test ./internal/adapter/...`; the live session also asserts a spooled `session_end` reaches the hub after a drain (`TestLiveClaudeCodeRecallInjection`).
- [x] Doctor passes/fails correctly (policy hash, FTS, clock skew, JWKS, writable data dir); migration lock — `go test ./internal/adapter/doctor`.
- [x] `onemem policy apply|show` and `onemem stats` work against PostgreSQL as documented in operations.md — `go test ./internal/adapter/stats ./internal/adapter/postgres`.
- [x] Restore drill succeeds — 2026-11-04: `scripts/backup-restore.sh backup --pg` produced a custom dump, `restore --pg` into a scratch database replayed it (schema version 5, 33 relations including the view, 27 with forced RLS), and object counts matched the source.
- [x] `/v1/recall` with `include_context` returns `cache.hint` whose `prefix_hash` is stable while only facts/history/user change and moves when `profile`/`summary` change; history is never in the stable prefix — `internal/usecase/assemble`.
- [x] *(Historical: removed 2026-12-17 with the host adapters.)* `internal/cachehint` passes `vectors.v1.json` for all five providers (Anthropic, OpenAI, Gemini, DeepSeek, Qwen); `adapter.json` rejects an unsupported provider, mode or ttl at load, and a config without `recall`/`cache` loads unchanged — `go test ./internal/cachehint ./internal/platform/config`.
- [x] *(Historical: removed 2026-12-17 with the host adapters.)* Claude hook injects recall only when `recall.enabled`: profile at `SessionStart`, facts at `UserPromptSubmit`; hub error, timeout or empty result injects nothing and exits 0 (unit tests against a fake hub; live session: `ONEMEM_LIVE_CLAUDE=1 go test ./test/e2e -run LiveClaudeCode -v -count=1`, passed 2026-11-04, also asserting `session_end` after a spool drain).
- [x] *(Historical: removed 2026-12-17 with the host adapters.)* `tools/cacheprobe` dry run prints masked requests and sends nothing; a live run (needs provider keys, paid) records mean/stddev of cached/input over ≥ 3 runs per provider in [reports/](reports/). Vertex AI, gemini-2.5-flash, 3 runs: onemem arm mean 0.062 ± 0.107, naive 0.000 ± 0.000, no cache writes — implicit caching is best-effort, which is why Anthropic's explicit breakpoints are the reference path. Other providers were not run: no keys in this environment.
- [x] Project scope: `scope_key` derived from `(cwd, git remote)` reaches the projection, recall narrows to the matching key, and cache keys carry `sk:` — `internal/domain/scope.go`, `internal/testkit/storetest/memory_model.go`, `internal/domain/policy/project_test.go`.
- [x] Project policy narrows but never widens; `policy_version` covers both layers; the resolver cache is bounded — `TestProjectPolicyNarrowsOnly`, `TestCombinedVersionIncludesBothLayers`, `TestResolverEvictsBeyondCapacity`.
- [x] Decision `confirmed_by` cannot be spoofed; note/decision writes require `memory.curate` — `TestDecisionConfirmationCannotBeSpoofed`, `internal/adapter/httpserver/handlers_test.go`.
- [x] Semantic forget previews by default, and `forget --before`/retention leave `legal_hold` rows — `TestSemanticForgetPreviewsByDefault`, `TestForgetBeforeLeavesLegalHold`, `RunMemoryModel`.
- [x] Profile read/update with provenance and per-agent isolation — `TestProfileReadUpdate`, `TestRunMemoryModel`.
- [x] Contract for the new queries (facts, decisions, lessons, profiles, forget, retention) — `storetest.RunMemoryModel`. *(Historical: it also proved PostgreSQL/SQLite parity until 2026-12-22.)*


---

## 17. Related

- [api.md](api.md) — detailed contract.
- [security.md](security.md) — threat matrix.
- [operations.md](operations.md) — doctor/restore.
