# Evaluation report: p0-all

Generated 2026-11-04T14:47:30Z from commit `e54f987e5c2ab526e093ee045067fc453ae0d9cb` (dirty worktree) on windows/amd64 (13th Gen Intel(R) Core(TM) i7-13620H, 16 cores, 31.7 GiB RAM), Go go1.27.1.

Backend: **sqlite** (one SQLite database file per evaluated instance, deleted after the pass). Policy `a85d9edf83eb`, retrieval top-k 10, budget 4000 tokens, source: lexical-fts: fact index only, judge: none, seed 42, 1 repeated runs.

| Metric | Value | Spread | Samples |
|---|---|---|---|
| M1 Recall@10 (session) | 94.0% | 0.0 pp | 1 |
| M3 token ratio (injected/full) | 269.9% | 0.0 pp | 1 |
| M4 recall latency p95 | 2.2 ms (mean of runs, p50 0.9 ms) | ±0.0 ms | 50 |

M2/M5/M6: not measured: no model-backed judge is configured (judge=none)

## Per dataset

| Dataset | Instances | M1 | M3 | M4 p95 (ms) |
|---|---|---|---|---|
| knowledge-update | 50 | 94.0% | 269.9% | 2.2 |

## Diagnostics

- `empty_result_rate`: 0.000
- `knowledge_update_samples`: 50.000
- `knowledge_update_top1_contains_answer`: 0.320

## Limitations

- M4 is the mean of three sequential /v1/recall calls per instance; a single call can fall below the host timer resolution.
- Event timestamps are rebased into the six hours before the run because P0 rejects events more than 24h from server time; dataset-relative order is preserved, absolute dates are not.
- M3 compares injected context tokens with the full conversation text; the hand-written sets are shorter than the recall budget, so their ratio is not comparable with long conversations.
- Facts are projected only from note events, so a fact-only retrieval build scores the empty-retrieval floor on turn-only datasets; retrieval_source records which path the measured run actually used.
