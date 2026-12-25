# OneMem Python SDK

`onemem` is a typed HTTP client for a OneMem server: remember, recall, forget,
compact, profile. It is framework-neutral: call it from any agent loop,
framework or harness (wrap `recall` before a model call and `remember` after it).

The wire format is described in [`docs/api.md`](../../docs/api.md) and
[`api/openapi.yaml`](../../api/openapi.yaml).

## Install

```bash
pip install -e sdk/python
```

Python 3.10 or newer. `httpx` is the only required dependency. The LangChain
middleware needs the extra: `pip install -e "sdk/python[langchain]"`.

## Client

```python
from onemem import APIError, OneMemClient, is_not_found, session_start, turn

client = OneMemClient(
    "http://127.0.0.1:8080", token="om_...",
    tenant_id="<tenant uuid>", user_id="<user uuid>",  # the token's own
)

# "s-1" is your own session id; the client maps it to the hub's session UUID.
client.remember(
    [
        session_start("s-1", source="startup"),
        turn("s-1", "user", "we deploy on Fridays"),
    ]
)

hits = client.recall("deploy on Fridays", top_k=5)
for item in hits.items:
    print(item.kind, item.content)

client.forget(event_ids=[hits.items[0].event_ids[0]])                 # only a preview
client.forget(event_ids=[hits.items[0].event_ids[0]], dry_run=False)  # forgets
result = client.compact(client.session_id("s-1"), target_tokens=4000)
try:
    profile = client.profile()
except APIError as err:
    if not is_not_found(err):  # a new user has no profile yet
        raise
client.close()
```

`OneMemClient` is bound to one tenant, user and agent. `Client` has the same operations
without an identity: `retain` takes your own session id there too, but events and
`recall` need the hub's session UUID, which is `session_id` in the answer of `retain`.

A hub that summarizes with a model compacts in the background: `result.job_id` is then
set and there is no summary yet. Call `client.compaction_job(result.job_id)` until its
`status` is `done` or `failed`.

Every call is blocking, timeout-bounded (30 s by default), and typed. A failure
raises `onemem.APIError`, which keeps the hub's error code:

```python
from onemem import APIError, code_of

try:
    client.recall("anything")
except APIError as err:
    print(err.status, err.code, err.message, err.request_id)
```

`code_of(err)` returns the hub code or `""`, and the codes worth branching on are
`insufficient_scope`, `not_found`, `hub_unreachable`, and `rate_limited`.

## In an agent

`AsyncClient` has the same operations for asyncio. `BackgroundWriter` stores a turn
without making the user wait for it:

```python
from onemem import AsyncClient, BackgroundWriter

hub = AsyncClient("http://127.0.0.1:8080", token="om_...", timeout=1.0)
writer = BackgroundWriter(hub)

user = hub.for_user(42)                                    # a service acts for one person
memory = await user.recall(question, include_context=True, turn_id=turn_id, run_id=run_id)
...
writer.retain(messages=[{"role": "user", "content": question},
                        {"role": "assistant", "content": answer}],
              user=42, session_id=chat_id, turn_id=turn_id, run_id=run_id,
              entities=[{"kind": "tool_usage", "type": "tool", "id": "export_report"}])
...
await asyncio.to_thread(writer.close)                      # at shutdown
```

- `for_user` needs a service principal with the `memory.delegate` scope
  ([`docs/identity-modes.md`](../../docs/identity-modes.md) §4.3.1). Take the id from
  your authenticated session, never from model output.
- `hub.for_user(42, groups=["/1/ORG1", "/1/ORG1/TEAM"])` also names the groups of that
  person, so recall may use the skills and procedures those groups own. The LangChain
  middleware reads `groups` from the runtime context.
- The writer sends in order from one thread, keeps a write through an outage of up to
  ten minutes (`retry_for`) without storing a message twice, and drops new writes when 1000 are waiting
  (`writer.dropped`, `writer.failed`). `close` drops what it cannot send in time.
- `await hub.explore("Atlas", depth=3)` follows the connections between facts from a name.
- `await hub.habits(kind="collaborator")` returns how many turns used each entity,
  to order your own candidates.
- `await hub.feedback(memory.trace_id, "outdated", item_ids=[item.id])` says whether a
  recall helped.

### LangChain and LangGraph

```python
from langchain.agents import create_agent
from onemem import AsyncClient
from onemem.langchain import OneMemMiddleware

memory = OneMemMiddleware(AsyncClient(url, token), agent_id="support")
agent = create_agent(model, tools=[...], middleware=[memory], context_schema=Context)
await agent.ainvoke({"messages": [...]}, context=Context(user_id="42", session_id="chat-1"))
```

The middleware recalls once per turn, puts the memory in front of the user's
message (the system prompt and older turns keep their prompt cache), and stores
the question and the final answer after the agent finishes. Memory is not written
to the graph state. The user, session, turn and run come from the runtime context;
pass `identify=` to read them from your own context type. A turn without a user has
no memory, unless `single_user=True` says that the token is personal. The agent
waits at most `recall_timeout` (1 s) and runs without memory after that, or when
`identify` raises.

A thread id that is a UUID is stored as the session `<agent_id>:<thread id>`, because
a session belongs to one agent and several agents can work in one thread.

In a hand-written graph, call `recall` in the node before the model and
`writer.retain` in the last node.

## Bound client and embedded hub

```python
from onemem import OneMem, OneMemClient

# Bound to one tenant/user/agent: stamps identity and provenance, maps a host
# session id ("thread-1") to the hub session UUID, redacts what it stores before
# sending. hub.asyncio() is the same client for asyncio.
hub = OneMemClient("http://127.0.0.1:8080", token="om_...",
                   tenant_id="...", user_id="...", redact=["email", "credential"])

# A server that your program runs: `onemem migrate` and `onemem serve` on a loopback
# port (binary from binary=, $ONEMEM_BIN or PATH), against a PostgreSQL database with
# pgvector that you provide (db_url= or $ONEMEM_DB_URL).
with OneMem(db_url="postgres://...", users=True, data_dir="./onemem-data") as memory:
    memory.for_user("alice").retain("I prefer short answers.")
```

`OneMem` also takes the models and the vector index as objects, and shares one server
between the processes that name the same `data_dir`. The
[SDK guide](../../docs/sdk.md#python-with-its-own-server) has a complete example.
`close()` stops the server and removes a temporary data directory; the database is kept.

`OneMemClient` defaults to `agent_id="python-sdk"`; pass your own agent id (any
`^[a-z][a-z0-9-]{1,31}$`). The hub registers a new agent on its first event.

With `hub.for_user(42)` the events leave out `tenant_id` and `user_id`, and the hub fills
in the user it acts for. The session UUID of that user is not known to the client, so
`remember`, `recall` and `session_id` raise `ValueError` for a session id of your own:
store with `retain`, or pass the `session_id` of its receipt.

## Tests

```bash
export ONEMEM_TEST_PG_DSN='postgres://postgres:test@localhost:55433/onemem_test?sslmode=disable'
cd sdk/python
python -m pip install -e ".[test]"
python -m pytest -q -rs                        # builds ./cmd/onemem with go for the real-hub tests
ONEMEM_BIN=/path/to/onemem python -m pytest -q  # reuse a built binary
```

- `tests/test_real_hub.py` starts a real embedded hub (`OneMem`) and covers
  the client round trip, tenant refusal and session ordering. It needs
  `ONEMEM_TEST_PG_DSN` (skipped without it, a failure under CI) and skips when Go
  is not installed and no `ONEMEM_BIN` is set.
- The other tests run against a recording stub hub. `tests/test_langchain.py` is
  skipped when LangChain is not installed.
