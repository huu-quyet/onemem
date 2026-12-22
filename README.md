![OneMem — Remembers longer. Never misses the cache.](brand/social/readme-banner-1200x300.png)

# OneMem

Self-hosted external memory for any agent, framework or harness: an append-only
journal, facts kept in temporal order, and context assembled in a fixed block
order so the prefix cache stays warm. Plug in over HTTP, the Go or Python SDK,
or MCP; three verbs: retain, recall, forget.

- Docs: [docs/README.md](docs/README.md)
- Client contract: [docs/client-contract.md](docs/client-contract.md)
- Event contract: [docs/event-envelope.md](docs/event-envelope.md)
- Brand: [brand/README.md](brand/README.md)
- License: [LICENSE](LICENSE)

## What it is

Any client sends plain messages (`POST /v1/memories`) or `Event` v1 envelopes
(`POST /v1/events`): session start, turn, note, decision, compaction. The hub
validates the envelope, rejects credentials, writes it to an append-only
journal, and projects it into five stores:

| Store | Holds |
|---|---|
| Episode log | Every event, immutable, in `seq` order |
| Temporal graph | Facts with validity windows |
| Profile document | Who the user and the agent are |
| Skill registry | What the agent can do, and how it went |
| Procedure registry | Reusable steps that worked |

Recall never calls an LLM on the hot path: auth → cache → retrieval → rank →
assembly, with the token budget and block order fixed before the request arrives.

![OneMem architecture: hosts, thin adapter, hub server, five stores, cache fabric, client-owned infrastructure](docs/assets/architecture.png)

The diagrams predate the removal of host adapters (2026-12-17) and of SQLite (2026-12-22): read "adapter" as "any client" ([docs/client-contract.md](docs/client-contract.md)) and ignore the SQLite box; PostgreSQL is the only store.
The editable source is [docs/assets/architecture.svg](docs/assets/architecture.svg);
the full walkthrough is in [docs/architecture.md](docs/architecture.md).

## Write and recall paths

![Write path: hook → map + redact → spool → POST → auth → validate → journal → ack, with asynchronous projection. Recall path: POST → auth → C3 lookup → retrieval → rank → assemble → C2 → respond](docs/assets/data-flow.png)

Source: [docs/assets/data-flow.svg](docs/assets/data-flow.svg) · details in
[docs/context-pipeline.md](docs/context-pipeline.md) and
[docs/client-contract.md](docs/client-contract.md).

## Build

```bash
go build ./...      # binary: onemem
go test ./...       # database tests need ONEMEM_TEST_PG_DSN, else they skip
make ci             # lint, vet, build, test, schema check
```

Go 1.27+. Tests that touch storage clone their own databases on the PostgreSQL
server named by `ONEMEM_TEST_PG_DSN`; see [docs/testing.md](docs/testing.md) §5.

## Run

Every mode, including the single-user `embedded` one, stores its data in
PostgreSQL 16 with pgvector. `ONEMEM_DB_URL` (or `--db-url`) is required.

```bash
onemem migrate --db-url "$ONEMEM_DB_URL"   # apply the schema migrations
onemem serve                            # HTTP server (ONEMEM_AUTH_MODE is required)
onemem doctor                           # health check
onemem export                           # export Markdown/JSON (embedded mode)
```

Configuration comes from `ONEMEM_*` env vars or `onemem.json`; see
[docs/configuration.md](docs/configuration.md). Deploy, backup, and runbook:
[docs/operations.md](docs/operations.md).

## Documentation

Start at [docs/README.md](docs/README.md). The short version:

- [architecture.md](docs/architecture.md) · [memory-model.md](docs/memory-model.md) — what the system is
- [client-contract.md](docs/client-contract.md) · [event-envelope.md](docs/event-envelope.md) — how any agent plugs in, and the input contract
- [api.md](docs/api.md) · [identity-modes.md](docs/identity-modes.md) — the client surface and auth
- [context-pipeline.md](docs/context-pipeline.md) — recall, ranking, assembly, C1–C6
- [operations.md](docs/operations.md) · [security.md](docs/security.md) · [testing.md](docs/testing.md) — running and proving it
- [tech-stack.md](docs/tech-stack.md) · [configuration.md](docs/configuration.md) — choices and knobs
- [roadmap.md](docs/roadmap.md) — what ships in P1–P4, triggers, and non-goals

## Status

P0 is complete and verified: see
[docs/reports/p0-exit-gate.md](docs/reports/p0-exit-gate.md) and the checked
matrix in [docs/testing.md](docs/testing.md) §16. The P1 scope (model client and
embeddings, retrieval v2, extraction, memory model, skills and procedures,
security and identity, SDKs and clients, observability and release) is tracked
in [docs/roadmap.md](docs/roadmap.md), and what was and was not measured is in
[docs/reports/final-acceptance.md](docs/reports/final-acceptance.md). The
release version is `0.0.1`.

No SLO is promised: the docs publish ceilings per profile plus a benchmark
matrix, and `onemem doctor` warns when a ceiling is exceeded.

## License

MIT. See [LICENSE](LICENSE).
