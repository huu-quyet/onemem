# Identity & Tenant Modes — P0 Mode MVP

**Date:** 2026-11-03
**Status:** shipped. PostgreSQL is the only backend in all 3 modes since 2026-12-22; §12–§14 are the original P0 plan, kept as history.
**Related:** Q4, Q14, Q16; [tech stack](tech-stack.md); [schema](../internal/adapter/postgres/migrate/sql/0001_init.sql).

Goal: map the **business** and **technical** concerns for all 3 modes, in enough detail to write the P0 plan and implement within 2 weeks — with a clear definition of "support", no overpromising.

---

## 1. Defining "support for 3 modes"

A deployment chooses **one** mode at startup:

```text
ONEMEM_AUTH_MODE=embedded | federated | hub_managed
```

This is not one server serving all 3 modes at once. It is a deliberate decision: the auth pipeline has only one branch, tests are easy, config is clear, and confused-deputy errors are reduced.

"Support" in P0 means:

- Has config + credential + principal + tenant/user resolution.
- Can call all 5 memory routes in all 3 modes.
- Has a test matrix for the 3 modes.
- Has a minimal admin CLI for hub-managed.
- Has docs for config + errors + lifecycle.

It does not mean: admin UI, SCIM, OIDC discovery, refresh token, multi-issuer, full role management.

---

## 2. Terminology

| Term | Meaning |
|---|---|
| **Internal tenant/user** | Internal UUID in `tenants`/`users`; is the RLS key and owns memory |
| **External identity** | Client-side identity: `(issuer, external_id)` for tenant; `(tenant, issuer, subject)` for user |
| **Issuer** | IdP identifier, e.g. `https://id.acme.com`; is part of the link key |
| **JIT provisioning** | Create the internal tenant/user on first encounter of a valid external identity |
| **Mode** | How a deployment authenticates and maps identity; chosen at start |
| **Principal** | `{mode, tenant_id, user_id, scopes, token_id?}` after resolution |
| **API key** | Opaque token `om_...` issued by OneMem for hub-managed; stored as a hash |

---

## 3. 3-mode matrix

| | `embedded` | `federated` | `hub_managed` |
|---|---|---|---|
| Who owns identity | Client config | Client IdP | OneMem |
| Credential | None; process is trusted | JWT Bearer | API key Bearer |
| Tenant | One fixed tenant | JWT claim `tenant` → link → UUID | Created by admin CLI |
| User | One fixed user | JWT `sub` → link → UUID; JIT | Created by admin CLI |
| Onboarding | Edit config | Configure issuer/JWKS; first request creates it | `onemem tenant/user/token create` |
| Multi-user | No (1 process/1 user) | Yes | Yes |
| Backend | PG + pgvector | PG + pgvector | PG + pgvector |
| Admin surface | None | None (JIT) | Local CLI |
| Suitable for | Desktop, CI, experiments | Self-hosted with SSO | Air-gapped, no IdP, dev |

**Boundary:** `embedded` is not a multi-user mode. If the host has multiple users, use `federated` (or one deployment per user, but that is an operations choice, not a mode).

---

## 4. Business flows

### 4.1 `embedded`

```text
Client config: ONEMEM_TENANT_SLUG=local, ONEMEM_USER_EXTERNAL_REF=local
Adapter/host --> POST /v1/events (no Authorization)
OneMem: principal = config; set tenant context; write event
```

- One tenant, one user for the whole process.
- Default bind `127.0.0.1`; `serve` refuses a non-loopback address.
- No tenant/user API; seed `default` in the migration.
- Used for a single person's local agent, CI, desktop apps.

### 4.2 `federated`

```text
Client app --> IdP: login, get JWT {iss, sub, tenant, aud, scope}
Client --> OneMem: Authorization: Bearer <JWT>
OneMem:
  validate iss/aud/exp/signature
  tenant_links(issuer, tenant) -> tenant_id
  user_links(tenant_id, issuer, sub) -> user_id (JIT if missing)
  set tenant context
  handle request
```

- The client does **not** create the tenant/user first; JIT creates it.
- The admin CLI is only for pre-provision/import, not required.
- The JWT is the only source of tenant/user; the body cannot select another tenant.
- **Multiple issuers:** `ONEMEM_JWT_ISSUER` accepts a comma-separated list. The
  token's own `iss` must match one entry, and that value keys the
  `tenant_links`/`user_links` lookups, so two IdPs that share a `sub` value never
  resolve to the same user. The stored `external_ref` is namespaced as
  `<issuer>#<sub>`.
- **JIT allowlist:** `ONEMEM_JIT_TENANT_REGEX` (optional) limits which
  tenant claims may auto-provision. The hub does not anchor the pattern: write
  `^...$` yourself, or a partial match is enough. A claim outside the pattern is `403
  jit_denied` and nothing is written; pre-provisioned tenants still work.
- **Service principals:** `onemem user create --kind service` marks a user as a
  non-human principal; links and tokens behave the same, and SCIM only manages
  `kind = user`.
- P0: one issuer, JWKS URL/file; no OIDC discovery or introspection. The key set
  refreshes hourly and on an unknown `kid` (rate limited to once per 15 s), so
  the IdP can rotate signing keys without restarting `serve`.
- **SCIM Users:** with `ONEMEM_SCIM_TOKEN` set, the IdP may manage users over
  `/scim/v2/Users`, bound to one tenant and issuer. `externalId` is immutable and
  `DELETE` disables (`disabled_at`) instead of deleting; JIT never re-enables a
  disabled user. See [api.md](api.md) §10.

### 4.3 `hub_managed`

```text
Admin (local) --> onemem tenant create --slug acme --name "Acme"
Admin --> onemem user create --tenant acme --external-ref alice --name "Alice"
Admin --> onemem token create --tenant acme --user alice --name "claude" --scopes memory.read,memory.write
Admin --> send the API key to the client (once)
Client --> OneMem: Authorization: Bearer om_...
OneMem: hash key, lookup, check revoke/expiry, set tenant context
```

- No IdP; OneMem is the source of truth for identity.
- The admin CLI runs locally with an admin-privileged DSN; there is **no admin HTTP** in P0.
- The API key is shown only once at creation; the DB stores only SHA-256 + prefix.
- Suitable for air-gapped, dev, customers without SSO.

### 4.4 Business matrix

| Business task | `embedded` | `federated` | `hub-managed` |
|---|---|---|---|
| Create tenant | Config/seed `default` | JIT from the first token | `onemem tenant create` |
| Add user | Host identity, 1 user/process | IdP user; JIT | `onemem user create` |
| Login | None (trusted process) | SSO via IdP | API key |
| Grant permissions | Process config | JWT `scope` | Token `scopes` |
| Offboard user | Stop the process / remove config | IdP revoke + disable link | `user disable` + `token revoke` |
| Offboard tenant | Delete the deployment and its database | Disable tenant + link | `tenant disable` |
| Audit who did what | Local log | `jti`/`sub` + audit | Token prefix + audit |
| Air-gapped | Yes | No (needs IdP/JWKS) | Yes |
| Multi-tenant | No (one tenant/process) | Yes | Yes |
| SSO | No | Yes | No |

### 4.5 Deployment topology (mode ≠ topology)

Mode is how you authenticate; topology is where it runs. A process chooses only one mode, but the same topology can run any mode.

| Topology | Where it runs | Suitable mode | Backend | When to use | Weakness |
|---|---|---|---|---|---|
| **Local/desktop** | Laptop, dev machine, CI | `embedded` | PG + pgvector (local or Docker) | Single user, local agent/desktop app | No multi-user, no scaling |
| **1 VM + Docker Compose** | On-prem/cloud VM | all 3 modes | **PG + pgvector** | Default self-host, 1 team, many users | Needs PG/backup administration |
| **1 VM + binary + managed PG** | VM + external PG | all 3 modes | PG | Do not want Docker; PG already exists | Must configure DSN/TLS |
| **K8s + managed PG** | Cluster | federated/hub-managed | PG | Many tenants, many replicas, 24/7 | Operational complexity; C2/C3 are per replica (no shared driver yet) |
| **1 VM / 1 tenant (appliance)** | One VM per customer | `embedded` (1 user) or `federated` | PG | Physical isolation, air-gapped | Many VMs to patch/back up |

**Recommendation:**

- **PostgreSQL in every topology.** For a self-hosted server, one VM with 2 vCPU/4 GB + Docker Compose (`onemem` + `pgvector/pgvector:0.8.7-pg16`) is enough for one team; back up with `pg_dump`; TLS terminates at the reverse proxy.
- **Local `embedded`:** the same schema on any PostgreSQL 16 with pgvector, for example the Docker image above bound to loopback.
- **One VM per customer:** `embedded` for one user; `federated` or `hub_managed` for several users or SSO.

**Reference resources (small team):** 2 vCPU, 4 GB RAM, 20 GB disk; PG ~0.5–1 GB RAM; `onemem` ~100–300 MB. This is a baseline, not an SLO.

---

## 5. Data model

### 5.1 Existing tables

- `tenants(id, slug, name, settings, created_at, updated_at)`
- `users(id, tenant_id, external_ref, display_name, created_at, updated_at)`

### 5.2 P0 additions (PG)

The tables are part of the single schema file, `internal/adapter/postgres/migrate/sql/0001_init.sql`.

`users.epoch_cold`/`epoch_hot` version the context cache; they are not identity data.

```sql
ALTER TABLE onemem.tenants ADD COLUMN disabled_at timestamptz;
ALTER TABLE onemem.users   ADD COLUMN disabled_at timestamptz;

CREATE TABLE onemem.tenant_links (
  issuer       text NOT NULL,
  external_id  text NOT NULL,
  tenant_id    uuid NOT NULL REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (issuer, external_id),
  UNIQUE (tenant_id, issuer)
);

CREATE TABLE onemem.user_links (
  tenant_id    uuid NOT NULL REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  issuer       text NOT NULL,
  external_id  text NOT NULL,
  user_id      uuid NOT NULL REFERENCES onemem.users(id) ON DELETE CASCADE,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, issuer, external_id),
  UNIQUE (user_id, issuer)
);

CREATE TABLE onemem.api_tokens (
  id           uuid PRIMARY KEY,
  tenant_id    uuid NOT NULL REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  user_id      uuid NOT NULL REFERENCES onemem.users(id) ON DELETE CASCADE,
  name         text NOT NULL,
  prefix       text NOT NULL UNIQUE,
  token_hash   bytea NOT NULL UNIQUE,
  scopes       text[] NOT NULL DEFAULT '{memory.read,memory.write}',
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz,
  last_used_at timestamptz,
  revoked_at   timestamptz
);
```

- `tenant_links` allows one internal tenant to have multiple external links (multiple IdPs) but each `(issuer, external_id)` maps to only one tenant.
- `user_links` unique `(user_id, issuer)` — a user has one link/issuer; changing IdP is a controlled admin operation.
- `api_tokens.scopes` is `text[]`.
- `disabled_at` instead of a hard delete; memory data is kept per retention.

### 5.3 RLS and auth-plane

`tenant_links`, `user_links`, `api_tokens` are read **before** a tenant context exists. Normal RLS cannot be used. Choose one of the two:

1. **Security-definer functions** `onemem.resolve_tenant_slug(slug)`, `onemem.resolve_user_ref(tenant_id, external_ref)` (embedded), `onemem.resolve_links(issuer, external_tenant, sub)`, `onemem.resolve_token(prefix, hash)`, `onemem.jit_provision(...)`, `onemem.touch_token(token_id)`; `GRANT EXECUTE` to `onemem_app`; the function runs with owner privileges and returns a UUID; the app does not select the link tables directly.
2. **Separate `onemem_auth` role** with only SELECT on the 3 auth-plane tables; the app opens a separate connection for auth.

P0 proposal: **(1)** — fewer connections, no table grants opened, easier to test. After resolution, every memory query still goes through `SET LOCAL onemem.tenant_id`.

### 5.4 Storage engine

PostgreSQL only. SQLite served `embedded` until 2026-12-22 and was removed; Q17 (SQLite for `embedded` only) is superseded.

---

## 6. Auth pipeline

Fixed order, fail closed:

1. **Startup** reads `ONEMEM_AUTH_MODE`; validates config; `embedded` ensures the tenant/user seed; `federated` loads JWKS; `hub_managed` checks the schema.
2. **Extract credential**:
   - `embedded`: not needed.
   - `federated`: `Authorization: Bearer <JWT>`.
   - `hub_managed`: `Authorization: Bearer om_...`.
3. **Validate credential**:
   - JWT: alg allowlist, signature, `iss`, `aud`, `exp`/`nbf` (skew 60s), `sub`, tenant claim.
   - API key: prefix lookup, SHA-256 constant-time, revoked/expiry.
4. **Resolve principal**:
   - `federated`: resolve the tenant link; resolve the user link; JIT if missing.
   - `hub_managed`: token → tenant/user; check scopes.
   - `embedded`: config.
5. **Check disabled** tenant/user; check scope (`memory.read`/`memory.write`).
6. **Set tenant context**: `SET LOCAL onemem.tenant_id` in the transaction.
7. **Handle**; every memory query uses this context.
8. **Audit** admin/JIT/token events; do not log credentials.

### 6.1 JIT transaction

```text
BEGIN
  SELECT tenant_id FROM resolve_links(issuer, external_tenant, sub)
  IF none:
    jit_provision(uuid tenant, uuid user, slug=ext-<hash>, name)
  SET LOCAL tenant
  INSERT event...
COMMIT
```

- Unique constraint + `ON CONFLICT DO NOTHING` + retry/select once.
- Slug: `ext-` + 16 hex of SHA-256(issuer + "\0" + external_id); avoids collisions and does not leak the ID.
- If the token lacks `tenant` or `sub`: `401 unauthenticated`, create nothing.

### 6.2 Stable errors

| Code | HTTP | When |
|---|---|---|
| `unauthenticated` | 401 | Missing/invalid credential |
| `token_expired` | 401 | JWT/API key expired |
| `invalid_audience` | 401 | `aud` mismatch |
| `invalid_issuer` | 401 | `iss` outside the allowlist |
| `tenant_missing` | 401 | JWT lacks the tenant claim |
| `tenant_disabled` | 403 | Tenant is disabled |
| `user_disabled` | 403 | User is disabled |
| `insufficient_scope` | 403 | Missing `memory.read/write` |
| `tenant_mismatch` | 403 | Body/path tries to select another tenant |
| `jit_denied` | 403 | Tenant claim is outside `ONEMEM_JIT_TENANT_REGEX` |
| `jit_conflict` | 409 | JIT race that cannot be retried (rare) |
| `token_revoked` | 401 | API key is revoked |

---

## 7. API and CLI

### 7.1 P0 routes

| Method | Path | Auth | Notes |
|---|---|---|---|
| POST | `/v1/events` | all 3 modes | Event batch; the server injects tenant/user |
| POST | `/v1/recall` | all 3 modes | scope from the principal |
| POST | `/v1/forget` | all 3 modes | requires `memory.write` |
| POST | `/v1/compact` | all 3 modes | session belongs to the tenant |
| `GET`/`POST`/`PUT`/`PATCH`/`DELETE` | `/scim/v2/Users[...]` | federated + `ONEMEM_SCIM_TOKEN` | Tenant-bound SCIM Users; see [api.md](api.md) §10 |
| GET | `/healthz` | none | process is alive |
| GET | `/readyz` | none | DB + mode config are ready |

There is no `/admin/*` in P0. The event body has `tenant_id`/`user_id` for offline adapters; the server **overrides** them from the principal and returns `tenant_mismatch` if they differ.

### 7.2 CLI

| Command | Mode | Does |
|---|---|---|
| `onemem serve` | all 3 | Run the HTTP server |
| `onemem migrate` | all 3 | Apply schema (idempotent) |
| `onemem doctor` | all 3 | Check DB, mode config, RLS, index_meta |
| `onemem policy apply/show` | all 3 | Memory policy per tenant |
| `onemem export` | embedded | Export Markdown/JSON for reading |
| `onemem tenant create --slug --name` | hub-managed | Create a tenant |
| `onemem tenant disable --slug` | hub-managed | Disable |
| `onemem tenant rename --slug --to` | hub-managed | Change the slug; the UUID and every link stay |
| `onemem user create --kind user\|service` | hub-managed | Create a human or service principal |
| `onemem user create --tenant --external-ref --name` | hub-managed | Create a user |
| `onemem user disable --tenant --external-ref` | hub-managed | Disable |
| `onemem token create --tenant --user --name --scopes --ttl` | hub-managed | Print the API key once |
| `onemem token rotate --prefix --overlap --ttl` | hub-managed | Issue a replacement; the old key stays valid until the overlap ends (default 24h) and is audited |
| `onemem token revoke --prefix` | hub-managed | Revoke |
| `onemem token list --tenant` | hub-managed | Does not print hash/key |
| `onemem audit verify --tenant --json` | all 3 | Walk the tenant's audit hash chain; exit 1 and name the first broken `chain_seq` |

`onemem token rotate` creates a second key for the same user and scopes, then
shortens the old key to the overlap window (default `24h`, or its existing
expiry if that is sooner); `--overlap 0` revokes the old key immediately. One
`token.rotate` audit row records the old and new prefixes, never the secret.

`embedded`/`federated` do not need the tenant/user CLI; admin commands return the `mode_not_supported` error to avoid confusion.

---

## 8. Config

```bash
# common
ONEMEM_AUTH_MODE=embedded|federated|hub_managed
ONEMEM_DB_URL=postgres://...     # required in every mode
ONEMEM_LISTEN_ADDR=127.0.0.1:8080

# embedded
ONEMEM_TENANT_SLUG=local
ONEMEM_USER_EXTERNAL_REF=local

# federated
ONEMEM_JWT_ISSUER=https://id.acme.com
ONEMEM_JWT_AUDIENCE=onemem
ONEMEM_JWKS_URL=https://id.acme.com/.well-known/jwks.json
# ONEMEM_JWKS_URL also accepts a PEM file path
# ONEMEM_JWT_ISSUER may also be a comma-separated allowlist
ONEMEM_JIT_TENANT_REGEX=^corp-[a-z0-9-]+$
ONEMEM_SCIM_TOKEN=...            # enables /scim/v2/Users
ONEMEM_SCIM_TENANT=corp-acme     # tenant slug the bearer is bound to
ONEMEM_SCIM_ISSUER=https://id.acme.com

# hub-managed
# no extra env needed; the admin CLI uses ONEMEM_DB_URL
```

- Wrong/missing mode → fail startup, no silent fallback.
- Missing `ONEMEM_DB_URL` → fail startup, in every mode.
- `embedded` + non-loopback `ONEMEM_LISTEN_ADDR` → fail startup (unless `ONEMEM_ALLOW_INSECURE_EMBEDDED=1`, for tests).
- `federated` missing issuer/JWKS → fail startup.
- `hub_managed` missing token tables → `hub doctor` reports migrate.

---

## 9. Security

- **JWT**: accept only `RS256`/`ES256`; reject `none` and unknown algs; check `aud`; JWKS cache with TTL; support key rotation; limit token size.
- **API key**: 32 random bytes; 10-character prefix; SHA-256; constant-time comparison; not logged; revoke/expiry; rotation with an overlap window; pre-auth per-IP and per-`(tenant,user)` rate limits (`ONEMEM_RATE_LIMIT_*`).
- **Tenant claim**: must be signed by the IdP; never accept the tenant from query/body/header. If the IdP lets users set their own tenant, that is an IdP misconfiguration — the docs must say so.
- **RLS**: auth-plane uses security-definer; memory-plane always `SET LOCAL`; test 10k cross-tenant.
- **Embedded**: loopback only; same RLS as the other modes.
- **Reverse proxy**: by default do not trust `X-Forwarded-*`/`X-Tenant-Id`; `ONEMEM_TRUSTED_PROXIES` (CIDRs) enables `X-Forwarded-For` for per-IP rate limits only, never for identity.
- **JIT abuse**: the tenant claim is controlled by the IdP; if a limit is needed, set the `ONEMEM_JIT_TENANT_REGEX` allowlist (enforced since 2026-12-22; earlier builds validated the pattern and then ignored it). Every JIT create is logged.
- **Secrets**: DSN password, JWT, API key, Authorization header redacted; audit records only `token_id`, `jti`, prefix.

---

## 10. Lifecycle and boundaries

| Situation | P0 behavior |
|---|---|
| User leaves the tenant | Disable the user; the next token/JWT gets 403; memory is kept per retention |
| Tenant deleted | Disable the tenant; export/forget are separate operations; no blind cascade |
| Tenant renamed | External ID stays the same; `name` is updated via CLI/token claim (P1) |
| Multiple IdPs | `issuer` in the key; explicit account linking in P1 |
| Nested org/workspace | Map the memory-owning node to a tenant; projects use `x-exp.scope_key` |
| Service principal | P1; P0 uses a user + API key scopes |
| Air-gapped | `hub_managed` + local CLI |
| Reverse proxy | Trust only an authenticated proxy; never trust raw headers |
| Embedded → federated migration | No command: `onemem tenant import` was removed on 2026-12-22 |
| JIT race | Unique + retry; test with 2 concurrent requests |

---

## 11. Test matrix

| Case | embedded | federated | hub_managed |
|---|---|---|---|
| Valid request | ✓ | ✓ JWT | ✓ API key |
| Missing credential | — | 401 | 401 |
| Wrong issuer/audience | — | 401 | — |
| Expired JWT | — | 401 | — |
| Missing tenant claim | — | 401 | — |
| First JIT | — | ✓ | — |
| Concurrent JIT | — | ✓ | — |
| Tenant/user disabled | ✓ | ✓ | ✓ |
| API key revoke | — | — | 401 |
| Cross-tenant body | ✓ | ✓ | ✓ |
| 11 fixtures | ✓ | ✓ | ✓ |
| PostgreSQL | ✓ | ✓ | ✓ |

Also: `hub doctor` for each mode; CLI create/revoke token; log redaction; RLS 10k.

---

## 12. 2-week scope

> **Historical** (P0 plan, November 2026). Its SQLite items describe an engine that was removed on 2026-12-22; `embedded` now runs on PostgreSQL.

### 12.1 Mode MVP (proposal)

- PG: all 3 modes.
- SQLite: `embedded` only.
- `federated`: 1 issuer, JWKS URL/file, JIT; no discovery/SCIM/refresh.
- `hub_managed`: local CLI + opaque API key; no admin HTTP.
- No admin UI, no role management, no multi-issuer.

### 12.2 Workstream H (identity)

| # | Work | Depends on | Estimate |
|---|---|---|---|
| H1 | Migration `disabled_at`, `tenant_links`, `user_links`, `api_tokens`; security-definer resolve | C | 1 day |
| H2 | Auth config + mode resolver + principal + middleware | H1 | 1 day |
| H3 | JWT validator + JWKS + JIT transaction | H2 | 1.5 days |
| H4 | Hub-managed CLI tenant/user/token + hash/revoke | H1 | 1 day |
| H5 | Test matrix + config/error docs | H2–H4 | 1 day |
| H6 | Integrate 5 routes + fixtures across 3 modes | H2–H5 | 1 day |

Total ~6.5 days, partly parallel with core once the schema is done.

### 12.3 2-week schedule (assuming 3 engineers)

| Day | Core/storage (A–D) | Adapter/cache/ops (E–G) | Identity (H) | Milestone |
|---|---|---|---|---|
| 1–2 | Repo, `go.mod`, schema/migrate, event types | Claude adapter skeleton + spool | H1 link/token migration + security-definer; auth interface | Schema + auth contract |
| 3–4 | Event ingest, journal/replay, RLS | Cache skeleton, prefix harness | H2 middleware, H3 JWT/JWKS/JIT | 3 modes can call `/v1/events` |
| 5 | Doctor skeleton, cross-tenant test | Adapter integration | H4 CLI tenant/user/token | Hub-managed end-to-end |
| 6–7 | SQLite embedded, conformance | Cache C2/C4/C5, compose | H5 test matrix; H6 route integration | 3-mode matrix passes on PG |
| 8–9 | Real replay, 10k leak test | Doctor, fixture, docs | Token revoke/disabled, config/error docs | Acceptance 1–7 |
| 10 | Buffer, fixes | Buffer, docs review | Buffer | Demo + handoff plan |

This is an **aggressive schedule with buffer**; if a milestone slips, cut in this order: admin CLI polish → bbolt cache → export polish (do not cut envelope/RLS/3 modes/full SQLite). With 2 engineers, drop the adapter/cache column and spread over 12–14 days; with 1 engineer, 15 days.

### 12.4 Feasibility

- **3 engineers:** 2 weeks is **feasible** if split correctly into core/storage, adapter/cache, identity; merge early after the schema; buffer on day 10.
- **2 engineers:** 2 weeks is **tight**; one person on core (A–G), one on identity (H); buffer 1–2 days.
- **1 engineer:** 2 weeks is **not enough**; estimate 12–14 days → 3 weeks or cut.
- **1 engineer + 2 weeks mandatory:** there is no valid cut — keeping the P0 gate (envelope/RLS/3 modes/full SQLite) needs 3 weeks; cutting would violate Q11/Q16.
- **Recommendation:** with 3 people, commit to **Mode MVP + PG for 3 modes, SQLite `embedded`**; keep the 2 weeks and the buffer. If only 1 person, commit to **3 weeks**. Do not pretend 1 person can do 3 modes + P0 gate in 10 days.

### 12.5 Acceptance for 3 modes

1. The same 11 fixtures run through `embedded`/`federated`/`hub_managed` on PG with identical results.
2. `embedded` runs SQLite as one file, no Docker.
3. JWT: valid/invalid/expired/wrong aud/missing tenant; JIT first + concurrent.
4. API key: create/use/revoke; the hash is not exposed.
5. Cross-tenant 10k = 0 hits in all 3 modes.
6. `hub doctor` passes for each mode; config docs are enough to set up in ≤3 steps.

---

## 13. Non-goals P0

- Admin UI/tenant CRUD UI.
- SCIM, OIDC discovery, token introspection, refresh token.
- Multi-issuer, automatic account linking, service principal.
- Roles/permissions beyond `memory.read`/`memory.write`.
- Rate limiting, audit UI, alerting.
- A second storage engine: PostgreSQL only ([roadmap.md](roadmap.md)).
- Cross-tenant memory sharing.

---

## 14. Decisions settled before planning

> **Historical.** I1 (Q17) was superseded on 2026-12-22: SQLite was removed and all 3 modes use PostgreSQL.

| # | Question | Decision | If chosen differently |
|---|---|---|---|
| I1 | Does SQLite need all 3 modes in P0? | ✅ **Q17: no**; SQLite is `embedded` only | +2–3 days, control DB + file/tenant |
| I2 | Does hub-managed have admin HTTP? | ✅ **Q18: no**; local CLI | +2–3 days, auth/admin audit |
| I3 | 2 weeks with how many people? | ✅ **3 engineers**; 2 weeks with buffer | Affects the whole schedule |
| I4 | JWT library | ✅ **Q18:** `golang-jwt/jwt/v5` + `keyfunc/v3` | `go-oidc` if discovery is mandatory |
| I5 | API key scopes | ✅ **Q18:** `memory.read`, `memory.write`, `memory.forget`; admin via CLI only | Add scopes when an admin API exists |

No item still blocks the P0 plan.

---

## 15. Review when

- A client requires SCIM/OIDC discovery/admin HTTP.
- There is a requirement to scale horizontally across many instances with stateless hub-managed tokens.
- P1 starts the decision register (Q15) — shares the principal/tenant context.
