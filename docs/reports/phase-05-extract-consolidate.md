# Phase 5 — extraction and consolidation

**Date:** 2026-11-05 · **Branch:** `main` · **Go:** 1.27.1 · **Host:** Windows 11

## Outcome

Events now become facts through a controlled path instead of only through the
`note` projection:

```text
POST /v1/events ──► receipt ──► enqueue consolidation_jobs (async, never blocks)
                                      │
                       worker claims (lease) ─► tiers T1…T4 ─► memory_candidates
                                      │                          │
                                  C4 cache                  rules: accept | hold | reject
                                                                 │
                                            memory_facts (closes a superseded fact) + epoch_hot++
```

Nothing is promoted without either policy `extract.auto_accept` or an explicit
`memhub candidates approve`.

## Delivered

| Area | Files |
|---|---|
| Migrations | `internal/migrate/sql/postgres/0010_extract.sql`, `internal/migrate/sql/sqlite/0009_extract.sql` |
| Tiers, windowing, prompt | `internal/extract/{window,tiers,prompt,llm,extract}.go` |
| Verification + worker | `internal/consolidate/{rules,worker,queue}.go` |
| C4 | `internal/cache/c4.go`, `internal/cache/keys.go` |
| Store | `internal/store/store.go` + `internal/store/{postgres,sqlite}/{candidates,jobs}.go` |
| CLI | `internal/cli/{candidates,extract}.go`, `internal/cli/{root,serve}.go` |
| HTTP hook | `internal/httpserver/extract.go`, `internal/httpserver/{server,handlers}.go` |
| Policy | `internal/policy/policy.go` (`extract` block) |

### Migrations — version asymmetry

PostgreSQL is at `0010_extract.sql`; SQLite is at `0009_extract.sql`. The two
backends have never shared a version number because PostgreSQL-only changes
(`0009_event_redaction.sql`) do not exist for SQLite, and
`internal/migrate/migrate.go` enforces a contiguous set from 1 per backend.
Renumbering would rewrite an applied migration, so the asymmetry is permanent
and each file is named for its own version.

`0010_extract.sql` (PostgreSQL, ~190 lines):

- `memory_candidates` gains `prompt_version`, `model`, `attempts`, `updated_at`;
  the pending-only unique index becomes `(tenant_id, user_id, dedupe_key)` over
  every status.
- `consolidation_jobs` gains `user_id`, `kind`, `session_id`, `lease_owner`,
  `lease_until`, `attempts`; a partial unique index on `(tenant_id, user_id, kind)`
  where `status IN ('queued','running')` collapses a burst of turns into one job.
- `model_usage(tenant_id, user_id, capability, day, tokens, budget)` with RLS.
- `memhub.claim_jobs(kind, limit, lease_seconds, owner)` and
  `memhub.take_budget(tenant, user, capability, day, tokens, budget)`, both
  `SECURITY DEFINER` with an explicit `search_path` and `GRANT EXECUTE` to
  `memhub_app` — the same shape as `memhub.pending_work` from `0006`.

`0009_extract.sql` (SQLite, 77 lines) does the same with SQLite idioms: table
rebuild for `consolidation_jobs`, `STRICT` tables, JSON text for arrays. Claiming
and budget accounting are done in Go (one `UPDATE … WHERE id IN (SELECT …)`
inside the immediate transaction, one `INSERT … ON CONFLICT DO UPDATE … WHERE`
for the budget) because SQLite has no stored procedures.

### Store contract

Ten methods were added to `store.Store` and implemented twice:

`InsertCandidate` (returns "created", false on a dedupe-key collision),
`Candidates`, `CandidateByID`, `AcceptCandidate`, `RejectCandidate`,
`EnqueueJob`, `ClaimJobs` (the only cross-tenant read, returning just
`job_id/tenant_id/user_id`), `Job`, `FinishJob`, `TakeBudget`, `BudgetUsed`,
and `Epochs` on the worker's narrow interface.

`AcceptCandidate` does the whole acceptance in one transaction: re-read the
candidate, **re-check that no source event was redacted** (`forgotten_source`),
merge by statement (confidence `min(1, max(new, old+0.05))`, union of sources),
supersede a live fact with the same `(subject, predicate)` and a different
object (`valid_to = new.valid_from`, `tx_to = now()`), insert the fact, mark the
candidate accepted and bump `epoch_hot`. The SQLite close path nudges a bound
that would land in the same instant, because timestamps are RFC3339 text and the
schema's `valid_to > valid_from` check is a text comparison.

### Extract tiers

| Tier | Behaviour |
|---|---|
| T1 | Regex: "remember that …", "my name is …", preferences, decisions, emails, `note`/`decision` events; English and Vietnamese markers |
| T2 | Near-duplicate suppression: same `dedupe_key` or cosine > 0.92 against known facts and against what this batch already kept |
| T3 | Novelty floor (text similarity 0.80) and confidence floor (0.35) |
| T4 | LLM extraction behind `modelclient.Chatter`, JSON output validated, unknown kinds and empty statements dropped, confidence clamped, max 20 candidates |

Provenance is never model-invented: `source_event_ids` are filtered to the
window's own event ids, in window order, falling back to the whole window when
the model names nothing usable. Prompt injection is contained by putting the
conversation inside a JSON `turns` array with a fixed system prompt that says
the content is data.

Degradation codes recorded on the job: `extract_output_invalid`,
`extract_embedding_unavailable`, `extract_prompt_unavailable`,
`extract_budget_unavailable`, plus `model_budget_exhausted`, `embed_timeout`,
`model_unavailable`, `model_unauthorized` from `modelclient`. Every one of them
still leaves the heuristic candidates in place; extraction never fails a turn.

### C4

`cache.ExtractionCache` keys on
`t:{tenant}:u:{user}:m:{model}:prv:{prompt_version}:ch:{sha256(window text)}`
and stamps each entry with `epoch_hot`. The epoch is required, not decorative:
tiers 2–3 compare against the live fact set, so an entry written before a fact
was accepted or forgotten must read as a miss. Singleflight collapses concurrent
claims of the same window.

### Wiring

`memhub serve` starts the worker when `HUB_EXTRACT_ENABLED`, the policy's
`capture.extract_enabled` and a chat model profile are all present, and installs
the enqueue hook on the events path. The hook runs in a goroutine with
`context.WithoutCancel` and a 5 s timeout: a slow queue write cannot delay the
write path, and a failure is a log line, not a 5xx.

Without a chat profile the worker does not start (it would queue work it cannot
drain) and `memhub serve` logs why. `memhub extract --session <id>` runs one
session on demand in either case.

## Evidence

```text
go build ./...                                              clean
gofmt -l internal/...                                       clean
go vet ./internal/{extract,consolidate,cache,store,cli,httpserver,policy}
go run ./tools/syncschema -check                            clean
go test ./internal/{extract,consolidate,store/sqlite,cache,policy,httpserver,cli,migrate}
    ok 2.8s / 0.6s / 4.0s / 2.1s / 1.9s / 2.9s / 0.3s / 2.5s
go test -p 1 -tags=integration ./internal/store/postgres    ok 71.6s
go test -p 1 -tags=integration ./test/e2e                   ok 22.6s
go run ./cmd/memhub migrate --sqlite-path <tmp>              sqlite: applied [1..9]
```

Test coverage added:

- `internal/extract/extract_test.go` — 21 tests: window geometry and overlap,
  noise filtering (tool calls, redacted content, secrets), English and Vietnamese
  markers, dedupe by key and by cosine, novelty, budget refusal without a model
  call, budget-store failure, provenance forgery, malformed output, unknown kinds,
  prompt-as-data, short retention, heuristic-only operation.
- `internal/consolidate/worker_test.go` — hold-for-review, two runs converge,
  forget during a window, rules table, kind mapping.
- `internal/consolidate/worker_cache_test.go` — C4 hit on a repeat and a miss
  after an accept moved the epoch.
- `internal/consolidate/candidates_epoch_test.go` — both accept paths (insert and
  merge) advance `epoch_hot`.
- `internal/cache/c4_test.go` — epoch stamping, singleflight, nil driver.
- `internal/store/storetest/storetest.go` — six new subtests inherited by both
  backends: dedupe-key idempotency, eight concurrent writers, supersession on
  accept, forgotten source blocks accept, budget refuses overspend (including 20
  concurrent charges granting exactly the affordable count), job leased once.

## M5 — not measurable here

M5 (knowledge update / abstention ≥ 70%) **was not produced**, and the number is
unavailable rather than failed:

1. `tools/memeval` rejects every judge except `none` (`main.go:49`), and M5 is
   stored as a `*string` filled by `notMeasured(reason)`. There is no scorer.
2. `tools/memeval` and `test/eval/data/**` are outside this task's write scope.
3. No chat model provider is configured on this host, so an M5 answerer could not
   run even with a judge.

What was measured instead, with the extraction path on and a heuristic-only
extractor, 25 samples per dataset:

| Dataset | Query shape | Pass | Mean hits |
|---|---|---|---|
| knowledge-update | all terms (AND) | 3/25 (12.0%) | 0.2 |
| knowledge-update | any term (OR) | 23/25 (92.0%) | 2.5 |
| abstention | all terms (AND) | 25/25 (100.0%) | 0.0 |
| abstention | any term (OR) | 3/25 (12.0%) | 1.3 |

The two shapes are complementary: precision against recall. That is exactly the
trade-off a judge resolves and a hit-count cannot, so the numbers are recorded as
a tier regression signal, not as M5. Baseline for comparison
(`reports/eval-2026-11-04-p0-baseline.md`): `knowledge_update_top1_contains_answer`
0.320, `empty_result_rate` 0.000 over 50 samples.

## Concerns

1. **`SECURITY DEFINER` and RLS.** `claim_jobs` and `take_budget` run as their
   owner. Under `FORCE ROW LEVEL SECURITY` they see rows only when that owner is
   superuser or `BYPASSRLS` — the documented `HUB_ADMIN_DB_URL` path, same as
   `pending_work`. A deployment that runs migrations as a non-superuser must
   grant `BYPASSRLS` to the owner or the worker will starve silently. The PG
   integration suite covers the current path.
2. **SQLite is single-connection.** The worker never holds a transaction across a
   model call, but a long extraction still serialises against writes on an
   embedded deployment. Acceptable for a desktop hub; worth revisiting if a
   single SQLite file must serve many concurrent writers.
3. **No embedder on the CLI path.** `memhub extract` runs tiers 2–3 on text
   similarity only. Cosine dedupe is active in `serve`, where an embedding
   profile exists.
4. **Deferred:** filling `entities`/`fact_entities` from accepted candidates and
   adding a graph source to retrieval were in the phase text but live in
   `internal/retrieve/**`, which this task must not touch. Candidate kinds
   `fact|profile|decision` are already emitted and stored, so the graph work is a
   consumer-side change.
5. **Auto-accept is off by default** (`Rules{AutoAccept:false, MinConfidence:0.9}`).
   That is a deliberate default, not an incomplete feature: a wrong fact that is
   recalled is worse than a late one.
6. `go test -tags=integration ./test/e2e` failed once with `TestPerfRecall`
   p95 173 ms > 100 ms while a PostgreSQL suite was running in the same moment;
   run alone it reports p95 73.9 ms and passes. Host contention, not a regression
   from this phase, but the perf budget is tight enough to make parallel test
   runs unreliable.
