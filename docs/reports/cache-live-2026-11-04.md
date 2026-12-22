> **Historical (2026-12-17).** The harness adapters, cache hints per provider and LangGraph package this report measured were removed; mem-hub now integrates through the generic [client contract](../client-contract.md). Kept as a record of past measurements.

# Cache measurement — 2026-11-04

Purpose: replace the P0 placeholder ("single run, one model") with a repeatable
measurement of the two cache questions the docs ask: how much of the prefix the
assembly keeps stable, and what the provider actually reports back.

- Machine: Windows 11, 13th-gen mobile CPU, 32 GB RAM. No GPU involvement.
- Date/time zone: 2026-11-04, Asia/Saigon.
- Client: Claude Code CLI (`claude`) signed in with a subscription, model
  `haiku`, tools disabled, no session persistence.
- Generators: `tools/prefixeval` (20 turns × 2 arms, 120 rules) and
  `scripts/prefix-cache-live.ps1`.
- Provider probe: `tools/cacheprobe -live -runs 3 -providers gemini` against
  Vertex AI, `gemini-2.5-flash`.

## 1. Prefix ratio through Claude Code

`go run ./tools/prefixeval -turns 20 -rules 120 -out .tmp/prefixeval`, then one
run per arm with `powershell -NoProfile -ExecutionPolicy Bypass -File
./scripts/prefix-cache-live.ps1 -Arm <arm> -Dir .tmp/prefixeval -Model haiku
[-Blocks]`.

Ratio = `cache_read_input_tokens / (input_tokens + cache_read_input_tokens +
cache_creation_input_tokens)` per turn, aggregated over turns 1..n; "excluding
cold turn" drops turn 0.

| Arm | Breakpoint | All turns | Excluding cold turn |
|---|---|---|---|
| memhub (stable blocks [1]–[5] first) | explicit `cache_control` after the stable blocks (`-Blocks`) | **0.824** | **0.858** |
| naive (facts first) | explicit `cache_control` after the stable blocks (`-Blocks`) | **0.164** | **0.164** |
| memhub | none (text injected as system prompt, host decides) | **0.230** | **0.239** |

Reading:

1. With the assembly owning the request and placing one breakpoint after the
   stable blocks, 82–86% of the input is served from cache; putting volatile
   facts first collapses that to 16%. The ordering is what earns the ratio, not
   the amount of text.
2. Through the real Claude Code hook the adapter cannot place a marker: the
   injected text lands in the conversation and Claude Code's own breakpoints
   decide what is stable. That path measures 0.230 / 0.239 — the same order as
   the P0 "no-breakpoint" arms. A host that lets the adapter control the request
   (LangGraph-style middleware, or a client that sends blocks itself) can reach
   the 0.824 number; a hook-only host cannot, whatever the assembly does.
3. The earlier P0 figure (0.814 / 0.848) reproduces within run-to-run noise, so
   the P0 gate `prefix_cache_ratio ≥ 0.60` holds for the assembly and does not
   hold for hook-only injection.

## 2. Vertex AI implicit caching

| Arm | Runs (cached/input) | Mean | Stddev | cache_write_tokens |
|---|---|---|---|---|
| memhub, implicit | 0.185, 0.000, 0.000 | 0.062 | 0.107 | 0 |
| naive, implicit | 0.000, 0.000, 0.000 | 0.000 | 0.000 | 0 |

Gemini's implicit cache hit on one of three runs and never wrote a cache
entry. It is best-effort, as §9.2 of `adapter-contract.md` now states; the
reliable Gemini path is the explicit `cachedContent` object the host creates,
which the P0 probe measured at 0.985–0.990 cached per turn.

Providers not run: Anthropic API, OpenAI, DeepSeek, Qwen. No keys exist in this
environment, so §9.2 keeps them at "profile" rather than "measured".

## 3. Reproduce

```powershell
go run ./tools/prefixeval -turns 20 -rules 120 -out .tmp/prefixeval
powershell -NoProfile -ExecutionPolicy Bypass -File ./scripts/prefix-cache-live.ps1 `
  -Arm memhub -Dir .tmp/prefixeval -Model haiku -Blocks
powershell -NoProfile -ExecutionPolicy Bypass -File ./scripts/prefix-cache-live.ps1 `
  -Arm naive -Dir .tmp/prefixeval -Model haiku -Blocks
```

`-Blocks` sends the stable prefix as one content block carrying
`cache_control {type: ephemeral, ttl: 1h}`; without it the script passes the
prefix as the system prompt and lets the host cache.

Vertex:

```powershell
$env:MEMHUB_PROBE_GEMINI_VERTEX_SA = '<service-account json path>'
$env:MEMHUB_PROBE_GEMINI_MODEL = 'gemini-2.5-flash'
go run ./tools/cacheprobe -live -runs 3 -providers gemini -out .tmp/cacheprobe-vertex-3runs.json
```

The probe reads the service-account file by path, signs a JWT with the standard
library, and never prints the key or the token.

## 4. Limits

- One model (`haiku`) and one provider account; the numbers describe the cache
  layout, not a model.
- 20 turns; a longer session amortizes the cold turn further.
- Costs: 40 short haiku turns per `-Blocks` pair, a few cents. `-live` cacheprobe
  runs are paid.
