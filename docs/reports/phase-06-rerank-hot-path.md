# Phase 6 rerank and hot path — latency report

Date: 2026-11-04
Machine: Windows 11, Intel Core i7-13620H, 32 GB RAM
Go: 1.27.1 windows/amd64

## What was measured

`/v1/recall` end to end through the HTTP handler, over loopback, in-process
SQLite backend, 60 seeded journal events, `budget_tokens=4000`:

| Series | Policy | Cache | Reranker |
|---|---|---|---|
| baseline | default (Phase 4) | disabled (`none`) | none |
| rerank | `retrieval.rerank{enabled, top_in:20, top_out:8, timeout_ms:150}` | disabled (`none`) | stub, 20 ms per call |
| c6_hit | `retrieval.c6.enabled` | LRU, warm key | none |
| c6_miss | `retrieval.c6.enabled` | LRU, unique query per sample | none |

The C3 retrieval cache is disabled for the baseline and rerank series so every
sample performs the full retrieval path. The C6 series uses an LRU cache; the
hit series warms one key, the miss series varies the query so each sample misses
both C6 and C3.

The reranker is a **stub**, not a real cross-encoder: it sleeps 20 ms and
returns descending scores without changing the order. This host has no
OpenAI-compatible rerank server (see
[localmodel-spike-2026-11-04.md](localmodel-spike-2026-11-04.md)), so the
20 ms figure stands in for a local reranker in the 15–30 ms p50 band. The
number to read is the delta over baseline, not an absolute model latency.

Harness: `MEMHUB_LATENCY=1 go test ./internal/httpserver -run TestRecallLatencyProfile -v`
(40 samples per series, 3 independent runs, fresh database per run).

## Results

Mean ± standard deviation of the per-run means, and the worst p95 of the three
runs:

| Series | mean (ms) | run stddev (ms) | worst p95 (ms) |
|---|---|---|---|
| baseline (no rerank) | 2.19 ± 0.06 | 0.42–0.66 | 3.43 |
| rerank (stub 20 ms) | 31.36 ± 0.41 | 2.61–5.38 | 37.06 |
| C6 hit | 0.256 ± 0.006 | 0.26–0.30 | 0.56 |
| C6 miss | 2.97 ± 0.12 | 0.53–1.11 | 4.99 |

Per-run detail:

| Run | baseline mean / p95 | rerank mean / p95 | C6 hit mean / p95 | C6 miss mean / p95 |
|---|---|---|---|---|
| 1 | 2.26 / 3.43 | 31.30 / 36.64 | 0.26 / 0.56 | 3.12 / 3.83 |
| 2 | 2.14 / 2.66 | 30.98 / 35.44 | 0.26 / 0.55 | 2.92 / 4.99 |
| 3 | 2.17 / 3.21 | 31.80 / 37.06 | 0.25 / 0.53 | 2.88 / 4.91 |

## Against the thresholds

- Recall p95 without rerank ≤100 ms: **3.43 ms worst**, met with headroom.
- Recall p95 with rerank ≤150 ms: **37.06 ms worst**, met. The stub contributes
  20 ms; even a real reranker twice as slow would stay under the threshold at
  this result-set size.
- C6 hit is served before retrieval, so it costs the handler plus one cache
  read: 0.56 ms worst p95.
- C6 miss pays the C6 lookup plus the normal retrieval: 4.99 ms worst p95,
  about 1.5 ms over baseline (key build, envelope decode, write-back).

## Caveats

- The stub does not execute a model, so these numbers do not measure a real
  cross-encoder. A local reranker on the same host still needs to be measured
  once one is available; rerun the harness with `WithReranker` pointing at it.
- Loopback HTTP and in-process SQLite are faster than a networked deployment.
  Compare series deltas, not absolute values, across machines.
- The sample count is 40 per series; p95 is the 38th ordered sample, so the tail
  is indicative rather than a precise percentile.

## Real local reranker — 2026-11-13

Replaces the stub caveat above with a measured cross-encoder. Machine: Windows
11, i7-13620H, 31.7 GiB, NVIDIA GeForce RTX 4060 Laptop 8188 MiB (driver
610.78), Go 1.27.4. Reranker `gpustack/bge-reranker-v2-m3-GGUF`
`bge-reranker-v2-m3-Q8_0.gguf` on `llama-server --reranking -ngl 99 -c 8192
-ub 2048 -b 2048` (llama.cpp b12209), wired through `retrieve.NewHTTPReranker`
exactly as `memhub serve` does (`tools/memeval -rerank`). Chat and embedding
models stayed resident on the same GPU. Spike details (direct latency, VRAM,
vi/en ranking): [localmodel-spike-2026-11-13.md](localmodel-spike-2026-11-13.md).

Direct `/v1/rerank`, 20 documents: p95 **105.6 ms** at ~300-char snippets,
**227.5 ms** at ~850-char turns.

Recall through `/v1/recall` (`tools/memeval`, SQLite, top_in 20, top_out 10):

| Dataset | Rerank | Deadline | M1 Recall@10 | p50 / p95 | Fallbacks | Report |
|---|---|---|---|---|---|---|
| vi/en shared + cross (200 × 3 runs) | off | — | 77.5% | 3.3 / 7.9 ms | — | [lexical](eval-2026-11-13-vi-en-lexical.md) |
| vi/en shared + cross | on | 150 ms | 78.0% | 39.2 / 78.5 ms | 31–32* | [rerank](eval-2026-11-13-vi-en-rerank-bge.md) |
| vi/en shared + cross | on | 2000 ms | 78.0% | 39.1 / 79.1 ms | 31* | [relaxed](eval-2026-11-13-vi-en-rerank-bge-relaxed.md) |
| LongMemEval_S first 50 | off | — | 100% | 21.7 / 36.7 ms | — | [lme50](eval-2026-11-13-lme50-norerank.md) |
| LongMemEval_S first 50 | on | 150 ms | 100% | 173.5 / 200.6 ms | **50/50** | [lme50 rerank](eval-2026-11-13-lme50-rerank-bge.md) |
| LongMemEval_S first 50 | on | 2000 ms | 100% | 313.7 / 403.2 ms | 1/50 | [lme50 relaxed](eval-2026-11-13-lme50-rerank-bge-relaxed.md) |
| LongMemEval_S 500 | off | — | 87.6% | 29.1 / 66.3 ms† | — | [lme](eval-2026-11-13-longmemeval-s-fused.md) |
| LongMemEval_S 500 | on | 2000 ms | **91.7%** | 384.6 / 750.4 ms | 25/500 | [lme rerank](eval-2026-11-13-longmemeval-s-rerank-bge-relaxed.md) |

\* Exactly the instances with no candidates (empty-result rate 0.155 × 200):
`retrieve.rerank` reports `rerank_disabled` when there is nothing to rerank,
so these are not model failures. † Measured while another run shared the CPU.

### Against the thresholds

- p95 without rerank ≤ 100 ms: met on every set (7.9–66.3 ms).
- p95 with rerank ≤ 150 ms: **met on short fact snippets (78.5 ms), missed on
  conversational turns.** On the 50 LongMemEval instances every rerank fell back at the 150 ms deadline (none at 2000 ms but one),
  so recall returns the RRF order plus `rerank_disabled` and still pays the
  deadline (p95 200.6 ms). With the deadline relaxed the reranker works but p95
  is 403–750 ms.
- Quality: rerank cannot add candidates, so it does not help cross-lingual
  misses (vi/en 77.5% → 78.0%); on LongMemEval_S it lifts M1 from 87.6% to
  91.7% (+4.1 pp), but only at a latency the hot path cannot afford on this GPU.
- Decision unchanged: rerank stays off by default. Enabling it on this class of
  hardware needs shorter documents (fact statements, not raw turns) or a
  smaller/faster reranker; the stub table above stays as the handler-overhead
  reference only.

## Hot-path fixes and the §11 measurement — 2026-11-13 (later)

Same machine and servers as the section above, except the embedding server is
`llama-server --embedding --parallel 4 --kv-unified` on port 8901 (direct, not
behind `unsloth run`) and the reranker runs `--parallel 20 --kv-unified`.

### What changed

| Fix | Code | Test |
|---|---|---|
| The reranker reads a bounded excerpt per candidate: `retrieval.rerank.max_doc_chars` (default 240, 64–2000, a project policy can only lower it); the excerpt is the whole-word window with the most query terms | `internal/retrieve/rerank_excerpt.go`, `rerank.go`, `internal/policy` | `rerank_excerpt_test.go`, `policy_test.go` |
| The query is embedded once per recall: retrieval and the registry share a request-scoped memo over the C5 embedder | `internal/modelclient/query_memo.go`, `internal/httpserver/recall.go`, `prewarm.go` | `query_memo_test.go`, `TestRecallEmbedsTheQueryOnce` |
| An empty fused list reports no degrade code (it reported `rerank_disabled`); a missing reranker still reports it | `internal/retrieve/rerank.go` | `rerank` tests in `internal/retrieve` |
| SQLite read connections map the file (`mmap_size` 256 MiB) instead of each re-reading pages into a 2 MiB cache | `internal/migrate/sqlite.go` | `TestReadPoolMapsTheFile`, `TestMappedReadPoolSeesTheFileGrow` |
| An opt-in §11 test with the real models | `test/e2e/perf_rerank_local_test.go` | `TestPerfRecallLocalRerank` |

Deadline and fallback semantics are unchanged (150 ms, fused order plus
`rerank_disabled`). The 50 ms query-embedding default is kept: its only
measured breach was the `unsloth run` proxy (query p95 110–137 ms against
39–63 ms from `llama-server` directly), and on the direct server the §11 runs
below report no `embed_timeout` on an idle host.

### Direct `/v1/rerank` cost by document length

20 LongMemEval_S turns per call, 30 calls, prefix of N characters:

| Chars (mean) | `--parallel 4` p50 / p95 | `--parallel 20 --kv-unified` p50 / p95 | 20:24, GPU held at 780 MHz, p50 / p95 |
|---|---|---|---|
| 855 (full) | 252.0 / 319.1 | 293.7 / 365.2 | 625.7–648.3 / 763.0–768.0 |
| 470 | 170.7 / 231.0 | 166.9 / 187.1 | 369.1–393.0 / 408.8–441.7 |
| 352 | 141.6 / 162.7 | 155.8 / 191.6 | 284.1–296.9 / 329.0–333.7 |
| 237 | 102.2 / 129.2 | 94.5 / 143.7 | 203.2–206.1 / 236.0–248.6 |
| 160 | 109.8 / 149.4 | 72.6 / 105.9 | 152.4–156.1 / 179.2–212.5 |

The last column was measured after the M5 runs, when `nvidia-smi` showed the
GPU at 780 MHz under 93% load at ~20 W (power limit 85 W, 890 s of accumulated
software thermal slowdown); every call took about twice as long. The clock was
not changed (it is a host setting).

### `TestPerfRecallLocalRerank` on the §11 corpus

10k turns, 2k notes, 200 entities, 50 skills, 50 procedures; 2000 facts and
100 registry rows embedded with `embeddinggemma-2` (768-dim); query
`"PostgreSQL <n>"` distinct per sample; 20 warm-ups, then 100 alternating
off/on recalls. Policy = shipped default plus `rerank{enabled}` (top_in 20,
top_out 8, 150 ms, 240 chars). Every run with the final code:

| Batch | Ingest avg (ms) | p95 no rerank (ms) | p95 rerank (ms) | Result |
|---|---|---|---|---|
| A | — | 32.7 | 56.5 | pass |
| A | — | 34.7 | 64.6 | pass |
| B | — | 90.1 (p50 23.1) | 156.9 (p50 48.3) | **fail** (tail) |
| B | — | 34.9 | 59.0 | pass |
| B | — | 32.8 | 59.2 | pass |
| C | — | 38.6 | 64.2 | pass |
| C | ~88–96 | 144.1–238.9 | 194.9–238.8 | **fail** ×4 |
| D (chat model stopped, GPU throttled) | 95.5 | 193.8 | 277.4 | **fail** |
| D | 45.7 | 60.5 | 104.3 | pass |
| D | 47.1 | 39.4 | 99.5 | pass |

Rerank only (no embedding): 10.5 / 34.0 ms and 72.1 / 143.4 ms, both pass.
No run had a rerank fallback on the §11 query. In batch C the four failing
runs are reported as a range. Ingest is the load indicator: it does no model
work, and it doubled (88–96 ms against 43–47 ms) in every failing run but the
tail in batch B. Those runs also failed the no-rerank ceiling, so the breach is
host contention, not the rerank stage. The source of the load was not
identified; it was not one of the processes started for this measurement.

The SQLite mapping was A/B tested in batch D with a scratch binary built with
`mmap_size(0)`, alternating with the final binary: idle-host runs gave no-rerank
p95 60.8–61.1 ms and rerank p95 120.5–122.7 ms without the mapping, against
39.4–60.5 and 99.5–104.3 ms with it (p50 42 → 31–33 ms). One run of each binary
was loaded and failed. An earlier single A/B (255 → 35 ms) was confounded by
that load and is withdrawn.

### LongMemEval_S turns at the 150 ms deadline (first 50, batch D conditions)

| Rerank | max_doc_chars | M1 | p50 / p95 | Fallbacks | Report |
|---|---|---|---|---|---|
| off | — | 100% | 37.0 / 60.1 ms | — | [off](eval-2026-11-13-lme50-norerank-r3.md) |
| on | 2000 (≈ full text) | 100% | 198.1 / 219.0 ms | 50/50 | [full](eval-2026-11-13-lme50-rerank-bge-fulltext2000.md) |
| on | 240 | 100% | 205.1 / 253.6 ms | 48/50 | [excerpt](eval-2026-11-13-lme50-rerank-bge-excerpt240.md) |

With the GPU held at 780 MHz the reranker needs ~200 ms per call even at 240
characters, so conversational turns still fall back at the deadline. At the
earlier full clock the same length measured p95 129–144 ms direct, which is
at the deadline before the hub's own overhead. Rerank on long turns therefore
stays off by default.

### Against the thresholds

- §11 dataset, idle host (ingest 43–47 ms): **p95 ≤ 100 ms without rerank and
  ≤ 150 ms with rerank in every run** (no rerank 32.7–60.5 ms, rerank
  56.5–104.3 ms, 7 runs with embedding, 2 without), including batch D, where
  the rerank stage cost about 60 ms per recall instead of about 25 ms.
- §11 dataset, loaded host: 6 of 13 embedding runs failed, 5 of them with
  ingest doubled and both ceilings exceeded. The criterion is met on an idle
  host only, the same condition `TestPerfRecall` documents in
  `docs/testing.md` §11.
- Conversational turns (LongMemEval) at 150 ms: not met; 48–50 of 50 fall back.

Commands:

```sh
MEMHUB_PERF_LOCAL_RERANK=1 MEMHUB_PERF_LOCAL_EMBED=1 HUB_MODEL_RERANK_PROVIDER=llama_server \
HUB_MODEL_RERANK_BASE_URL=http://127.0.0.1:8902/v1 HUB_MODEL_RERANK_MODEL=bge-reranker-v2-m3-Q8_0 \
HUB_MODEL_EMBED_PROVIDER=llama_server HUB_MODEL_EMBED_BASE_URL=http://127.0.0.1:8901/v1 \
HUB_MODEL_EMBED_MODEL=embeddinggemma-2-UD-Q4_K_XL HUB_MODEL_EMBED_DIM=768 \
go test -count=1 -run 'TestPerfRecallLocalRerank$' -v -timeout 30m ./test/e2e/
go run ./tools/memeval -dataset .tmp/eval-data/longmemeval_s_cleaned.json -limit 50 -repeats 1 -rerank -tag lme50-rerank-bge-excerpt240
```
