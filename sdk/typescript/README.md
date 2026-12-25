# OneMem for TypeScript

Client for a [OneMem](../../README.md) hub. It uses the platform's `fetch` and has
no runtime dependencies. It needs Node 20.3 or newer. The package is not on npm yet;
build it from this directory with `npm install && npm run build`.

```ts
import { OneMem } from "onemem-client";

const memory = new OneMem({ baseUrl: "http://127.0.0.1:8080", token: process.env.ONEMEM_TOKEN });

// Before the model call: text for the prompt.
const found = await memory.recall({ query: question, include_context: true });

// After the turn: the hub extracts lasting facts later.
await memory.retain({
  agent_id: "support-bot",
  session_id: threadId,
  messages: [
    { role: "user", content: question },
    { role: "assistant", content: answer },
  ],
});
```

Requests and answers keep the field names of the [HTTP API](../../docs/api.md), and
their types are generated from `api/openapi.yaml`.

| Method | Does |
| --- | --- |
| `retain` | Stores the messages of a turn |
| `remember` | Appends journal events: notes, decisions, tool calls |
| `recall` | Finds the memories that matter for a question |
| `feedback`, `recalls` | Judges a recall by its `trace_id`; lists what recalls returned |
| `forget` | Forgets by event, fact, session, query or date |
| `compact` | Shortens one session. With a `job_id` in the answer it still runs in the background |
| `compactionJob` | Reads such a job; poll until `status` is `done` or `failed` |
| `explore` | Follows the connections between facts from a name |
| `profile`, `habits` | Reads the user's profile and what they use most |
| `sessions`, `runs`, `events` | Reads the journal, one page per call |

- **`forget` previews.** It changes nothing until you pass `dry_run: false`, also for
  selectors that the HTTP API runs at once.
- **One client, many users.** A backend with a service token that has the
  `memory.delegate` scope calls `memory.forUser(userId).recall(...)`. Take the id
  from the authenticated session, never from model output. Keep the token on the
  server: it can act for every user of its tenant.
  `memory.forUser(userId, { groups: ["/1/ORG1"] })` also names the groups of that
  person, so recall may use the skills and procedures those groups own.
- **Retries.** A timeout, a lost connection, 502, 503, 504 and a short 429 are tried up
  to three times (`maxAttempts`). Repeating is safe: messages and events have ids, and
  `forget` and `compact` send an idempotency key.
- **Errors.** A failed call throws `OneMemError` with `status`, `code` and `requestId`.
  Memory should not stop a chat turn, so catch it and go on without memory. In that
  path also cap the whole call, retries included:

```ts
const found = await memory
  .recall({ query: question, include_context: true }, { signal: AbortSignal.timeout(800) })
  .catch(() => undefined);
```

## Development

```bash
npm install
npm run typecheck
npm test          # Node 22.18 or newer, which runs TypeScript directly
```

`test/real-hub.test.ts` starts the real binary. It needs `ONEMEM_TEST_PG_DSN` and
either `ONEMEM_BIN` or Go; without the DSN it is skipped. After a change to
`api/openapi.yaml`, run `make sync-schema` in the repository root.
