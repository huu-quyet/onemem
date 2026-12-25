# Connecting a client to OneMem

OneMem is an external memory service. It does not depend on any agent, framework or
harness. A client is any program that can send HTTP requests, or start the MCP
server. The server does not need to know which client is calling.

This page explains which calls a client makes, how it identifies itself, how it
keeps writes safe to retry, and how it behaves when something fails. The exact
requests are in [api.md](api.md) and [`api/openapi.yaml`](../api/openapi.yaml).

## 1. The three verbs

| Verb | What it does | HTTP | Python | Go | MCP tool | Scope |
|---|---|---|---|---|---|---|
| **Retain** | Records what happened | `POST /v1/memories` or `POST /v1/events` | `retain`, `remember` | `Retain`, `Remember` | `retain`, `note`, `decide` | `memory.write`. `note` and `decide` also need `memory.curate`. |
| **Recall** | Gets what is relevant | `POST /v1/recall` | `recall` | `Recall` | `recall` | `memory.read` |
| **Forget** | Erases memory | `POST /v1/forget` | `forget` | `Forget` | `forget` | `memory.forget` |

A client never writes facts directly. Retained conversation is turned into facts
by background extraction, which keeps the evidence for each fact. The exception
is a `note` event, which becomes a fact at once. Facts and their review are
described in [configuration.md](configuration.md#42-what-each-group-does).

## 2. Choose an integration level

1. **Plain messages: `POST /v1/memories`.** Works with any framework. Send a session name and a list of messages, or one content string. The server adds the event ids, timestamps, session start and provenance. The server does not remove secrets from your text, so do not send them. A request containing a credential is refused with `422`.
2. **Structured events: `POST /v1/events`.** For clients that record tool calls, compaction markers, decisions or exact replays. The event format is in [`api/event-v1.schema.json`](../api/event-v1.schema.json).
3. **MCP.** Point the host at the `/mcp` endpoint of the server, or run `onemem mcp` over standard input and output. The model can then call `retain`, `recall`, `note`, `decide`, `explore`, `forget` and `feedback`. Tools that need a person's answer get it from the host. Review and promotion are not available over MCP. The tool list is in [api.md](api.md#53-post-mcp-the-same-memory-as-mcp-tools). Setup for Claude Code is in [getting-started.md](getting-started.md#6-connect-claude-code-through-mcp).
4. **Local server (embedded mode).** One local identity, on loopback, with no token and on a PostgreSQL database you run. The Python SDK can start and stop this server for you. The Go SDK is an HTTP client only.

## 3. Identity

- The tenant and user come from the server, through the token or from the embedded identity. A client never infers them from a directory or a machine name.
- `agent_id` is a label you choose. It must match `^[a-z][a-z0-9-]{1,31}$`, for example `my-agent` or `support-bot`. The server accepts any label that matches the pattern and records it the first time it is used.
- `provenance.adapter` names the client and surface, such as `my-agent/memories` or `my-agent/mcp`. `POST /v1/memories` fills it in for you.
- Your own session name, such as `thread-42`, maps to a server session id. The mapping is deterministic, so the same name gives the same session from every process. The SDKs do this for you. The session belongs to one user, so two users who pick the same name get different sessions.

## 4. Delivery and idempotency

- Events are de-duplicated by `event_id`. Sending a batch again after a timeout is safe. The receipt lists what was accepted and what was a duplicate.
- A message in `POST /v1/memories` with your own `id` always gets the same event id. A retried call stores nothing twice. A message without an `id` gets a new id each time, so a retry stores it again.
- The header `X-OneMem-Replay: true` imports recorded history. Extraction still runs. Side effects for live sessions are skipped.
- The server keeps no queue for you. If your client must not lose turns during an outage, keep your own queue and resend from it. The ids make resending safe.

## 5. Failures

| HTTP | `error.code` | What the client does |
|---|---|---|
| 401, 403 | `unauthenticated`, `insufficient_scope`, `tenant_mismatch` and similar | Stop retrying. Fix the token or its scopes. |
| 409 | `event_id_conflict`, `seq_conflict` | Keep the stored event. Do not overwrite it. Nothing from that batch was written, so send the other events again without the conflicting one. |
| 413, 422 | `payload_too_large`, `unprocessable_event`, `invalid_request` | Fix the request. Do not resend it unchanged. `details.index` names the event or message at fault. |
| 429 | `rate_limited` | Wait for `Retry-After`, then resend. |
| 5xx, network error | `unavailable`, `internal` | Resend with backoff. The SDKs do this. |

Recall should fail open. If recall returns an error or an empty answer, carry on
without memory. Never block the user because memory is unavailable.

## 6. Conformance

A client conforms to this contract when:

- Sending the same batch twice gives one accepted receipt and one duplicate receipt per event.
- Its requests match [`api/openapi.yaml`](../api/openapi.yaml).
- It sends no credentials in the content, and it redacts personal data where your product requires it. The SDKs can redact email addresses, phone numbers and credential patterns before sending, when you turn on the `redact` option.

## 7. Prompt caching

The server does not cache prompts for a model provider. A recall with
`include_context: true` returns `cache.hint`. The hint marks the stable part of
`context.rendered`, and includes a `prefix_hash` that identifies it. A client that
wants provider-side caching puts that part first in its prompt, and sets the
provider's cache options itself.

## 8. Related

- [api.md](api.md): the calls, headers and errors.
- [identity-modes.md](identity-modes.md): tokens, scopes and how people and services sign in.
- [sdk.md](sdk.md): the Go, Python and TypeScript clients.
- [getting-started.md](getting-started.md): a first write, a first recall, and connecting a host.
