# Phase 4 — retrieval v2: evidence

Date: 2026-11-04. Machine: Windows 11 (build 26300), Intel Core i7-13620H, 31.7 GiB RAM,
Go 1.27.1 windows/amd64. SQLite 3 (modernc) unless stated; PostgreSQL 16 + pgvector in
container `memhub-it` (`pgvector/pgvector:pg16`, 127.0.0.1:5433).

## What shipped

- **User isolation.** Every fact, journal, session and compaction read filters
  `tenant_id` AND `user_id` (`GetSession`, `EventsBySession`, `ListSessionsByHost`,
  `ListSessions`, `MaxCompactionGeneration`, both backends). Fact writes bump
  `epoch_hot` in the same transaction as the write. `cache.RetrievalKey` carries
  `u:{user}`, so one user's C3 entry can never be served to another.
- **Sources.** Fact full-text (PG `statement_tsv`, SQLite `facts_fts`), journal
  full-text over `turn`/`note`/`decision` (PG `content_tsv`, SQLite `events_fts`), and
  fact vector search. The vector path uses a materialised pre-filter and, above 2 000
  live vectors, `hnsw.iterative_scan = relaxed_order` with `hnsw.max_scan_tuples`;
  SQLite scans the current facts with a bounded heap and exact cosine.
- **Fusion.** RRF (`retrieval.rrf_k`, default 60) over the source lists, temporal
  filter (`valid_to IS NULL AND tx_to IS NULL`, or `valid_at`), tag/kind/confidence
  filters, then MMR (`retrieval.mmr_lambda`, default 0.7).
- **C3.** `internal/cache/c3.go` stores an envelope with the `epoch_hot` it was
  computed under; a mismatched epoch is a miss. Reads and fills are single-flighted.
  Servers without a cache driver collapse identical in-flight recalls instead.
- **Prewarm.** A `session_start` with source `resume` or `startup` warms C2 and the
  C3 entries for the three most recent user turns of earlier sessions, off the
  request path (`internal/httpserver/prewarm.go`, context-pipeline.md §5.4).
- **Hot-path embedding.** Query embedding uses the configured embedder with a 50 ms
  deadline and no retries. `embed_timeout`, `no_embedding` and
  `embedding_dim_mismatch` are degraded codes; the lexical and journal sources still
  answer, the request never fails.
- **Compaction.** `internal/memory/summarizer.go` adds a `Summarizer` seam: heuristic
  by default, `llm` through `modelclient.Chat` with a daily token budget and fallback
  to heuristic on timeout/budget/unavailable. `/v1/compact` accepts `mode: truncate`
  (append-only generation, no event deletion) and returns 409 `compaction_disabled`
  when policy sets `compaction.mode: off`. Policy accepts `host`, `hub`, `off`.
- **Forget.** Redacts content, tool, note, decision, session, extra and the summary
  text inside compaction, closes facts and NULLs their statement/embedding, deletes
  memory candidates that cite the forgotten events, and purges derived cache/context
  rows. Application-role writes to append-only `events` go through the
  `memhub.redact_events` definer function (migration 0009).

## Acceptance measurements

### M1 recall@10 (session level)

Harness: `tools/memeval` (off-limits to this phase), sqlite profile, seed 42,
knowledge-update set (all 50 instances), policy `a85d9edf83eb`.

| Run | Code | M1 Recall@10 | M3 token ratio | M4 p95 |
| --- | --- | --- | --- | --- |
| baseline | `e54f987` in a detached worktree | **94.0 %** | 269.9 % | 2.2 ms |
| retrieval v2 | this branch (fact + journal) | **100.0 %** | 286.9 % | 3.6 ms |

Strictly better by 6.0 pp. The three instances the P0 path missed share one shape:
a stale session contains every query term while the newer, correct session drops
one of them. The all-terms query therefore returned only the stale row, and the
any-term retry never ran because the result was not empty. `internal/retrieve/sources.go`
now widens the lexical sources whenever the all-terms page is short of the final
`top_k` and merges the any-term rows behind the exact matches, so the correct
session enters the candidate set without changing ranking order. P0 `Facts(...)`
is untouched, so the lexical baseline path still behaves as it did.

M3 rises 17 pp because the widening admits more evidence into block [7]; the
ratio is measured against a fixture whose full context is tiny (7 tokens/turn),
while the facts budget is a share of a real window. M4 stays at 3.6 ms.

Baseline evidence: `docs/reports/eval-2026-11-04-p0-baseline.{json,md}`;
current: `docs/reports/eval-2026-11-04-retrieval-v2.{json,md}`. Note that
`tools/memeval`'s `-lexical-baseline` flag is inert (`LexicalBase` is declared
and never read in `runner.go`), which is why the baseline had to be measured
from `e54f987` itself.

### Recall p95, C3 hit and miss (absolute, ≤ 100 ms)

`go test -tags=integration ./test/e2e -run TestRecallP95HitAndMiss -count=1 -v`,
30 unseen queries (miss) and the same queries again (hit), SQLite:

| Run | hit p95 | miss p95 |
| --- | --- | --- |
| 1 | 3.0 ms | 6.2 ms |
| 2 | 1.4 ms | 5.8 ms |
| 3 | 1.1 ms | 15.6 ms |
| 4 | 1.1 ms | 12.7 ms |

Mean ± stddev over the four runs: hit 1.7 ± 0.9 ms, miss 10.1 ± 4.6 ms. Worst
observed miss p95 is 15.6 ms, well inside the 100 ms gate.

### Small tenant beside a large tenant (PG vector)

`internal/store/postgres/vector_isolation_test.go` seeds 50 000 facts for the
bootstrap tenant and 30 for a second tenant, then recalls as the small tenant with a
1 024-dimension query: **10 hits in 6 ms** (limit 10), and the large tenant's recall
returns none of the small tenant's rows.

### Cross-user C3 and forget

- `internal/httpserver/recall_isolation_test.go`: a second user's recall of the same
  query is a `miss` and no owner marker leaks into items or context.
- `internal/httpserver/recall_v2_test.go` (`TestForgetLeavesNoTrace`): after
  `/v1/forget` by session, a schema-agnostic scan of every SQLite table/text column
  finds **0** occurrences of the marker, and recall returns nothing.
- `TestRecallCacheMissesAfterNote`: miss → hit → write note → miss, which proves the
  fact-write epoch bump invalidates C3.

### Compaction contract

- `TestCompactReplaysUnderOneIdempotencyKey`: a retry under the same
  `Idempotency-Key` replays the stored response and writes no second generation;
  two concurrent compactions allocate distinct generations and no generation
  number is written twice.
- `TestHubCompactionWithoutModelDegrades`: `compaction.mode: hub` with no summary
  model configured still returns 200 with a heuristic summary and
  `degraded: ["no_summary_model"]`.
- `TestCompactModeAndForgetReceipt`: `mode: truncate` is accepted (200) and reports
  `strategy: "truncate"`; `compaction.mode: off` returns 409.

## Test runs

- `go test ./... -count=1` — pass.
- `go vet ./...` — clean; `gofmt -l` on touched trees — clean.
- `go run ./tools/syncschema -check` — clean.
- `go test -p 1 -tags=integration ./internal/store/... ./internal/doctor/... ./test/e2e/...`
  with `MEMHUB_TEST_PG_DSN` — `internal/store`, `internal/store/postgres`,
  `internal/store/sqlite`, `test/e2e` pass. `internal/doctor` still exits 1 on this
  machine, but no longer on `login-role`: every check is `ok` except `profile-ceiling`,
  which is `warn` because the check DSN has no `--tenant` and table counts are
  row-level secured in PostgreSQL mode (`internal/doctor/extra_checks.go`, Phase 2's
  file). It is out of scope for this phase; the warning describes the check
  invocation, not the hub.
- `go test ./internal/migrate/...` — pass, PG set `{0001..0009}` and SQLite set
  `{0001..0008}` contiguous (0009 is the PostgreSQL event-redaction function).

## Timings on the perf fixture

`test/e2e` `TestPerfRecall` (off-limits file, unchanged): ingest 46.5 ms per 100
events, sequential recall p95 15 ms, 50 concurrent identical recalls p95 24 ms
(150 ms ceiling), RSS ≈ 71 MiB (200 MiB ceiling).

## Known gaps

- `compaction.mode: hub` summarises on request and never inline on a write, but there
  is no trigger-token background worker yet; a host that wants hub compaction still
  calls `/v1/compact`.
- The vector source is exercised by the PG isolation test and by unit tests, not by
  the eval harness on this machine: no embedding provider is reachable offline, so
  every eval run reports `no_embedding` and the M1 gain above is purely lexical.
