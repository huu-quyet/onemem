# OneMem

Self-hosted memory server for AI agents: one Go binary (HTTP API, MCP server, CLI) on PostgreSQL with pgvector, plus Python and TypeScript SDKs. Read `README.md` for the product and `docs/README.md` for the documentation index.

## Commands

Storage tests need a PostgreSQL superuser DSN. Without it they skip, and `go test` still reports `ok`, so set it before trusting a green run:

```bash
docker run -d --name onemem-test-pg -e POSTGRES_PASSWORD=test -e POSTGRES_DB=onemem_test \
  -p 127.0.0.1:55433:5432 pgvector/pgvector:0.8.7-pg16
export ONEMEM_TEST_PG_DSN='postgres://postgres:test@localhost:55433/onemem_test?sslmode=disable'
```

- One package: `go test ./internal/usecase/recall`
- Everything: `make ci` (gofmt, vet, build, test, schema check)
- After changing the event envelope: edit `api/event-v1.schema.json`, then run `make sync-schema`. The copy under `internal/` is generated.
- After changing `api/openapi.yaml`: run `make sync-schema`. It also writes `sdk/typescript/src/schema.ts`.
- Web interface (`web/`, React): `make build-ui` builds the server with it, `pnpm test` in `web/` runs the browser tests. Stored memory is shown as text only, and the interface only reads.
- Retrieval quality: `go run ./tools/memeval -h`. Run it before and after a change to ranking, extraction or assembly.

`TestPerfRecall` in `test/e2e` measures wall-clock time. If it fails, rerun it alone and compare with the previous commit on the same machine before blaming the change. Leave its limits as they are.

## Rules the code depends on

- The journal is the source of truth. Facts, summaries and indexes are projections that can be rebuilt from it.
- Recall does not call an LLM by default. Query rewrite and rerank are opt-in through policy, with a timeout and a fallback.
- Every table that holds tenant memory has row level security, enabled and forced, and belongs in the cross-tenant leak tests. The server connects as a role that cannot bypass it.
- A cache key contains everything that changes the answer: database, tenant, scope, policy version and the ids of the selected items. A missing part serves one caller's memory to another.
- Each memory type needs a writer, a reader and an eval before it ships.
- Imports point inward: `domain` ← `usecase` ← `adapter` ← `app` ← `cli`. A use case declares the narrow store interface it needs. `internal/architecture_test.go` enforces the direction.

## Schema

`internal/adapter/postgres/migrate/sql/0001_init.sql` is deployed and frozen: `onemem migrate` refuses a database whose applied file changed. Put every schema change in a new numbered file next to it, and keep it safe for a database that holds data.

## Documentation and git

- `docs/` holds user guides only. Design documents, plans and measurement reports stay local in `docs/internal/`, `plans/` and `reports/`, which git ignores. A public page never links to them.
- Machine-readable contracts live in `api/`: `openapi.yaml`, `event-v1.schema.json` and the event fixtures.
- Update the matching guide in the same commit as a behavior change. Mark breaking changes with `!` in the commit type.
- Reports are dated evidence. Add a new one instead of editing an old one.
- The logo and the social images come from `brand/build.py`. Edit the script, not the images.
- The repository is public. Keep credentials, customer names and local paths out of commits.
