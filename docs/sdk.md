# SDKs

OneMem has three client libraries. Each one wraps the same HTTP API described in
[api.md](api.md), so the field names and error codes are the same in all of them.
No library depends on an agent framework. Call `retain` after a conversation turn,
and call `recall` before a model call, in whatever hook your framework offers.

| Language | Package | Connect to a server | Local server |
|---|---|---|---|
| Go | `github.com/huu-quyet/onemem/pkg/onemem` | `onemem.NewClient(baseURL, token)` | Not included. Run `onemem serve` yourself. |
| Python | `onemem`, in `sdk/python` | `OneMemClient(endpoint, token, tenant_id=..., user_id=...)` | `OneMem(db_url=...)` starts one for you |
| TypeScript | `onemem-client`, in `sdk/typescript` | `new OneMem({ baseUrl, token })` | Not included |

The Python and TypeScript packages are installed from the repository checkout.
They are not published to a package index. For the Go package, import the path
above from the module.

For a framework-specific middleware, see the LangChain integration in the
[Python README](../sdk/python/README.md). The TypeScript details are in the
[TypeScript README](../sdk/typescript/README.md).

## Go

```go
h, err := onemem.NewClient("http://127.0.0.1:8080", os.Getenv("ONEMEM_TOKEN"))
if err != nil {
    return err
}
defer h.Close()

rec, err := h.Retain(ctx, onemem.RetainRequest{
    AgentID:   "my-agent",
    SessionID: "thread-42",
    Messages: []onemem.Message{
        {Role: "user", Content: "We deploy on Fridays."},
        {Role: "assistant", Content: "Noted."},
    },
})
hits, err := h.Recall(ctx, onemem.RecallRequest{Query: "deploy policy"})
```

- `NewClient` accepts options: `WithHTTPClient`, `WithTimeout` (30 seconds per attempt by default) and `WithRetry`. Use `onemem.NoRetry` to send each request once.
- `Retain` sends plain messages. `Remember` sends Event v1 records, for clients that need tool calls, compaction markers or decisions.
- Every failure is an `*onemem.APIError` that carries the server's `Code`. Use `errors.Is` with `ErrUnauthorized`, `ErrForbidden`, `ErrNotFound`, `ErrConflict`, `ErrInvalid`, `ErrRateLimited` or `ErrUnavailable` to branch on the class. `onemem.Code(err)` returns the code itself.
- Transient failures are retried with jittered exponential backoff. Rate-limited requests are retried when the `Retry-After` value is within the policy's maximum delay.
- `ForUser(externalRef, groups...)` returns a client that acts for one user of the tenant. The token needs `memory.delegate`. See [identity-modes.md](identity-modes.md#431-service-principals-acting-for-users).
- An empty token works only against a server in embedded mode.

## Python

```python
from onemem import OneMemClient, session_start, turn

client = OneMemClient(
    "http://127.0.0.1:8080",
    token="om_...",
    tenant_id="<tenant id>",
    user_id="<user id>",
    agent_id="my-agent",
    redact=["email", "phone", "credential"],
)

# "thread-42" is your own session name. The client maps it to the server's session id.
client.remember([
    session_start("thread-42", source="startup"),
    turn("thread-42", "user", "We deploy on Fridays."),
])

hits = client.recall("deploy on Fridays", top_k=5)
for item in hits.items:
    print(item.kind, item.content)

client.close()
```

- `OneMemClient` is bound to one tenant, one user and one agent. Use the ids that come with the token. The client refuses a missing or malformed id when it is created.
- `redact=` applies the named rules to message content, events and recall queries before they leave your process. The server does not redact text.
- `Client` is the raw client. It sends requests as given, with no identity added. `AsyncClient` has the same operations for `asyncio`. `for_user(ref)` acts for one user of the tenant, with the `memory.delegate` scope.
- `forget` previews the effect unless you pass `dry_run=False`.
- `profile()` returns the stored profile. A new user has none, and the call raises `APIError`. Check it with `onemem.is_not_found(err)`.
- `BackgroundWriter` stores turns from a thread without blocking it. `retain` returns at once. A write is retried for up to 600 seconds during an outage, and a retry uses the same message ids, so the server stores nothing twice. A write that is still failing after that is dropped and counted.

### Python with its own server

`OneMem` runs the server for you, inside your deployment. Your program gives it a
PostgreSQL 16 database with pgvector and the models, and needs no separate OneMem
installation. It needs the `onemem` binary, on the path or named by `binary=` or
`ONEMEM_BIN`.

```python
from onemem import ChatModel, EmbeddingModel, OneMem, Qdrant

memory = OneMem(
    db_url="postgres://onemem_serve:...@db/onemem",
    admin_db_url="postgres://onemem_admin:...@db/onemem",
    users=True,
    data_dir="/var/lib/my-app/onemem",
    vectors=Qdrant("http://qdrant:6333", api_key="..."),  # optional; pgvector without it
    llm=ChatModel("https://models.example.com/v1", "qwen3", api_key="..."),
    embedding=EmbeddingModel("https://models.example.com/v1", "bge-m3", api_key="...", dim=1024),
    policy={"extract": {"auto_accept": True, "min_confidence": 0.7}},
)

alice = memory.for_user("alice")
alice.retain("I prefer short answers.", session_id="chat-1")
print(alice.recall("how should I answer?", include_context=True).context.rendered)

memory.close()
```

- **PostgreSQL is always needed.** It holds the conversations, the permissions and what can be rebuilt. A vector database alone cannot replace it. Qdrant or Milvus only adds a copy of the vectors. See [operations.md](operations.md#75-vector-index-in-qdrant-or-milvus).
- **Two logins.** `admin_db_url` owns the schema and only prepares the database. The server uses `db_url`, which should be a login that cannot bypass row level security. [operations.md](operations.md#3-deploy) shows how to create both. When `db_url` comes from `$ONEMEM_DB_URL`, `admin_db_url` can come from `$ONEMEM_ADMIN_DB_URL`; with a `db_url` given in code, pass `admin_db_url` in code too. Without it, one login does both, which is fine for development; `check()` then warns about it.
- **Users.** With `users=True` every call needs `for_user(id)`, and a call without it raises. The server accepts only the token that `OneMem` made for it, and refuses a request that names no user. The id `local` is refused, because it names the user of the mode without `users`. Nobody can write memory that the whole tenant shares. Without `users`, all memory belongs to one local user and `memory.client` is the client.
- **Several processes.** Give every process the same `data_dir` and the same settings. One of them runs the server and the others use it. A server that crashes is started again, by another process when the one that ran it has ended or was killed, usually within a few seconds, and the clients of every process follow it to its new port. This also holds without `data_dir`. Calls fail with `hub_unreachable` until then, and no token or content is sent to another program that took the port. A server that stops answering is replaced after about half a minute. A process that uses another database, tenant, encryption setting or encryption key raises instead of joining, and its calls fail if such a process starts the server later. Another policy, model or other setting is logged as a warning. The processes must be on one machine. For several machines, [run a server](operations.md) and use `OneMemClient`.
- **Forking servers.** Create `OneMem` in each worker, after the fork. In Celery that is the `worker_process_init` signal.
- **Facts wait for a person by default.** `auto_accept` lets extracted facts into recall without a review. A policy dict needs only the fields that differ from the default. See [configuration.md](configuration.md#4-memory-policy-file).
- **Models.** `ChatModel`, `EmbeddingModel` and `RerankModel` cover the settings of [local-dev-models.md](local-dev-models.md). `OneMem` prepares a new database for the embedding model. It raises when the database holds vectors of another one.
- **Other settings** come from `env=` or from the `ONEMEM_*` variables of your process. An object replaces the variables of its kind. `policy=` wins over `ONEMEM_POLICY_FILE`. A relative path in that variable or in an `ONEMEM_*_API_KEY_FILE` one is resolved when `OneMem` starts, so a later change of directory does not break a restart. Any object with an `env()` method can take the place of the classes above.
- **`check()`** returns what `onemem doctor` finds about the database, the models and the vector index.
- **`close()`** stops the server and keeps the database. The log is `onemem-serve.log` in the data directory. `server-users.json` there holds the token, so keep the directory private. On Windows set its permissions yourself.

### Install from the checkout

```bash
pip install -e sdk/python            # Python 3.10 or newer
pip install -e "sdk/python[langchain]"  # with the LangChain middleware
```

The extras `pgvector`, `qdrant` and `milvus` install nothing, because the server talks
to the index itself. Use them to state in your requirements which index you run.

## TypeScript

The package uses the platform `fetch`. It has no runtime dependencies.

```ts
import { OneMem } from "onemem-client";

const hub = new OneMem({ baseUrl: "http://127.0.0.1:8080", token: "om_..." });
await hub.retain({ agent_id: "my-agent", session_id: "thread-42",
  messages: [{ role: "user", content: "We deploy on Fridays." }] });
const hits = await hub.recall("deploy on Fridays");
```

- `timeoutMs` is 30 seconds by default. `maxAttempts` is 3 by default. Set it to `1` to turn retries off.
- `forget` previews unless you pass `dry_run: false`.
- `forUser(ref)` acts for one user of the tenant. It needs the `memory.delegate` scope.
- `OneMemError` carries the server's error code.

## Errors across all three

Every SDK reports the server's error `code`. The codes are listed in
[api.md](api.md#13-errors). Three rules apply in every SDK:

- Stop retrying on `401`, `403` and `422`. Fix the credential, the scope or the request.
- On `409` for `seq_conflict` or `event_id_conflict`, keep the stored event. Do not overwrite it.
- On `429` and `503`, wait for `Retry-After` and retry.

## Tests

The tests of each SDK run against a real server, or are skipped when one is not
available. Commands are in each package's README. Tests that need a real server
skip without a database connection string, and fail in continuous integration.
