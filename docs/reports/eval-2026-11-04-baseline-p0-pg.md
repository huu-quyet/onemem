# Evaluation report: baseline-p0-pg

> **Mislabelled, not a P0 baseline.** Despite its tag, this run was measured on
> post-P0 fused code (commit `365b162`, source `fused: fact + journal`), not on
> the P0 lexical retrieval path. No PostgreSQL run of the P0 lexical path
> exists. The file keeps its name so existing links stay valid; new P0
> baselines are produced with `memeval -lexical-baseline`.

Generated 2026-11-04T15:06:30Z from commit `365b1627b42a5ad674bfbf8863fec84d903108ea` (dirty worktree) on windows/amd64 (13th Gen Intel(R) Core(TM) i7-13620H, 16 cores, 31.7 GiB RAM), Go go1.27.1.

Dirty paths at measurement time: M docs/reports/eval-2026-11-04-baseline-p0.json, M docs/reports/eval-2026-11-04-baseline-p0.md.

Backend: **pg** (one PostgreSQL database per evaluated instance, created before the pass and dropped after it). Policy `a85d9edf83eb`, retrieval top-k 10, budget 4000 tokens, source: fused: fact + journal (embedding provider none), judge: none, seed 42, 3 repeated runs.

| Metric | Value | Spread | Samples |
|---|---|---|---|
| M1 Recall@10 (session) | 100.0% | 0.0 pp | 3 |
| M3 token ratio (injected/full) | 253.6% | 0.0 pp | 3 |
| M4 recall latency p95 | 13.6 ms (mean of runs, p50 11.0 ms) | ±0.4 ms | 150 |

M2/M5/M6: not measured: no model-backed judge is configured (judge=none)

## Per dataset

| Dataset | Instances | M1 | M3 | M4 p95 (ms) |
|---|---|---|---|---|
| abstention | 50 | n/a | 234.6% | 13.1 |
| knowledge-update | 50 | 100.0% | 286.9% | 14.1 |
| skill-procedure | 50 | 100.0% | 232.5% | 12.8 |

## Diagnostics

- `abstention_empty_result_rate`: 0.080
- `abstention_samples`: 50.000
- `empty_result_rate`: 0.027
- `knowledge_update_samples`: 50.000
- `knowledge_update_top1_contains_answer`: 0.020

## Limitations

- M4 is the mean of three sequential /v1/recall calls per instance; a single call can fall below the host timer resolution.
- Event timestamps are rebased into the six hours before the run because P0 rejects events more than 24h from server time; dataset-relative order is preserved, absolute dates are not.
- M3 compares injected context tokens with the full conversation text; the hand-written sets are shorter than the recall budget, so their ratio is not comparable with long conversations.
- Facts are projected only from note events, so a fact-only retrieval build scores the empty-retrieval floor on turn-only datasets; retrieval_source records which path the measured run actually used.
