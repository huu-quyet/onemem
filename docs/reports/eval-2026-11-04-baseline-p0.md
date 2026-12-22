# Evaluation report: baseline-p0

> **Mislabelled, not a P0 baseline.** Despite its tag, this run was measured on
> post-P0 fused code (commit `bf28c1c`, source `fused: fact + journal`), not on
> the P0 lexical retrieval path. The true P0 lexical baseline is
> [eval-2026-11-04-p0-baseline.md](eval-2026-11-04-p0-baseline.md) (commit
> `e54f987`). The file keeps its name so existing links stay valid; new P0
> baselines are produced with `memeval -lexical-baseline`.

Generated 2026-11-04T14:54:21Z from commit `bf28c1cc1adb4c57fc50bae4e9d186e18e3c9afe` (dirty worktree) on windows/amd64 (13th Gen Intel(R) Core(TM) i7-13620H, 16 cores, 31.7 GiB RAM), Go go1.27.1.

Dirty paths at measurement time: M docs/api.md, M docs/configuration.md, M docs/identity-modes.md, M docs/operations.md, M docs/security.md, ?? internal/httpserver/compact_idempotency_test.go.

Backend: **sqlite** (one SQLite database file per evaluated instance, deleted after the pass). Policy `a85d9edf83eb`, retrieval top-k 10, budget 4000 tokens, source: fused: fact + journal (embedding provider none), judge: none, seed 42, 3 repeated runs.

| Metric | Value | Spread | Samples |
|---|---|---|---|
| M1 Recall@10 (session) | 100.0% | 0.0 pp | 3 |
| M3 token ratio (injected/full) | 256.5% | 0.0 pp | 3 |
| M4 recall latency p95 | 4.4 ms (mean of runs, p50 2.7 ms) | ±0.5 ms | 150 |

M2/M5/M6: not measured: no model-backed judge is configured (judge=none)

## Per dataset

| Dataset | Instances | M1 | M3 | M4 p95 (ms) |
|---|---|---|---|---|
| abstention | 50 | n/a | 248.0% | 4.0 |
| knowledge-update | 50 | 100.0% | 286.9% | 4.5 |
| skill-procedure | 50 | 100.0% | 232.5% | 4.5 |

## Diagnostics

- `abstention_empty_result_rate`: 0.080
- `abstention_samples`: 50.000
- `empty_result_rate`: 0.027
- `knowledge_update_samples`: 50.000
- `knowledge_update_top1_contains_answer`: 0.320

## Limitations

- M4 is the mean of three sequential /v1/recall calls per instance; a single call can fall below the host timer resolution.
- Event timestamps are rebased into the six hours before the run because P0 rejects events more than 24h from server time; dataset-relative order is preserved, absolute dates are not.
- M3 compares injected context tokens with the full conversation text; the hand-written sets are shorter than the recall budget, so their ratio is not comparable with long conversations.
- Facts are projected only from note events, so a fact-only retrieval build scores the empty-retrieval floor on turn-only datasets; retrieval_source records which path the measured run actually used.
