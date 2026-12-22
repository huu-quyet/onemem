# mem-hub · Positioning

This document is the short version used for the logo, the README and social
previews. The product overview and the design spec remain the source of truth
(internal, not published).

## One line

mem-hub is a **framework-neutral, self-hosted external memory layer** for coding
agents.

## Three lines

1. Remembers longer. Never breaks the cache.
2. Five memory stores, one `Event` v1 contract.
3. Append-only, cache-first, no control plane.

## Problem

- **Long conversations make agents worse.** LongMemEval (ICLR 2025) measures
  roughly 30% accuracy loss as context grows. Stuffing the full history into the
  prompt is both expensive and wrong.
- **Memory is locked to the framework.** Claude Code hooks, Codex CLI hooks, Pi
  ExtensionAPI, LangGraph `BaseStore` — each has its own shape, so changing host
  loses the memory.
- **Four memory shapes forced into one vector store.** Session logs, time-aware
  facts, user profiles and procedures do not share a physical shape.
- **Memory tokens are eaten by prompt-cache misses.** Every time block order
  changes, input cost rises 3–10×.

## Five differences

1. **Framework neutrality through the `Event` envelope, not through a clever
   adapter.** Four hosts emit the same envelope; adding a host is one adapter of
   ≤400 lines and never touches the core.
2. **Five stores, not one.** Episode log (immutable), temporal graph (facts with
   time), profile document (hand-editable), skill registry (executable
   capability), procedure registry (how to handle something). Each store has its
   own physical shape.
3. **Cache-first from P0.** Six caches C1–C6 and a fixed block order;
   `prefix_cache_ratio ≥ 0.60` is a regression test, not a dashboard.
4. **Procedural ≠ Skill.** "What an agent *can* do" and "in what order this
   *should* be done" are two registries, two schemas, two lifecycles.
5. **Measured with standard benchmarks.** LongMemEval (primary), LoCoMo,
   MemoryAgentBench; milestones M1–M6 ship with a harness you can rerun.

## Compared with other approaches

Assessed from public documentation as of 11/2026 and against mem-hub's own
criteria; this is not an independent benchmark. Products change fast — re-read
their docs before quoting.

| | `CLAUDE.md` + hooks | Memory SaaS (mem0, Zep) | Agent runtime (Letta) | Framework store (LangGraph `BaseStore`) | mem-hub |
|---|---|---|---|---|---|
| One data contract for many hosts | ✗ one shape per host | ◐ per-host SDK, own data model | ✗ bound to runtime | ✗ bound to framework | ✓ `Event` v1 |
| Number of memory stores | 1 markdown file | 1–2 (vector, sometimes + graph) | 1 memory block | 1 key-value/vector | 5 separate stores |
| Immutable journal, audit/forget/export | ✗ | ◐ version-dependent | ✗ | ✗ | ✓ first-class from P0 |
| Cache-first, stable prefix as a test | ✗ | ✗ | ✗ | ✗ | ✓ `prefix_cache_ratio ≥ 0.60` |
| Skill ≠ procedure | ✗ | ✗ | ◐ block inside prompt | ✗ | ✓ two registries |
| Self-host, no control plane | ✓ | ◐ OSS build, still hosted-leaning | ✓ | ✓ | ✓ no phone-home |
| Measured with standard benchmarks | ✗ | ◐ selective publication | ◐ | ✗ | ✓ harness + report |
| Ships an agent runtime / replaces vector DB | ✗ | ✗ | ✓ runtime | ✗ | ✗ deliberately not |

Read the table correctly: mem-hub is **not** better in every cell. It is a
memory layer, not a runtime, not a vector DB, not a service with an SLA.

## What the logo tells

| Shape | Meaning | Difference it maps to |
|---|---|---|
| Vertical rail | Append-only journal, the part that is never edited | #2, #3 (audit, rebuild) |
| Three blocks in order | Blocks in the prompt, fixed order | #3 prefix cache |
| Shortening blocks | Volatile tail shrinks toward the end | #3 token cost |
| Rail longer than the blocks | More will be written, nothing closes | #1 new host without touching the core |

The shapes deliberately avoid the industry's familiar iconography (brain, spark,
node graph): those cannot express what is different here — order and immutability.

## How to verify

| Milestone | Content | Threshold |
|---|---|---|
| M1 | session Recall@10 (LongMemEval_S) | ≥ 85% |
| M2 | QA score vs full-context | +5 points |
| M3 | tokens per turn vs full-context | ≤ 40% |
| M4 | p95 recall | ≤ 100ms |
| M5 | skill/procedure hit rate | ≥ 70% / ≥ 70% |
| M6 | vs public baseline | ≥ median |

These are **P0–P1 targets**, not results. Publishing a number requires a harness
and fixtures that can be rerun — otherwise that number does not belong in brand
material.

## When not to use it

- You need an SLA, DPA or billing → mem-hub deliberately does none of it.
- You need multi-modal, fine-tuning or a full admin UI → outside v1 scope.
- You need to replace a vector DB/search engine → mem-hub uses them, it does not
  compete with them.
- You use a single host, forever → `CLAUDE.md` is enough.
