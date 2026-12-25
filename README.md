![OneMem: one memory for every agent](brand/social/readme-banner-1200x300.png)

# OneMem

OneMem is a memory server you host yourself. Every agent you run, in any framework, stores what happened in one place and gets back what matters for the next turn: facts, decisions, habits, the user's profile, skills and procedures.

It is one Go binary on PostgreSQL with pgvector. Agents reach it over MCP, HTTP, or the Go, Python and TypeScript SDKs.

- **Nothing is lost by summarizing.** Each message goes into an append-only journal. Facts and summaries are built from it and can be built again.
- **Facts have a history.** When something changes, the old fact ends and the new one starts, so an agent can tell what is true now from what used to be.
- **Recall is fast and predictable.** It calls no language model unless you turn on query rewriting or reranking. Without an embedding model it still searches by words.
- **People stay apart.** Row level security in PostgreSQL separates tenants and users, and the server works on memory in a role that cannot bypass it.
- **Forgetting erases copies too.** Forget a message, a session or everything that matches a query, and the facts, summaries, profile versions and personal skills written from it are erased with it. The [API guide](docs/api.md#4-post-v1forget-erase-memory) lists what is kept.
- **Your models, your keys.** Any OpenAI-compatible endpoint works for extraction, embeddings and reranking. All three are optional.

## Quick start

You need Docker and Go 1.27 or newer.

```bash
git clone https://github.com/huu-quyet/onemem && cd onemem
go build -o bin/onemem ./cmd/onemem

docker run -d --name onemem-pg -e POSTGRES_PASSWORD=change-me \
  -p 127.0.0.1:5432:5432 -v onemem-pg:/var/lib/postgresql/data pgvector/pgvector:0.8.7-pg16
until docker exec onemem-pg pg_isready -q -h 127.0.0.1; do sleep 1; done

export ONEMEM_DB_URL="postgres://postgres:change-me@127.0.0.1:5432/postgres?sslmode=disable"
bin/onemem migrate
ONEMEM_AUTH_MODE=embedded bin/onemem serve
```

`embedded` mode is for one person on one machine: it listens on loopback only and asks for no token. In another terminal, store a message and ask for it:

```bash
curl -s http://127.0.0.1:8080/v1/memories -H 'Content-Type: application/json' \
  -d '{"session_id":"demo","messages":[{"role":"user","content":"We deploy on Fridays."}]}'

curl -s http://127.0.0.1:8080/v1/recall -H 'Content-Type: application/json' \
  -d '{"query":"when do we deploy"}'
```

[Getting started](docs/getting-started.md) continues from here with tokens for several people and with model endpoints.

## Connect an agent

**Claude Code and other MCP hosts.** The server offers the tools `recall`, `retain`, `note`, `decide` and `forget` at `/mcp`:

```bash
claude mcp add --transport http onemem http://127.0.0.1:8080/mcp --header "X-OneMem-Agent: claude-code"
```

The skills in [skills/](skills/README.md) teach an agent when to use them.

**Python.** The package is not on PyPI yet, so install it from the clone. It has a synchronous and an asyncio client, a background writer, and LangChain middleware.

```bash
pip install ./sdk/python
```

```python
from onemem import Client

memory = Client("http://127.0.0.1:8080")
memory.retain(messages=[{"role": "user", "content": "We deploy on Fridays."}], session_id="demo")
print(memory.recall("when do we deploy").items[0].content)
```

**TypeScript and Go.** See [sdk/typescript](sdk/typescript/README.md) and [the SDK guide](docs/sdk.md).

## See what is stored

Open `http://127.0.0.1:8080/ui/` to follow an agent from a session to its turns, events, recalls and the facts written from them. The interface only reads. Releases and the Docker image include it; in a clone, `make build-ui` builds it with Node and pnpm.

## Guides

| I want to | Read |
|---|---|
| Install OneMem and store the first memory | [Getting started](docs/getting-started.md) |
| Use it from my own code | [SDKs](docs/sdk.md), [HTTP API](docs/api.md), [client contract](docs/client-contract.md) |
| Serve several people or use our identity provider | [Identity modes](docs/identity-modes.md) |
| Connect language, embedding and reranking models | [Model endpoints](docs/local-dev-models.md) |
| Change settings and memory policy | [Configuration](docs/configuration.md) |
| Deploy, upgrade, back up and troubleshoot | [Operations](docs/operations.md) |

The machine-readable contracts are in [api/](api): the OpenAPI document and the JSON Schema of an event.

## Status

OneMem is young: the current version is 0.0.1. The HTTP API is versioned under `/v1`, and breaking changes are listed in the [changelog](docs/changelog.md). Upgrades apply numbered migrations, so back up the database first, as [Operations](docs/operations.md) describes.

## Development

```bash
export ONEMEM_TEST_PG_DSN='postgres://postgres:test@localhost:55433/onemem_test?sslmode=disable'
make ci
```

The storage tests need a PostgreSQL superuser at that address and are skipped without it. [CLAUDE.md](CLAUDE.md) lists the commands and the rules the code depends on.

## License

[MIT](LICENSE)
