# OneMem web interface

A read-only view of what OneMem stores: sessions, turns, events, facts, decisions, lessons
and what waits for approval. The server serves it under `/ui/`.

```bash
pnpm install
ONEMEM_URL=http://127.0.0.1:8080 pnpm dev   # with a running server
make build-ui                               # from the repository root: one binary with the interface
pnpm test                                   # needs ONEMEM_BIN (built with the tag ui) and ONEMEM_TEST_PG_DSN
```

The types come from `sdk/typescript/src/schema.ts`, which `make sync-schema` generates from
`api/openapi.yaml`.
