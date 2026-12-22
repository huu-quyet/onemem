> **Historical (2026-12-17).** The harness adapters, cache hints per provider and LangGraph package this report measured were removed; mem-hub now integrates through the generic [client contract](../client-contract.md). Kept as a record of past measurements.

# Phase 10 — SDK and adapters

Date: 2026-11-04. Branch: `main`. Go 1.27.1 (windows/amd64), Python 3.13.3, Node 22.14.0.

## 1. What shipped

| Surface | Path |
| --- | --- |
| Go SDK (HTTP + embedded SQLite) | `pkg/memhub/` |
| Python SDK (typed client) | `sdk/python/memhub/` |
| Python LangGraph middleware | `sdk/python/memhub_langgraph/` |
| MCP server (`memhub mcp`) | `internal/mcp/`, `internal/cli/mcp.go` |
| OpenAPI 3.1 spec + contract test | `docs/openapi.yaml`, `internal/httpserver/openapi_test.go` |
| User-scoped export | `internal/export/`, `internal/httpserver/export.go` |
| Codex adapter | `internal/adapter/codex/` |
| Pi adapter + extension | `internal/adapter/pi/`, `adapters/pi/memhub.ts` |
| Adapter conformance suite | `internal/adapter/conformance/` |
| SDK CI | `.github/workflows/sdk.yml` |

`GET /v1/export` was previously listed as P3 in `docs/api.md`; it now exists and
the doc gained a §5.2 describing the user-scoped contract.

## 2. MCP server dependency decision

Pinned `github.com/modelcontextprotocol/go-sdk v1.8.0` (plus its
`github.com/google/jsonschema-go v0.4.3` dependency).

- **License:** the go-sdk is dual-licensed MIT / Apache-2.0 (the project is
  mid-transition; the LICENSE file grants both). `jsonschema-go` is MIT.
  `gopkg.in/yaml.v3` (used only by the OpenAPI test) is MIT / Apache-2.0. All
  compatible with this repository.
- **CGO:** the SDK declares `go 1.25.0` and is pure Go. Verified two ways:
  `CGO_ENABLED=0` is the active build mode (`go env CGO_ENABLED` → `0`), and
  `go list -deps -f '{{if .CgoFiles}}{{.ImportPath}}{{end}}'` over the MCP server
  and every other Phase-10 package printed nothing, i.e. no transitive dependency
  has CgoFiles. `go build ./pkg/memhub ./internal/mcp ./internal/adapter/...
  ./internal/export` passes with `CGO_ENABLED=0`.
- **Binary size:** a controlled pair (`plans/reports/mcp-delta/{with,without}`,
  both importing the Go SDK client; `with` also links `internal/mcp` + go-sdk),
  built with `CGO_ENABLED=0`:

  | Binary | Bytes |
  | --- | --- |
  | without MCP | 14,341,632 |
  | with MCP | 18,695,680 |
  | delta | **+4,354,048 (+30.4%)** |

  The `cmd/memhub` binary before the dependency was added measured 27,328,512
  bytes. A fresh full-CLI measurement was blocked at commit time by two
  concurrent, unrelated work-in-progress files (`internal/cli/candidates.go`,
  `internal/httpserver/extract.go`), so the table above is the reproducible
  measurement; the CLI figure should be refreshed once those land.

Tool surface: `note`, `decision`, `recall`, `forget`. `note`/`decision` are gated
by the hub's `memory.curate` scope check; `forget` defaults to `dry_run: true`.

**Human confirmation.** The server runs MCP protocol 2026-07-28, where
`Session.Elicit` cannot be called while serving a request (the SDK rejects it:
`"elicitation/create" cannot be sent while serving a request on protocol version
2026-07-28: return an InputRequests map instead (multi round-trip requests,
SEP-2322)`). The tools therefore return an `InputRequests` entry named `confirm`
and read the answer from `InputResponses["confirm"]`. A client without an
elicitation handler errors out before anything is written, so an LLM cannot
confirm its own `decision` and cannot turn `forget` into a real deletion.
`internal/mcp/mcp_test.go` proves all three cases plus a prompt-injection fixture
where hostile recalled text tries to make the model forget; it cannot.

## 3. Export is user-scoped

`export.Collect` takes the scope from the authenticated principal
(`auth.FromContext`), lists facts/sessions for that scope, and re-checks
`tenant_id`/`user_id` per session before attaching events. Query parameters are
ignored entirely. `internal/httpserver/export_test.go` seeds a second user's
session and asserts it never appears in any of the three formats; it also covers
the ignored-query-parameter case, each format's content type, and `403` without
`memory.read`.

## 4. Conformance (docs/testing.md §8)

Condition numbering follows §8: (1) replay produces the documented events, (2)
spool survives a crash, (3) hooks stay under the 1.5 s budget, (4) duplicate sends
are idempotent, (5) the session map is stable across resume/compact/fork, (6)
fail-open normally and fail-closed with `strict_capture`, (7) no store writes,
(8) redaction.

| Host | Proven | Notes |
| --- | --- | --- |
| Claude Code | 1–8 | real adapter against a fake hub; payloads replayed from fixtures captured against Claude Code 2.1.318 (the binary is installed, but a headless run needs provider credentials this machine does not have, so the host surface itself is stubbed) |
| Codex | 1, 2, 3, 4, 6, 7, 8 | no Codex binary on this machine, so the rollout reader is driven by `internal/adapter/codex/testdata/rollout.jsonl`; condition 5 is covered by the resumed-session case (`SessionStart` dedupe) but there is no fork fixture |
| Pi | 1, 2, 4, 5, 6, 7, 8 | no Pi binary; the host surface is a fixture replay plus the real `memhub adapter pi hook` child. Condition 3 does not apply: the extension spawns the adapter detached and never waits on it, so the host cannot be blocked by the hook budget |
| LangGraph | 1, 4, 5, 6, 7 | `sdk/python/tests/test_conformance.py` runs the real `MemHubObserver` + real `memhub.Client` against a recording HTTP hub. Conditions 2 and 3 do not apply (no spool, no hook subprocess) and condition 8 is enforced by the hub at ingest |

Conformance runs against a fake hub that assigns per-session `seq`, dedupes
event ids, and returns `409 session_mismatch` for unknown sessions, so replay
ordering and idempotency are asserted on the wire rather than in adapter memory.

## 5. Commands and results

```
go build ./...                     blocked at commit time by concurrent WIP in internal/cli (extract/consolidate) and internal/httpserver (not Phase-10 files)
go vet (Phase-10 packages)         clean
gofmt -l (Phase-10 packages)       empty
go test ./pkg/memhub/... ./internal/mcp/... ./internal/adapter/... ./internal/export/...
  pkg/memhub            ok
  internal/mcp          ok
  internal/adapter      ok
  claude/codex/pi       ok
  conformance           ok 20.9s
go test -run 'TestExport|TestOpenAPI' ./internal/httpserver/
  ok
cd sdk/python && python -m pytest -q
  29 passed
node --experimental-strip-types ... adapters/pi/memhub.ts
  default export: function
```

The full `./internal/httpserver` package has one unrelated failing test
(`TestStatsReflectsIngestedSession`, a concurrent consolidation-jobs migration);
the Phase-10 tests in that package pass on their own.

Committed as `0640714 feat: add the MCP server, SDKs, host adapters and
user-scoped export`.

## 6. Known gaps and disclosures

- `internal/httpserver/server.go:129` carries the `GET /v1/export` route. That
  line was swept into another agent's commit (`f32e43e`) before `export.go`
  landed; the handler and tests are committed with this phase.
- There is no `memory.curate` gate inside the HTTP handlers; the MCP tools rely on
  the existing scope check. Phase 7 owns server-side enforcement, and adding a
  gate here would fail existing note-writing tests that use a principal without
  curate.
- The LangGraph deliverable is the `create_agent` middleware, as the phase request
  specifies; the `MemHubStore(BaseStore)` sketch from the plan index is not part of
  this phase.
- Conformance hosts are stubbed (fixtures + real adapter binaries built from this
  tree). No real Claude Code / Codex / Pi run was executed; the report's table
  states which conditions that leaves unproven.
- `.github/workflows/sdk.yml` runs the Go SDK tests, the OpenAPI contract test,
  and the Python suite on 3.10 and 3.13. It is scoped by path filters so it does
  not duplicate the main CI workflow.
