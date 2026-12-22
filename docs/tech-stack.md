# Tech Stack — P0

**Date:** 2026-11-03
**Status:** **fully settled for P0.** Core, libraries and config all have decisions; ⏸ items are deliberate deferrals, not open questions.
**Superseded 2026-12-22:** the SQLite parts of Q11, Q17 and Q19 are replaced by the PostgreSQL-only decision (§3).
**Related:** Q5, Q7, Q8, Q11, Q14, Q16, Q17, **Q18**, **Q19**; [configuration.md](configuration.md).

Goal of this file: leave no "what do we use" question open for the P0 plan, and give every alternative a reason plus a clear switch condition.

---

## 1. Settled table

| Layer | Choice | Status | Why | Alternative / when to switch |
|---|---|---|---|---|
| Core language | **Go 1.27.1** | ✅ Q5 | Static binary, cross-compile, low latency, one core for server + SDK | Rust only if profiling proves it; Python only as an extract sidecar |
| Module / binary | `github.com/huu-quyet/onemem`, `onemem` | ✅ Q8 | Repo created at `github.com/huu-quyet/onemem` (2026-11-03) | Change if the repo moves to another org/account |
| HTTP | **`net/http` + `ServeMux`** (Go 1.22 pattern) | ✅ | No framework; few dependencies; enough for 4 memory routes + 2 health | `chi` if complex middleware is needed; not needed at P0 |
| CLI | **`spf13/cobra`** | ✅ Q18 | Clear subcommands `serve/migrate/doctor/tenant/user/token/policy/export`, saves time | stdlib `flag` if you want zero dependencies |
| Config | **C1-C**: env + flag for the process; `onemem.json` for local memory policy; `tenant_policies` for the server | ✅ Q18 | 12-factor; policy does not travel with the request so caches stay stable | One file for both if server policy is dropped; YAML/TOML when >30 knobs |
| PostgreSQL | **`jackc/pgx/v5` + `pgxpool`** | ✅ | Native PG, COPY/batch, pgvector, context; no ORM | `database/sql` + `lib/pq` if pgx gets in the way |
| JWT (federated) | **`golang-jwt/jwt/v5` + `MicahParks/keyfunc/v3`** | ✅ Q18 | Standard validation; JWKS refresh; no OIDC discovery needed | `coreos/go-oidc/v3` if the client requires discovery; `lestrrat-go/jwx` if many algorithms are needed |
| API key (hub-managed) | **opaque `om_...` + SHA-256 hash** | ✅ | No internal JWT signing needed; simple revoke; no secret exposed in the DB | Internal JWT if stateless/horizontal scaling is needed |
| JSON Schema | **`santhosh-tekuri/jsonschema/v6`** | ✅ | Draft 2020-12; already used to validate 11 fixtures | — |
| UUID | **`google/uuid`** (UUIDv7) | ✅ Q18 | Standard, NewV7 built in; few dependencies | `gofrs/uuid` if its API is nicer |
| In-process cache | **`hashicorp/golang-lru/v2`** | ✅ Q18 | LRU with TTL, small API | Hand-rolled map+list if you want zero deps |
| Durable cache (C2) | **`go.etcd.io/bbolt`** | ✅ Q18 | File-based, no server needed; survives restarts | LMDB if more mmap/read-heavy behavior is needed |
| Logging | **`log/slog`** (JSON handler) | ✅ | Stdlib, structured, no dependencies | Zap/zerolog if special perf is needed |
| Migration | **custom runner + `go:embed` SQL** | ✅ | DDL already exists; PG advisory lock; no Atlas/golang-migrate needed | Atlas when the schema gets complex; not at P0 |
| Test | **`testing` + `httptest` + Docker PG** | ✅ | No testcontainers; each test clones a migrated template database (`internal/testkit/testpg`) | `testcontainers-go` if you want self-managed containers |
| JSON config | **`encoding/json` strict** (`DisallowUnknownFields` + JSON Schema) | ✅ Q18 | No YAML/TOML added; fails early, easy to diff | YAML when users write a lot by hand |
| Build | `go build`, `go vet`; thin Makefile; **GoReleaser** for releases | ✅ | `.goreleaser.yaml` + `.github/workflows/release.yml`; CGO off | — |
| Metrics | **`prometheus/client_golang`**, private registry, separate listener | ✅ | Off unless `ONEMEM_METRICS_ADDR` is set; closed label sets; see `operations.md` §7.2 | — |
| Tracing | **OpenTelemetry SDK + OTLP/HTTP exporter** | ✅ | Off unless `ONEMEM_OTLP_ENDPOINT` is set; attribute allowlist keeps content out | — |
| Redis | **optional, not required** | ⏸ | Driver chain LRU → bbolt; Redis adapter behind the interface later | Redis when profiling shows scale |
| ORM / sqlc | **not used** | ✅ | Hand-written queries with pgx; DDL is clear; avoid codegen | sqlc if schema/queries grow fast |
| OpenAPI | **none at P0** | ⏸ | 4 memory routes + 2 health + envelope doc are enough | OpenAPI when the API goes public |
| Python sidecar | **P2/P3** | ⏸ | Extract is not done at P0 | When extract work starts |
| TypeScript | **none in v1** (the Pi adapter file was removed with the host adapters on 2026-12-17) | ✅ Q10 | Q10 + roadmap standing exception | — |
| Embedding provider | **interface + config, not called yet** | ⏸ | P0 does not extract/embed; only keeps `index_meta` 1536 | Plan phase 3 adds `internal/adapter/modelclient` and a configurable dimension (default 1024); the 1536 placeholder disappears there |

---

## 2. Locked decisions

1. **No CGO.** Pure Go dependencies only, to build `onemem` for linux/darwin/windows with one command.
2. **No HTTP framework.** `net/http` + hand-written middleware; P0 has only 6 routes (4 memory + 2 health). Go 1.22 `ServeMux` covers method/path patterns; do not pull in `gin/echo`.
3. **No ORM.** Hand-written queries; `pgx` for PostgreSQL. One thin repository interface, no generic abstraction.
4. **No admin HTTP.** Hub-managed uses a local CLI (`onemem tenant/user/token`), avoiding auth work for an admin API. An admin HTTP API stays a non-goal ([roadmap.md](roadmap.md)).
5. **Opaque API keys, no internal JWT.** Hub-managed issues `om_<32 bytes base64url>`, stores SHA-256 + prefix; constant-time comparison; revoke via `revoked_at`.
6. **JWT only in federated.** Static issuer + JWKS URL/file; no OIDC discovery, no introspection, no refresh token at P0.
7. **One mode per process.** `ONEMEM_AUTH_MODE=embedded|federated|hub_managed`; no switching per request. This keeps the auth pipeline simple and testable.
8. **No secrets in logs.** JWT, API key, DSN password, `Authorization` header are redacted; only `token_id`/`jti`/prefix are logged.
9. **Config in three planes.** Process (env/flag), memory policy (local file, server table), SDK (endpoint/token/project). Clients may not send policy with a request.
10. **PostgreSQL is canonical, export is read-only.** No file-canonical + ripgrep; `rg` is only for debugging over `exports/` (Q19, as amended 2026-12-22).

---

## 3. Choices settled at Q18

No item remains to be settled before coding. The table below records the final choice and the conditions for revisiting it.

**2026-12-22: PostgreSQL only.** Q11, Q17 and Q19 were superseded on this date: PostgreSQL + pgvector is the only storage engine in every auth mode, and SQLite was removed. Rows T1 and Q17 are kept as history.

| # | Question | Settled | Consequence / revisit when |
|---|---|---|---|
| T1 | *(Historical: SQLite, removed 2026-12-22.)* `modernc.org/sqlite` or `mattn/go-sqlite3`? | **modernc** (T1-A) | No longer applies |
| T2 | `cobra` or stdlib `flag`? | **cobra** (T2-A) | One more dependency; switch if zero-dep is the priority |
| T3 | `golang-jwt` + `keyfunc` or `coreos/go-oidc`? | **golang-jwt + keyfunc** (T3-A) | One issuer/JWKS; go-oidc when discovery is needed |
| Q17 | *(Historical: SQLite, removed 2026-12-22.)* Does SQLite support all 3 modes in P0? | **No** — SQLite was `embedded` only | Superseded: PostgreSQL runs all 3 modes |
| T4 | Does hub-managed have admin HTTP? | **No** — local CLI (T4-A) | If HTTP admin is needed: +auth/audit/route, +2–3 days |
| T5 | 2 or 3 API key scopes? | **3**: `memory.read`, `memory.write`, `memory.forget`; `memory.admin` is CLI only (T5-A) | Add scopes when there is an admin API |
| T6 | Does ingest use `pgx` batch? | **Yes**, `pgx.Batch` when `remember(events[])` (T6-A) | Does not affect the schema |
| T7 | Keep `google/uuid`, LRU, bbolt? | **Keep** (T7-A) | Drop bbolt if P0 cuts the durable cache to save days |

**Config C1-C** (Q18): process config from env + flag; `onemem.json` is the local policy; the server stores `tenant_policies`; the remote SDK does not send policy. Details in [configuration.md](configuration.md).

---

## 4. Versions and pinning

- Pin by major/minor in `go.mod`; commit `go.sum`.
- Do not use `latest` in CI.
- Check periodically: Go minor, pgx, golang-jwt/keyfunc, jsonschema, bbolt.
- Every new dependency must answer: is it needed for P0, can stdlib replace it, is its license MIT-compatible.

---

## 5. Consequences for 2 weeks

- No ORM/codegen/testcontainers → fewer build steps, but more hand-written queries.
- No CGO → fast cross-compile.
- No admin HTTP → hub-managed is CLI only; self-service stays a non-goal ([roadmap.md](roadmap.md)).
- JWT + JWKS is the largest new piece; prioritize testing before adapter work.
- C1-C adds `tenant_policies`, `onemem policy` and `onemem export`; roughly **+1–1.5 days**. Offset by not building admin HTTP and having only one issuer. If 2 weeks is tight, cut `bbolt` (durable cache) first, not policy/export, because that is a settled contract.

---

## 6. Revisit when

- Clients require OIDC discovery/SCIM/admin HTTP.
- Many instances need horizontal scaling with stateless hub-managed tokens.
- Production-grade audit/observability is required.
- Per-project policy, hot-reload, or a canonical file (vault mode) is needed.
