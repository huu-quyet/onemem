# Identity modes: choose and set up how clients log in

A OneMem server runs in one of three identity modes. The mode decides who
proves who they are, where tenants and users come from, and which credential
a client sends. This guide helps you choose a mode and set it up. For the
settings themselves, see [configuration.md](configuration.md). For the HTTP
calls, see [api.md](api.md).

## 1. Choose a mode

| If your situation is | Use | Credential |
|---|---|---|
| One person on one machine, or a CI job that needs memory | `embedded` | None. Loopback only. |
| Several people or services, and you have no identity provider | `hub_managed` | An API token that OneMem issues |
| Several people, and your organization has an identity provider (single sign-on) | `federated` | A JWT that your identity provider issues |

A server runs in exactly one mode, chosen at startup. There is no fallback. If
the settings for the chosen mode are missing, the server refuses to start.

`embedded` is for one person, or for one application on the same machine that has
users of its own and starts the server itself (section 4.1.1). If several people or
programs reach the server, choose `federated` or `hub_managed`.

## 2. Terms

| Term | Meaning |
|---|---|
| Tenant | A separate memory space. Tenants never see each other's memory. |
| User | A person, or a service that acts for people. Memory belongs to users inside a tenant. |
| Service principal | A user created with `--kind service`. It is not a person. It can act for other users when it holds the `memory.delegate` scope. |
| Scope | A permission on a token or in a JWT, such as `memory.read` or `memory.write`. |
| Group | A named set of users inside a tenant. Groups share skills and procedures. |
| External reference | The id that your system uses for a user. |

## 3. The modes at a glance

| | `embedded` | `federated` | `hub_managed` |
|---|---|---|---|
| Who owns identity | Your configuration | Your identity provider | OneMem |
| Credential | None | `Authorization: Bearer <JWT>` | `Authorization: Bearer om_...` |
| Tenant comes from | Configuration | The `tenant` claim, mapped to a tenant | The tenant you created |
| User comes from | Configuration | The `sub` claim, mapped to a user, created on first sign-in | The user you created |
| Set up with | Configuration only | Configuration, then the first sign-in | `onemem tenant`, `user` and `token` commands |
| Multiple users | Only behind one application | Yes | Yes |
| Single sign-on | No | Yes | No |
| Works without an identity provider | Yes | No | Yes |

## 4. Set up each mode

### 4.1 Embedded

Set the mode and the database, then start the server on loopback.

```bash
ONEMEM_AUTH_MODE=embedded ONEMEM_DB_URL='postgres://...' onemem serve
```

- The identity is the tenant and user named by `ONEMEM_TENANT_SLUG` and `ONEMEM_USER_EXTERNAL_REF`. Both default to `local`.
- No token is needed. Requests from other hosts or browser origins are refused, so the server cannot be reached through a DNS rebinding trick.
- A non-loopback listen address stops the server at startup.

#### 4.1.1 One application with its own users

Set `ONEMEM_EMBEDDED_TOKEN` to a random value of at least 32 characters. Every
request then needs it as `Authorization: Bearer`, and names its user in
`X-OneMem-User`, with the rules of section 4.3.1. A request
without a user gets `400 invalid_request`, and so does the user of
`ONEMEM_USER_EXTERNAL_REF`. The token does not carry `memory.share`. The application is trusted to name
the right person. The Python class `OneMem(users=True)` starts such a server and makes
the token. See [sdk.md](sdk.md#python-with-its-own-server).

### 4.2 Federated

In this mode your identity provider signs the tokens and OneMem checks them.
OneMem does not create tenants or users in advance. It creates them when a valid
token arrives for the first time.

```bash
ONEMEM_AUTH_MODE=federated \
ONEMEM_JWT_ISSUER=https://idp.example.com \
ONEMEM_JWT_AUDIENCE=onemem \
ONEMEM_JWKS_URL=https://idp.example.com/.well-known/jwks.json \
onemem serve
```

Your identity provider must issue tokens that OneMem can verify. The required
claims are in section 5.1. Configure these points:

- **Keys.** OneMem reads the signing keys from the JWKS URL or from a PEM file. It refreshes the keys every hour, and again when it sees a key identifier it does not know, at most once every 15 seconds. A key rotation at the identity provider needs no restart.
- **Several issuers.** `ONEMEM_JWT_ISSUER` and `ONEMEM_JWKS_URL` can each hold a comma-separated list, matched by position. A key that is trusted for one issuer cannot sign tokens for another. See [configuration.md](configuration.md#3-token-issuers-and-key-sets).
- **Tenant allowlist.** With `ONEMEM_JIT_TENANT_REGEX` set, only tenant claims that match the whole pattern can create a tenant automatically. Any other claim gets `403 jit_denied`, and nothing is written. Tenants that already exist keep working.
- **Automatic creation.** `ONEMEM_JIT_PROVISIONING` defaults to `true`. Set it to `false` to accept only tenants and users that already exist.
- **Groups.** Set `ONEMEM_JWT_GROUPS_CLAIM` to name the claim that lists a user's groups. See section 4.3.2.
- **Provisioning from your directory.** Set `ONEMEM_SCIM_TOKEN`, `ONEMEM_SCIM_TENANT` and `ONEMEM_SCIM_ISSUER` to let your directory create, update and disable users. The endpoints are described in [api.md](api.md#10-scim-20-users-federated-only).

Your identity provider is the only source of the tenant and user. The request
body cannot select another tenant. If your provider lets users choose their own
tenant claim, fix that in the provider, because OneMem trusts the claim it receives.

A user who signs in before a directory knows about them keeps the same user
record. Disabling the user through SCIM then also stops that user's sign-in.

### 4.3 Hub-managed

In this mode an administrator creates the tenants, users and tokens with the
command-line tool, and OneMem issues the API tokens. There is no HTTP admin
interface. Run the commands on the server, with the owner connection.

```bash
onemem tenant create --slug acme --name "Acme"
onemem user create --tenant acme --external-ref alice --name "Alice"
onemem token create --tenant acme --user alice --name "laptop" \
  --scopes memory.read,memory.write
```

- The token is printed once. Give it to the client through a secret store. OneMem stores only a hash and a short prefix.
- `--ttl` sets the lifetime, for example `90d`, `12h`, or `0` for no expiry. The default is `90d`.
- Other commands: `onemem token list --tenant acme` lists tokens without their secrets. `onemem token revoke --prefix <prefix>` revokes one. `onemem token rotate` is described in [operations.md](operations.md#76-rotate-signing-keys-and-api-tokens).
- `onemem user disable --tenant acme --external-ref alice` disables a user, and `onemem tenant disable --slug acme` disables a tenant. A disabled user or tenant gets `403` on the next request.
- `onemem audit verify --tenant acme` walks the tenant's audit hash chain and reports the first broken entry.

Token scopes you can grant:

| Scope | Lets the token |
|---|---|
| `memory.read` | Recall, read sessions and profiles, and export. Granted by default. |
| `memory.write` | Store events and messages, write profiles, and send feedback. Granted by default. |
| `memory.forget` | Erase memory with `POST /v1/forget` and the `forget` tool. |
| `memory.curate` | Write notes and decisions through MCP. It also lets a token confirm a decision. |
| `memory.share` | Change skills and procedures that belong to a group, an agent or the whole tenant. |
| `memory.delegate` | Act for other users of the tenant, through `X-OneMem-User`. Used by service principals. See section 4.3.1. |

`memory.curate`, `memory.share` and `memory.forget` are not granted by default.
Request them only for clients you trust. The MCP tools that need confirmation
rely on the host to ask the person, so give those scopes only to hosts you trust.

#### 4.3.1 Service principals acting for users

An agent backend that serves many people can hold one token and act for each
person in turn.

```bash
onemem user create --tenant acme --external-ref support-backend --name "Support backend" --kind service
onemem token create --tenant acme --user support-backend --name prod \
  --scopes memory.read,memory.write,memory.delegate
```

On each request the backend names the person in the `X-OneMem-User` header. The
value is that user's external reference. A user that does not exist yet is
created in the token's tenant.

```text
Authorization: Bearer om_...
X-OneMem-User: alice
```

- The request runs as that user, with the scopes of the token. Memory, caches and
  rate limits belong to the user. The per-IP limit still applies to the backend as a whole.
- The header is refused with `403 insufficient_scope` when the token lacks
  `memory.delegate`, when its owner is not a service principal, or when the named user is another service.
- The audit log records the user as the actor and the service in its details.
  Each event the service writes carries the service's id.
- **The backend is trusted to name the right person.** Anyone with this token can read and write the memory of every user in the tenant. Take the user id from the backend's own authenticated session, never from model output or a request body. If customers must stay apart even when the backend makes a mistake, use one tenant and one token per customer.

#### 4.3.2 Groups

A group shares skills and procedures among some users of a tenant. A group
reference is your own identifier for the group. It is 1 to 200 printable ASCII
characters without spaces, such as `/1/ORG1/TEAM`. OneMem does not read a
hierarchy from the reference, so list every level a user belongs to.

A user belongs to the union of two sources:

1. **Stored memberships**, managed with the owner connection:

   ```bash
   onemem group create --tenant acme --ref /1/ORG1 --name "Org 1"
   onemem group add-member --tenant acme --ref /1/ORG1 --user alice
   onemem group remove-member --tenant acme --ref /1/ORG1 --user alice
   onemem group list --tenant acme
   ```

2. **Groups the credential asserts** for one request:
   - In federated mode, the claim named by `ONEMEM_JWT_GROUPS_CLAIM`. Nothing is read unless that variable is set.
   - For a service acting for a user, the header `X-OneMem-Groups` next to `X-OneMem-User`. It holds up to 32 group references separated by spaces. Groups in the service's own token do not pass to the user.

Other rules:

- A group named in a header or claim does not need `group create`. The first row written for it records the group.
- A change to memberships applies from the next request.
- Removing a stored membership does not remove access while the token or the backend still asserts the group.
- `onemem group delete --yes` also deletes every skill and procedure that the group owns.
- The backend is trusted to name the right groups, just as it is trusted to name the right user. Take the groups from its own records.

## 5. Tokens and claims

### 5.1 JWT claims (federated)

A token must carry these claims:

```json
{
  "iss": "https://idp.example.com",
  "sub": "user-123",
  "aud": "onemem",
  "exp": 1767225600,
  "tenant": "acme"
}
```

- `iss` must be one of the configured issuers. `aud` must match `ONEMEM_JWT_AUDIENCE`.
- The signature algorithm must be `RS256` or `ES256`. Tokens signed with `none` or with a symmetric algorithm are refused.
- `exp` and `nbf` are checked, with 60 seconds of clock skew allowed.
- `tenant` is the external tenant identifier from your provider. It is not an OneMem tenant id.
- `sub` identifies the user within that issuer. OneMem keeps the pair of issuer and subject, so two providers that use the same subject value get two different users.
- `scope` is an optional space-separated string or a list of strings. A token without the claim gets `memory.read` and `memory.write`. A token with an empty claim gets no scopes. `memory.admin` is ignored in a token.
- A token that has no `tenant` or `sub` is refused, and nothing is created.

### 5.2 API tokens (hub-managed)

- The format is `om_` followed by a random secret. The first few characters are a public prefix that identifies the token in lists and in the audit log.
- Send the token as `Authorization: Bearer om_...`.
- A token can have an expiry. A revoked token is refused at once.
- Rotation issues a new token and keeps the old one working for a short overlap. See [operations.md](operations.md#76-rotate-signing-keys-and-api-tokens).

## 6. Errors

These are the authentication and authorization errors a client can receive. The
full error envelope is described in [api.md](api.md#13-errors).

| HTTP | `code` | When |
|---|---|---|
| 401 | `unauthenticated` | The credential is missing, malformed or not valid. |
| 401 | `token_expired` | The token or key has expired. |
| 401 | `invalid_audience` | The `aud` claim does not match. |
| 401 | `invalid_issuer` | The `iss` claim is not a configured issuer. |
| 401 | `tenant_missing` | The JWT has no tenant claim. |
| 401 | `token_revoked` | The API token has been revoked. |
| 403 | `tenant_disabled` | The tenant is disabled. |
| 403 | `user_disabled` | The user is disabled. |
| 403 | `insufficient_scope` | The token lacks the scope the call needs. |
| 403 | `jit_denied` | The tenant claim is outside `ONEMEM_JIT_TENANT_REGEX`. |
| 403 | `tenant_mismatch` | The request names another tenant or user than the credential. |
| 404 | `group_not_found` | The caller is not a member of the group it named. |
| 409 | `jit_conflict` | Two first requests for the same new identity raced in a way that could not be resolved. Retry the request. |
| 503 | `unavailable` | The database could not be reached to check the credential. The response has `Retry-After`. |

## 7. SCIM (federated)

When `ONEMEM_SCIM_TOKEN` is set in federated mode, your directory can manage
users at `/scim/v2/Users`. The SCIM bearer token is bound to one tenant and one
issuer, so it cannot reach another tenant's users or act as a general API token.
Tenants, API tokens and policies have no SCIM interface. The endpoints and their
filters are listed in [api.md](api.md#10-scim-20-users-federated-only).

## 8. Troubleshooting

| Symptom | Likely cause | What to do |
|---|---|---|
| `401 unauthenticated` on every request | The token is missing, or the header is not `Authorization: Bearer ...` | Check the header name and the token value. |
| `401 invalid_issuer` | The token's `iss` differs from `ONEMEM_JWT_ISSUER` | Make them match exactly, including the scheme and any trailing slash. |
| `401 invalid_audience` | The `aud` claim differs from `ONEMEM_JWT_AUDIENCE` | Ask your provider to issue the audience OneMem expects. |
| `401` after a key rotation | The new key is not in the JWKS yet | Publish the new key, then retry. OneMem fetches it on the next unknown key. |
| `403 jit_denied` | The tenant claim does not match `ONEMEM_JIT_TENANT_REGEX` | Adjust the pattern, or create the tenant before the first sign-in. |
| `403 insufficient_scope` | The token lacks a scope | Issue a token with the scope, or remove the call. |
| `403 user_disabled` or `tenant_disabled` | The user or tenant was disabled | Re-enable it in the administration tool, or stop the client. |
| One person's sign-in is refused | Their token comes from an issuer that is not configured, or their user is disabled | Check the issuer list and the user's status. |
| `403` from `X-OneMem-User` | The token lacks `memory.delegate`, or it is not a service principal | Issue a service token with the scope. |

## 9. Lifecycle

| Situation | What happens |
|---|---|
| A person leaves | Disable the user (hub-managed), or disable the account at the identity provider or through SCIM (federated). The next request gets `403`. Their memory stays until it is removed under the retention rules. |
| A tenant is no longer needed | Disable the tenant. Export or forget memory with separate operations. Nothing is deleted automatically. |
| A tenant is renamed | Rename the slug with `onemem tenant rename --slug old --to new`. The tenant id and its links stay the same. |
| Several identity providers | Each provider is an issuer. A user has one link per issuer. |
| Moving from `embedded` to another mode | There is no command that moves data between modes. Create the tenant and user in the new mode. Keep the old data as a readable copy made with [`onemem export`](operations.md#54-export-is-not-a-backup), which is not a restore source. |
| Air-gapped network | Use `hub_managed`. It needs no identity provider. |
| A reverse proxy in front of the server | Trust only an authenticated proxy. Never trust `X-Forwarded-*` headers for identity. Set `ONEMEM_TRUSTED_PROXIES` only to get the real client address for per-IP limits. |

## 10. Related

- [configuration.md](configuration.md): every identity setting.
- [api.md](api.md): the endpoints, headers and error envelope.
- [operations.md](operations.md): deployment, backup and key rotation.
