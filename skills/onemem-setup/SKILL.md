---
name: onemem-setup
description: Install a self-hosted OneMem memory server and connect an MCP host or an application to it. Use when the user wants to set up OneMem, add long-term memory to an agent, issue a OneMem token, or fix a OneMem connection that fails.
---

# Set up OneMem

OneMem is one binary, `onemem`, on PostgreSQL 16 with pgvector. First find out who
will use it, because that decides the auth mode:

| Situation | Mode |
|---|---|
| One person on one machine | `embedded`: loopback only, no token |
| Several people, or a backend that serves users | `hub_managed`: OneMem issues tokens |
| The organisation has an identity provider | `federated`: OneMem accepts its JWTs |

## Start a server for one person

```bash
docker run -d --name onemem-pg -e POSTGRES_PASSWORD="$PGPASSWORD" -p 127.0.0.1:5432:5432 \
  -v onemem-pg:/var/lib/postgresql/data pgvector/pgvector:0.8.7-pg16
until docker exec onemem-pg pg_isready -q -h 127.0.0.1; do sleep 1; done
export ONEMEM_DB_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:5432/postgres?sslmode=disable"
onemem migrate
ONEMEM_AUTH_MODE=embedded onemem serve
```

For the other modes follow `docs/operations.md` §3 in the OneMem repository. There,
issue one token per person or service:

```bash
onemem tenant create --slug acme --name Acme
onemem user create --tenant acme --external-ref lan --name Lan
onemem token create --tenant acme --user lan --name laptop \
  --scopes memory.read,memory.write,memory.curate,memory.forget
```

`memory.curate` lets the agent write notes and propose decisions, and
`memory.forget` lets it delete after the user confirms. Leave out what is not needed.
The token is printed once. Let the user put it in their secret store or environment;
do not write it into a file that is committed, and do not repeat it in the chat.

## Connect an MCP host

A running server offers the tools at `/mcp` (Streamable HTTP). For Claude Code:

```bash
claude mcp add --transport http onemem http://127.0.0.1:8080/mcp \
  --header "Authorization: Bearer $ONEMEM_TOKEN" --header "X-OneMem-Agent: claude-code"
```

Drop the `Authorization` header in `embedded` mode. `X-OneMem-Agent` labels what
this agent writes. A host without HTTP support can start OneMem over stdio, where the
tenant and the user must be named, because the command cannot read them from the token:

```bash
ONEMEM_TOKEN=... onemem mcp --hub-url http://127.0.0.1:8080 --tenant-id "$TENANT_ID" --user-id "$USER_ID"
```

`onemem tenant create` and `onemem user create` print both ids.

## Connect an application

- Python: `AsyncClient`, `BackgroundWriter` and the LangChain middleware, in `sdk/python/README.md`.
- Go: `pkg/onemem`. Anything else: `POST /v1/memories` and `POST /v1/recall`, in `docs/api.md`.
- A backend that serves many users holds one token of a `--kind service` user with
  `memory.delegate` and names the person in `X-OneMem-User` on each request. Take that
  id from the authenticated session. Whoever holds this token can act for every user
  of the tenant, so it stays on the server. The same backend may name that person's
  groups in `X-OneMem-Groups`, to use the skills and procedures a group owns.

## Check it

```bash
curl -fsS http://127.0.0.1:8080/readyz
onemem doctor
```

Then store one message and recall it. An answer of 401 means the token is missing or
expired, 403 `insufficient_scope` names the missing scope, and `degraded: no_embedding`
means that recall works on words only, because no embedding model is configured
(`docs/local-dev-models.md`).
