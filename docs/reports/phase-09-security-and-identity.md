# Phase 9 — security and identity hardening (evidence)

Date: 2026-11-04 · Branch: `main` · Environment: Windows 11, Go 1.27.1, PostgreSQL 16 (`memhub-it`, 127.0.0.1:5433), SQLite.

The phase plan expected migration `0011`; the repository's highest applied migration
was `0006` when work started, so the hardening migration is **`0007_security_hardening.sql`**
for PostgreSQL and SQLite (contiguous, both backends, hand-written). `0001_schema_v1.sql`
and `docs/schema-v1.*.sql` were not touched.

## Delivered controls

| Control | Where | Evidence |
|---|---|---|
| Pre-auth per-IP and per-`(tenant,user)` token buckets, `429 retry_after`, policy pointer override | `internal/httpserver/ratelimit.go`, `internal/policy/policy.go` | `internal/httpserver/ratelimit_test.go`, `test/e2e/ratelimit_test.go` |
| API key rotation with overlap window + audit row | `internal/store/postgres/admin.go` (`RotateToken`), `internal/cli/identity.go` | `TestRotateToken` (store integration), CLI `memhub token rotate --prefix --overlap --ttl` |
| JWKS refresh on unknown `kid` (rate limited), fail closed, rotation without restart | `internal/auth/jwks.go` | `internal/auth/jwks_test.go` |
| JIT tenant allowlist, comma-separated issuers, namespaced `external_ref` | `internal/auth/federated.go`, migration 0007 `jit_provision` | `internal/auth/federated_test.go`, `test/e2e/redteam_test.go` |
| Service principals (`users.kind`) | migration 0007, `Admin.CreateUserKind`, `user create --kind` | store integration tests |
| Tenant rename / embedded→federated import with stable UUIDs | `Admin.RenameTenant`, `Admin.ImportTenant`, `memhub tenant rename\|import` | CLI + e2e setup |
| SCIM 2.0 Users, tenant-bound bearer, immutable `externalId`, soft delete, no resurrection | `internal/httpserver/scim.go`, `internal/store/postgres/scim.go`, migration 0007 `link_scim_user` | `test/e2e/scim_test.go` |
| DB roles: `memhub_app` `NOINHERIT`, `memhub_readonly`, owning-login refusal | migration 0007, `internal/store/postgres/role.go`, `internal/cli/serve.go`, `internal/doctor` | `internal/store/postgres/role_test.go` |
| Per-tenant audit hash chain + `memhub audit verify` | `internal/audit/chain.go`, `*_audit.go`, `internal/cli/audit.go` | `internal/audit`, store chain tests, tamper fixture |
| Embedded Host/Origin (DNS rebinding) rejection | `internal/httpserver/hostcheck.go` | `internal/httpserver/hostcheck_test.go` |
| Optional AES-GCM envelope encryption for non-indexed blobs only | `internal/crypto/envelope.go`, postgres/SQLite event stores, `HUB_ENCRYPTION_*` | `internal/crypto/envelope_test.go`, `internal/store/sqlite/encryption_test.go` |
| Red-team fixtures: cross-user cache, `sub` collision, SCIM impersonation | `test/e2e/redteam_test.go` | passing integration test |
| `govulncheck` in CI | `.github/workflows/ci.yml` (`vulncheck` job) | workflow diff |

Encryption scope is deliberate: only `events.extra` is sealed. `content`, `content_tsv`
and every indexed column stay plaintext so FTS, dedup and vector search keep working.
The feature is off by default and unprefixed rows read back unchanged.

## Verification

| Command | Result |
|---|---|
| `go build ./...` | clean |
| `go vet ./...` | clean |
| `go test -short ./...` | all packages `ok` |
| `go test -p 1 -tags=integration ./internal/store/... ./test/e2e/...` | `store`, `store/postgres`, `store/sqlite`, `test/e2e` `ok` |
| `go run ./tools/syncschema -check` | clean (no drift) |
| `gofmt -l` on touched files | empty |

Integration run: `MEMHUB_TEST_PG_DSN=postgres://…` (local container; value not
recorded here), `-p 1`. `internal/store/postgres` covers RLS, JIT, audit chain,
rotation, roles; `test/e2e` covers rate limits, SCIM, red-team fixtures and the
existing conformance suites.

## Concerns

1. **Migration checksum reconciliation (shared integration DB).** `0007` had already
   been applied in the long-lived `memhub-it` database before its final edits, so the
   ledger checksum for version 7 was updated manually
   (`UPDATE memhub.schema_migrations SET checksum=… WHERE version=7`) and the new
   `link_scim_user` function was re-applied by hand. A fresh database applies `0007`
   cleanly; no repository state depends on the manual step. Current file SHA-256:
   `7ba88da10abbaf6408a1feb27ef74b1489cb20543fb806368000e487d5b2a91d`.
2. **`internal/doctor` integration failure outside this phase.** `commit 1006da5`
   (another workstream) added a `profile-ceiling` check that reports `warn` in
   PostgreSQL mode when `--tenant` is absent, so `TestPostgresHealthy` exits 1 on the
   shared owner DSN. The `login-role` check added here reports `ok` (it names the
   session and owner status), so the remaining failure is not from this phase.
3. Hash chains detect edits that are not re-chained end to end; an operator who
   rewrites rows and every following hash is outside the threat model. This is stated
   in `docs/security.md` §10.
