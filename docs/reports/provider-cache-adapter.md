> **Historical (2026-12-17).** The harness adapters, cache hints per provider and LangGraph package this report measured were removed; mem-hub now integrates through the generic [client contract](../client-contract.md). Kept as a record of past measurements.

# Provider cache adapter — implementation report

Plan: `plans/261104-1356-p0-provider-cache-adapter/plan.md` (phases 1–6 done). Follow-up in the same day: live Gemini (Vertex AI), live Claude Code, line-ending normalisation.

## Delivered

| Phase | Result |
|---|---|
| 1 | `assemble.Hint` (stable blocks system..summary, `prefix_hash`, `volatile_from`); `cache.hint` in recall response |
| 2 | `internal/cachehint`: `providers.v1.json` (anthropic/openai/gemini/deepseek/qwen), `Plan`/`ParseUsage`/`Validate`, shared `vectors.v1.json` |
| 3 | `adapter.json` `cache` + `recall` blocks, validated; old config loads unchanged |
| 4 | Claude Code hook injects recall via `additionalContext` (opt-in, fail-open, default 1500 ms) |
| 5 | `tools/cacheprobe` (dry run default, `-live` gated by env), now with Vertex AI service-account auth |
| 6 | Docs: `adapter-contract.md` §9, `adapters/claude-code.md` §2.1, `testing.md` §16 |

## Live results (2026-11-04)

### Gemini on Vertex AI (project from the supplied key file, `gemini-2.5-flash`, `us-central1`)

| Mode | Result |
|---|---|
| `explicit` (host-created `cachedContents`, request carries `cachedContent` + volatile contents) | **cached 9757 of ~9.9k input = 0.985–0.990 on every turn** (3 turns, through `buildRequest`). Parameter `cachedContent` and field `usageMetadata.cachedContentTokenCount` confirmed. Cache creation once took >90 s on a cold call. |
| `auto` / implicit, stable-first prompts (6 turns × 1 run, 8 s delay) | **0.000** both arms; no `cachedContentTokenCount` field returned |
| `auto`, identical request repeated | one of two repeats hit (8168–9189 cached of 9838); a third repeat missed |
| `auto`, append-only growth / tail-only change | no hit |
| `gemini-2.0-flash-001` | HTTP 404 on this project |

Reading: [Inference] implicit caching here is best-effort and did not reward a shared prefix with a changing tail, so for Gemini the reliable path is `explicit`. One account, one model, small samples. Evidence: `plans/reports/cacheprobe-gemini-vertex-implicit.json`, tests in `tools/cacheprobe/vertex_live_test.go`. The service-account file was read only by the probe; its content, the signed assertion and the token are never printed.

### Claude Code 2.1.318 (haiku) through the hook

`MEMHUB_LIVE_CLAUDE=1 go test ./test/e2e -run LiveClaudeCode -v -count=1` (24 s, a few cents): embedded hub seeded with a profile and a fact holding a random codename; `claude -p` with tools disabled. Without recall the model cannot name the codename; with recall enabled it answers with it, and the profile preference ("one short sentence") is honoured. This verifies the `additionalContext` shape and the SessionStart/UserPromptSubmit flow end to end. Provider prefix-cache reuse of the injected text is still unmeasured.

Hub behaviour found while testing (existing, not changed): a profile is matched on exact `agent_id` (a profile with an empty `agent_id` is not returned to an agent-scoped recall), and fact recall is a whole-query phrase match over FTS5, so natural-language prompts rarely recall facts.

## Improvements

- `.gitattributes`: `*.go`, `*.sql`, `*.json`, `*.sh`, `*.y(a)ml`, `Makefile` check out as LF (index was already LF; `core.autocrlf=true` produced CRLF working files that `gofmt` flagged). 25 tracked files converted in the working tree; `git diff --stat` unchanged. `gofmt -l .` is now empty.
- `cacheprobe`: Vertex AI auth (`MEMHUB_PROBE_GEMINI_VERTEX_SA`), explicit-cache requests omit `systemInstruction`.
- Profile notes updated with the measured Gemini behaviour; remaining `unverified` items trimmed to what was not exercised.

## Verification

`gofmt -l .` empty; `go vet ./...` (also `-tags=integration`) clean; `syncschema -check` clean; `go test ./... -count=1` ok; `go test -p 1 -tags=integration ./...` against `pgvector/pgvector:pg16` ok (container stopped). Temporary hub on :18080 stopped.

## Not verified

- Live runs for OpenAI, Anthropic API, DeepSeek, Qwen (no keys supplied).
- Gemini Developer API endpoint (`generativelanguage.googleapis.com`); other Gemini models; the cacheprobe `-live` path with `explicit` (the probe does not create cache objects; only the live test does).
- Prefix-cache reuse of text injected by the Claude Code hook.
- Cache-write tokens are not tracked (`tokens.cached_input` only).

## Unresolved questions

1. Keys for OpenAI, Anthropic API, DeepSeek or Qwen to extend the live runs?
2. Fact recall is a whole-query phrase match; should injection use a keyword/OR query (retrieval change) so natural prompts recall facts?
3. Profile recall is exact on `agent_id`; should an agent-scoped recall also see a user-wide (empty `agent_id`) profile?
4. Enable recall injection by default now that it is verified live?
5. Is `cache_write_input` needed in the event schema?
6. Commit as one change, or split (line-ending normalisation separately)?
