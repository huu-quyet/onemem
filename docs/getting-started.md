# Getting started

This guide takes you from nothing to a first stored message and a first recall
on your own machine. Then it connects Claude Code through MCP and shows a first
Python script. Each step names the command to run and the result to expect.

The setup here is one person on one machine, in `embedded` mode. It needs no
token and listens on loopback only. For a team setup, see
[identity-modes.md](identity-modes.md) and [operations.md](operations.md).

## 1. What you need

- A checkout of this repository.
- Go, a version that meets the `go` line of `go.mod`.
- Docker, or any PostgreSQL 16 server with the pgvector extension.
- `curl`. Python 3.10 or newer is needed only for section 7.

## 2. Build the binary

From the root of the checkout:

```bash
go build -o onemem ./cmd/onemem
./onemem version
```

The commands below use `./onemem`. Put the binary on your `PATH` if you prefer.

## 3. Start PostgreSQL with pgvector

```bash
docker run -d --name onemem-pg -e POSTGRES_PASSWORD=change-me \
  -p 127.0.0.1:5432:5432 -v onemem-pg:/var/lib/postgresql/data \
  pgvector/pgvector:0.8.7-pg16
until docker exec onemem-pg pg_isready -q -h 127.0.0.1; do sleep 1; done
```

The last line waits until the database accepts connections. The port is bound to loopback, so the database is not reachable from the network.
Replace `change-me` with your own password.

## 4. Migrate and start the server

```bash
export ONEMEM_DB_URL='postgres://postgres:change-me@127.0.0.1:5432/postgres?sslmode=disable'
./onemem migrate
ONEMEM_AUTH_MODE=embedded ./onemem serve
```

Leave `serve` running. It listens on `127.0.0.1:8080`. In a second terminal, check it:

```bash
curl -fsS http://127.0.0.1:8080/readyz
./onemem doctor
```

`/readyz` returns a JSON body with `"status": "ready"`. `doctor` exits with status `0`
when everything passes. A warning exits with `1`, and a failure with `2`. When it
reports a warning or a failure, its message names the check to look at.

## 5. Store a message and recall it

Store one conversation turn. Embedded mode needs no `Authorization` header.

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/memories \
  -H 'Content-Type: application/json' \
  -d '{
    "agent_id": "my-agent",
    "session_id": "getting-started",
    "messages": [{"id": "m1", "role": "user", "content": "We deploy on Fridays."}]
  }'
```

The response lists two events under `accepted`. One event is the session start, which the
server adds on the first call, and the other is your message. Sending the same
request again with the same message `id` stores nothing new.

Now recall it:

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/recall \
  -H 'Content-Type: application/json' \
  -d '{"query": "deploy on Fridays", "scope": {"agent_id": "my-agent"}}'
```

The response has an `items` list. The stored turn comes back as an item with
`"kind": "event"`. Recall searches the words of the stored turns, so the query
should share words with the message. Without an embedding model, the response
also lists `no_embedding` under `degraded`. That means recall used words only,
which is expected at this stage.

Facts come later. A fact is extracted from conversation by a chat model, and by default
a person must approve it. With no chat model configured, the extraction worker does not
run, so recall returns the stored turns and no facts. To add a chat model, see
[local-dev-models.md](local-dev-models.md).

## 6. Connect Claude Code through MCP

The server offers its memory tools at `/mcp`. In embedded mode no token is needed.
Add the server to Claude Code:

```bash
claude mcp add --transport http --header "X-OneMem-Agent: claude-code" \
  onemem http://127.0.0.1:8080/mcp
```

Options come before the server name, as Claude Code expects. Check that it is
connected with `claude mcp get onemem`, or with `/mcp` inside Claude Code.

The header `X-OneMem-Agent` labels what this agent writes. The agent label is
stored with each note and decision.

Claude Code can then call these tools:

| Tool | What it does |
|---|---|
| `retain` | Stores conversation messages |
| `recall` | Searches memory |
| `note` | Stores one lasting fact |
| `decide` | Proposes a decision, which is accepted only when you confirm |
| `forget` | Previews what would be erased, and erases only after you confirm |
| `explore` | Follows connections from a name through several facts |
| `feedback` | Says whether a recall helped |

The embedded identity has the scopes for `note`, `decide` and `forget`. A token
for a server in `hub_managed` mode needs them granted explicitly, when you
create it:

```bash
onemem token create --tenant acme --user alice --name claude-code \
  --scopes memory.read,memory.write,memory.curate,memory.forget
```

Add the token to Claude Code with a header, and keep it in your environment, not in a file in the repository:

```bash
claude mcp add --transport http \
  --header "Authorization: Bearer $ONEMEM_TOKEN" \
  --header "X-OneMem-Agent: claude-code" \
  onemem http://127.0.0.1:8080/mcp
```

Grant `memory.curate` and `memory.forget` only to a host you trust. Those tools
rely on the host to ask you before they act.

Tool reference: [api.md](api.md#53-post-mcp-the-same-memory-as-mcp-tools).

## 7. Use the Python SDK

Install the SDK from the checkout:

```bash
pip install -e sdk/python
```

With the server from section 4 still running:

```python
from onemem import Client

memory = Client("http://127.0.0.1:8080")
memory.retain(messages=[{"role": "user", "content": "We deploy on Fridays."}], session_id="python")
for item in memory.recall("deploy on Fridays").items:
    print(item.kind, item.content)
```

The `OneMem` class does without a separate server: it starts the `onemem` binary on a
free loopback port and stops it when you leave the `with` block. A database accepts one
server at a time, so stop `serve` first. The binary is found through the `binary`
argument, the `ONEMEM_BIN` variable or your `PATH`.

```python
import os
from onemem import OneMem

with OneMem(db_url=os.environ["ONEMEM_DB_URL"], binary="./onemem") as hub:
    hub.client.retain("We deploy on Fridays.")
    for item in hub.client.recall("deploy on Fridays").items:
        print(item.kind, item.content)
```

The database keeps its data after the server stops. [sdk.md](sdk.md#python) describes both.

## 8. Stop and clean up

- Stop `serve` with Ctrl+C.
- Stop the database with `docker stop onemem-pg`, and start it again with `docker start onemem-pg`.
- To delete everything, run `docker rm -f onemem-pg` and then `docker volume rm onemem-pg`. The volume holds
  your memory, and this cannot be undone.

## 9. Where to go next

- [configuration.md](configuration.md): every setting, and the memory policy file.
- [identity-modes.md](identity-modes.md): tokens and sign-in for several people or services.
- [local-dev-models.md](local-dev-models.md): add chat and embedding models.
- [client-contract.md](client-contract.md): how to plug any agent into the memory.
- [operations.md](operations.md): deployment, backup and upgrades.
