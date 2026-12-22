# OneMem Python SDK

`onemem` is a typed HTTP client for a OneMem server: remember, recall, forget,
compact, profile. It is framework-neutral: call it from any agent loop,
framework or harness (wrap `recall` before a model call and `remember` after it).

The wire format is described in [`docs/api.md`](../../docs/api.md) and
[`docs/openapi.yaml`](../../docs/openapi.yaml).

## Install

```bash
pip install -e sdk/python
```

Python 3.10 or newer. `httpx` is the only required dependency.

## Client

```python
from onemem import Client, session_start, turn

client = Client("http://127.0.0.1:8080", token="om_...")

client.remember(
    [
        session_start("s-1", source="startup"),
        turn("s-1", "user", "we deploy on Fridays"),
    ]
)

hits = client.recall("deploy policy", kinds=["fact"], top_k=5)
for item in hits.items:
    print(item.kind, item.content)

client.forget(event_ids=[hits.items[0].event_ids[0]], dry_run=False)  # forget is opt-in
client.compact("s-1", target_tokens=4000)
profile = client.profile()
client.close()
```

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

## Bound client and embedded hub

```python
from onemem import OneMem, OneMemClient

# Bound to one tenant/user/agent: stamps identity and provenance, maps a host
# session id ("thread-1") to the hub session UUID, redacts before sending.
hub = OneMemClient("http://127.0.0.1:8080", token="om_...",
                   tenant_id="...", user_id="...", redact=["email", "credential"])

# Local hub that you do not have to start: runs `onemem migrate` and `onemem serve`
# on a free loopback port (binary from binary=, $ONEMEM_BIN or PATH), against a
# PostgreSQL database with pgvector that you provide (db_url= or $ONEMEM_DB_URL).
with OneMem(db_url="postgres://...") as local:   # default policy; policy= takes a path or dict
    local.client.remember([...])
```

`OneMem` raises `ValueError` without a database URL. `close()` stops the process and
removes the temporary data directory; the database is kept.

`OneMemClient` defaults to `agent_id="python-sdk"`; pass your own agent id (any
`^[a-z][a-z0-9-]{1,31}$`). The hub registers a new agent on its first event.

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
- `tests/test_client.py` and `tests/test_sdk_primitives.py` run against a
  recording stub hub.
