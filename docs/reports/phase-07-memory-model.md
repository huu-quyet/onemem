# Phase 7 — memory model completion

**Date:** 2026-11-05 · **Branch:** `main` · **Go:** 1.27.1 · **Host:** Windows 11

## Outcome

The memory model now covers the three gaps P0 left open:

```text
adapter ──x-exp.scope_key──► recall  ──► facts (scope='project' OR user-wide)
                                     └► policy: tenant ⊳ project (narrow only)
events  ──note / decision──► memory_facts + decisions + lessons
                          └► memory.curate required, confirmed_by = server identity
POST /v1/forget {query} ──► preview by default, then redact facts + source events
serve --purge-interval ──► short retention redacted, legal_hold untouched
```

## Delivered

| Area | Files |
|---|---|
| Migrations | `internal/migrate/sql/postgres/0011_memory_model.sql`, `internal/migrate/sql/sqlite/0010_memory_model.sql` |
| Scope key | `internal/store/scope.go`, `internal/store/store.go` (`Scope.ScopeKey`) |
| Project policy | `internal/policy/project.go`, `internal/policy/resolver.go`, `internal/store/{postgres,sqlite}/policy.go`, `internal/cli/policy.go` |
| Decisions / lessons | `internal/store/{postgres,sqlite}/{decisions,events,facts}.go`, `internal/store/eventx.go` |
| Profile API | `internal/httpserver/profile.go`, `internal/memory/profile.go`, `internal/httpserver/server.go` |
| Forget / retention | `internal/store/{postgres,sqlite}/{forget,retention}.go`, `internal/memory/retention.go`, `internal/cli/{purge,serve}.go` |
| Curate gate | `internal/httpserver/handlers.go`, `internal/auth/authn.go`, `internal/cli/identity.go` |
| CLI | `internal/cli/curate.go`, `internal/cli/{root,purge,policy,serve}.go` |
| Tests | `internal/store/storetest/memory_model.go`, `internal/policy/project_test.go`, `internal/memory/retention_test.go`, `internal/httpserver/memory_model_test.go`, `internal/store/parity_test.go` |
| Docs | `docs/{memory-model,api,context-pipeline,configuration,operations,testing}.md`, `docs/openapi.yaml` |

### Migrations — version asymmetry

PostgreSQL is at `0011_memory_model.sql`; SQLite is at `0010_memory_model.sql`.
The gap is the same permanent asymmetry as Phase 5: `0009_event_redaction.sql`
is PostgreSQL-only, and `internal/migrate/migrate.go` requires a contiguous
per-backend set from 1. Neither file edits an applied migration.

`0011_memory_model.sql` (PostgreSQL, ~290 lines):

- `memory_facts_scope_check` widened to `user|agent|session|project|global`;
  `scope_key text NOT NULL DEFAULT ''` with a `^prj_[0-9a-f]{16}$`-or-empty
  check, `memory_facts_project_key_check` requiring a key when
  `scope = 'project'`, and `facts_scope_key_idx` over non-empty keys.
- `project_policies(tenant_id, scope_key, policy, policy_version, updated_at,
  updated_by)`, PK `(tenant_id, scope_key)`, RLS `ENABLE`+`FORCE`.
- `decisions` and `lessons` registers: server-filled `confirmed_by uuid`,
  `topic` (the free-text decision subject, distinct from the row's visibility
  `scope`), `confirmed_at`, `supersedes_id`, `event_id UNIQUE (tenant, event_id)`,
  RLS forced, `REVOKE ALL FROM PUBLIC`, `GRANT SELECT, INSERT, UPDATE, DELETE`
  to `memhub_app`.
- `memhub.tenants_due_for_purge(interval, integer)` lists tenants with short
  facts **or** short events past the cutoff (one cross-tenant read; ids only).
- `memhub.purge_short_retention(uuid, timestamptz, integer)` is the redaction
  worker. Both table updates need column rights `memhub_app` deliberately does
  not hold (`tool`, `note`, `decision`, `session`, `extra`), so the definer
  function matches the existing `memhub.redact_events` pattern; batches are
  selected with `ctid` and capped, so a backlog drains in bounded transactions.
- `forget_requests_scope_check` widened to include `query` and `before`.

`0010_memory_model.sql` (SQLite, ~330 lines) rebuilds `memory_facts` with the
new scope list and key checks, preserving `row_id` so the external-content FTS
table stays valid, and recreates every index/trigger plus `v_active_facts` (a
view on the table must be dropped first — SQLite refuses the rebuild otherwise).
`project_policies`, `decisions`, `lessons` are `STRICT` tables with JSON text
arrays; there is no RLS or grant layer, so tenant filters stay explicit.

### Scope key

`store.ProjectScopeKey(cwd, gitRemote)` returns
`"prj_" + hex(sha256(gitRemote + "\x00" + cleaned, lowercase slash-normalised cwd))[:8]`.
The key travels in `extra["x-exp.scope_key"]`, a namespace
[event-envelope.md](../event-envelope.md) already reserved, so a projection can
be rebuilt from the journal. Recall accepts `scope.scope_key`, and both
`RecallFacts` and the vector path add
`AND (scope <> 'project' OR scope_key = $N)`: project facts stay user-private,
and a request without a key sees none of them. C3 and C6 keys carry the same
segment (`:sk:{key}:`).

### Project policy: narrow only

`policy.Narrow(tenant, project)` applies `min` to budgets and limits, `max` to
confidence floors, and `AND` to enable flags; it clamps rather than rejects, so
a widening file cannot escape its tenant. `CombinedVersion` hashes the narrowed
result with both layer versions. `Resolver.ForScope` caches by
`tenant|scopeKey` in an LRU with a hard capacity of 1024 (`list` + `map`,
expired entries first, then least-recently-used), so a hub with many projects
cannot grow it without bound. An unparseable project policy logs
`project policy invalid` and serves the tenant layer.

### Decisions, lessons, curate

`projectDecision` runs for `kind=decision`, `projectLesson` for
`note|decision`; both are idempotent on `(tenant, event_id)` and bump
`epoch_hot`. `confirmed_by` is read from `x-exp.confirmed_by` only when it
parses as a UUID, and the HTTP handler always overwrites that field with the
authenticated principal id before appending — a client cannot spoof it. Note
and decision writes require `memory.curate` (403 `insufficient_scope`
otherwise); the embedded principal and the CLI's default token scopes now
include it.

### Profile API

`GET /v1/profile` returns the active profile (404 `profile_not_found` before
any write); `PUT /v1/profile` writes a new immutable version and activates it
in one transaction (`epoch_cold` bumped). `agent_id` defaults to the
principal's agent; another agent's profile is a 404, never a cross-read.
Rendered text is generated canonically from top-level keys when the client
omits it, and capped at 8000 tokens (`413 payload_too_large`).

### Semantic forget and retention

`forget.query` resolves facts through the lexical index plus a substring
fallback (hyphenated statements tokenize as one term, so the `tsquery` alone
could miss them), then closes the facts and redacts the journal rows that
produced them. `dry_run` defaults to **true** for the query selector only;
`event_ids`/`fact_ids`/`session_id` keep the P0 default of false. The response
now carries `candidates` and `dry_run` beside the receipt.

`forget.before` closes facts older than an instant and skips
`legal_hold` in both backends. The retention loop does the same through
`PurgeShortRetention`: `memhub serve --purge-interval 1h` (0 disables) with
`--retention-window 168h`, or `memhub purge` for cron, one ~1000-row batch per
tenant per pass, audited as `memory.purge`. Retention class is copied from the
event onto its projected fact, so a short note and its fact age out together.

## Verification

```text
go build ./...                                   clean
go vet ./...                                     clean
gofmt -l internal test                           empty
go run ./tools/syncschema -check                 clean
go test ./... (unit)                             all packages ok except a flaky crypto case, see below
MEMHUB_TEST_PG_DSN=… go test -p 1 -tags=integration ./internal/store/...
  internal/store          1.9s
  internal/store/postgres 101.9s
  internal/store/sqlite   1.6s
MEMHUB_TEST_PG_DSN=… go test -p 1 -tags=integration ./test/e2e/...
  test/e2e                24.2s
```

The PG database was recreated once while the new migration was still being
authored (`DROP DATABASE memhub WITH (FORCE)` inside the `memhub-it`
container); the checksum guard correctly refused the edited file.

Tests added:

- `internal/store/storetest/memory_model.go` — inherited by both backends:
  profile versions and agent isolation, decision/lesson projection with a
  project key and server confirmation, semantic forget preview then delete,
  forget-before, retention purge sparing a legal-hold fact.
- `internal/policy/project_test.go` — narrowing (including a project that tries
  to widen and to re-enable a disabled feature), combined version, resolver
  capacity/eviction, per-scope cache separation.
- `internal/httpserver/memory_model_test.go` — profile 404/read/update with a
  second user's profile hidden, `confirmed_by` spoof rejection, semantic
  forget's default preview, forget-before leaving a legal-hold fact.
- `internal/memory/retention_test.go` — tenant summing and the disabled loop.
- `internal/store/parity_test.go` — the new subtests run against PostgreSQL and
  SQLite with the same fixtures.

## Concerns

1. **`SECURITY DEFINER` purge.** `purge_short_retention` runs as its owner and
   therefore needs `BYPASSRLS` (or superuser) to see rows under forced RLS, the
   same requirement Phase 5 documented for `claim_jobs`/`take_budget`. A
   deployment that migrates as a plain role must grant `BYPASSRLS` to the owner
   or the loop will silently redact nothing.
2. **`events` remains append-only for the app role.** The purge redacts through
   a definer function instead of widening column grants; that keeps the
   append-only guarantee but means the function is a privileged surface and is
   covered only by the PG integration suite.
3. **Cross-user isolation for decisions/lessons/profile** is asserted at the
   HTTP layer, not in `storetest`, because the shared fixture has one user per
   tenant. The store queries still filter by `user_id`, and the httpserver tests
   prove the read path cannot cross.
4. **`TestOpenDetectsTampering` in `internal/crypto` is flaky on `main`.** It
   XORs the final base64 character; when that character's low bits are padding,
   the decoded bytes are unchanged and the envelope opens. Verified independent
   of this phase (the package imports no other `mem-hub` package and its files
   are untouched; it passed 6/6 reruns). Not fixed here — out of scope.
5. **Embedded mode has no project policy store.** SQLite reads
   `project_policies` but no CLI writes it; a single-project desktop hub keeps
   using the policy file, which is documented rather than automated.
6. **`forget --before` is facts-only.** It closes facts and leaves the journal
   rows intact; retention purge is the path that redacts events. That is the
   documented split from P0 and is intentional, but it means "before" is not a
   substitute for a purge.
