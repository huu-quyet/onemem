# Local development models

P1 can embed and summarize text with a model that runs on your own machine. The
hub talks to it over the OpenAI-compatible wire protocol, so any server that
speaks `/v1/embeddings` and `/v1/chat/completions` works; the process plane only
needs a base URL, a model name and the width of the vectors the model emits.

Two consequences follow from that design and are worth stating plainly:

- **The policy plane never carries an endpoint or a credential.** A policy may
  name a profile and cap a daily token budget (`models.summary.budget_tokens_per_day`),
  nothing else. Endpoints, keys and tuning live in environment variables, so a leaked policy cannot point the hub at someone else's
  server.
- **An absent model is a supported state.** Without an embedder the hub keeps
  serving lexical recall and reports `degraded=no_embedding`; without a summary
  model compaction uses the deterministic heuristic. Nothing fails closed.

## Configure

OneMem reads three endpoints from the environment. Each one is on when its
`BASE_URL` is set.

| Prefix | Used for | Wire format |
|---|---|---|
| `ONEMEM_LLM_` | extraction, compaction summaries, query rewrite | OpenAI `/chat/completions` |
| `ONEMEM_EMBEDDING_` | facts, entities, skills, procedures, queries | OpenAI `/embeddings` |
| `ONEMEM_RERANK_` | rerank | Cohere or TEI; OpenAI defines none |

Every endpoint takes the same four variables:

| Suffix | Meaning |
|---|---|
| `BASE_URL` | server address including the version segment, e.g. `https://api.openai.com/v1` |
| `MODEL` | model name; required, except for a TEI rerank server, which hosts one model |
| `API_KEY` | bearer key; leave empty for a local server |
| `API_KEY_FILE` | file holding the key, instead of `API_KEY`; must be `0600` (not checked on Windows) |

Copy `deploy/env/local-models.env.example` for a working local setup. OneMem
has no provider presets: any OpenAI-compatible server (OpenAI, vLLM, llama.cpp,
Ollama, LiteLLM) is just a base URL.

Optional tuning, by suffix:

| Suffix | Endpoints | Default | Meaning |
|---|---|---|---|
| `TIMEOUT_MS` | all | per client | deadline of one call |
| `EXTRA_BODY` | LLM, embedding | — | JSON object merged into every request, e.g. `{"chat_template_kwargs":{"enable_thinking":false}}` |
| `MAX_RETRIES` | LLM, embedding | `0` (max `5`) | retries for document embeddings and chat; query embeddings never retry |
| `RETRY_BACKOFF_MS` | same | `200` | base of the exponential backoff with jitter (capped at 5 s) |
| `CIRCUIT_FAILURES` | same | `5` | consecutive retryable failures (timeouts, 429, 5xx) that open the breaker; `-1` disables it |
| `CIRCUIT_COOLDOWN_MS` | same | `30000` | how long an open breaker fails fast before one trial call |
| `MAX_INPUT_TOKENS` | same | — | input limit of the model |
| `MAX_TOKENS`, `TEMPERATURE`, `TOP_P` | LLM | server default | sampling |
| `DIM` | embedding | — | vector width; must match `index_meta` |
| `SEND_DIMENSIONS` | embedding | `true` | send `dimensions` in the request; `false` for a server that rejects it |
| `MAX_BATCH` | embedding | client default | texts per request |
| `QUERY_TIMEOUT_MS` | embedding | `50` (max `5000`) | recall hot-path deadline for the query embedding; on expiry recall degrades to lexical with `embed_timeout` |
| `QUERY_PREFIX`, `DOCUMENT_PREFIX` | embedding | — | text put before the input, spaces kept |
| `PATH` | rerank | `/rerank` | route |
| `FORMAT` | rerank | `cohere` | `cohere` or `tei` |

A malformed value, an unknown variable under one of these prefixes, a model
without a base URL, or an old `ONEMEM_MODEL_*` name stops the server with an
error that names the variable.

Then check what the process plane resolved:

```bash
onemem models check
```

It prints each capability with the key masked, warns when a base URL is not
loopback (`content leaves this machine`), and probes every endpoint on the
route that capability uses: `/embeddings` for embed, `/chat/completions` for
LLM, the rerank route (`ONEMEM_RERANK_PATH`) for rerank. A chat-only or
rerank-only server therefore passes its own probe.

## Start a server

```powershell
# llama.cpp, chat and embeddings co-resident
$env:ONEMEM_CHAT_GGUF  = "C:\models\Qwen3.5-4B-Instruct-UD-Q4_K_XL.gguf"
$env:ONEMEM_EMBED_GGUF = "C:\models\Qwen3-Embedding-0.6B-Q8_0.gguf"
.\scripts\local-models\start-llama-server.ps1
```

```bash
ONEMEM_CHAT_GGUF=/models/chat.gguf ONEMEM_EMBED_GGUF=/models/embed.gguf \
  ./scripts/local-models/start-llama-server.sh
```

`start-unsloth.ps1` / `start-unsloth.sh` start `unsloth run` the same way
(default port 8888, `ONEMEM_UNSLOTH_PORT` overrides); neither script installs
Unsloth or downloads weights. Extra arguments are passed through to
`unsloth run` (`-ExtraArgs` in PowerShell).

Measured on 2026-11-13 with llama.cpp b12209
([reports/localmodel-spike-2026-11-13.md](reports/localmodel-spike-2026-11-13.md),
[reports/phase-06-rerank-hot-path.md](reports/phase-06-rerank-hot-path.md)):

- `unsloth run` expects the model as `--model <file-or-repo>` (with
  `--gguf-variant` for a repo), rejects it as a positional argument, and serves
  one model per process. `start-unsloth.sh` and `.ps1` therefore take either
  `ONEMEM_CHAT_MODEL` or `ONEMEM_EMBED_MODEL` and are run once per model, each
  on its own `ONEMEM_UNSLOTH_PORT`.
- Both scripts pass `--api-only --disable-tools`: without them `unsloth run`
  serves its web UI and its server-side tools, and a one-line chat request
  carried 1,961 prompt tokens instead of about 15.
- Start one `unsloth run` at a time: a second instance started while the first
  is still initialising fails with "Unsloth installation is modifying the
  managed environment". Wait for the first to answer `/v1/models`.
- `unsloth run` needs the bearer key it prints in its log
  (`ONEMEM_LLM_API_KEY_FILE`); keep that log out of the repository.
- **Do not put the query embedding behind `unsloth run`.** Its proxy adds about
  60–100 ms per request: a single query embedding measured p50 74–86 ms and p95
  110–137 ms through it, against p95 33 ms from the `llama-server` it wraps and
  39–63 ms from a `llama-server --embedding` started directly. The recall
  default `ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS=50` stays: the direct server fits it,
  and the proxy overhead is not a reason to wait longer on the hot path. For
  embeddings run `llama-server --embedding` (for example `-ngl 99 -c 8192
  -b 2048 -ub 2048 --parallel 4 --kv-unified`).
- Rerank is not served by `unsloth run`; run `llama-server --reranking`
  directly (for example `bge-reranker-v2-m3-Q8_0.gguf` with `-ngl 99 -c 8192
  -ub 2048 -b 2048 --parallel 20 --kv-unified`) and point `ONEMEM_RERANK_*`
  at it. `--parallel 20` gives one slot per
  candidate of the default `top_in`; without `--kv-unified` the 8192-token
  context is split into 512-token slots and longer pairs fail with HTTP 400.
  A single document longer than `-ub` tokens fails the whole call with HTTP
  500, which `retrieval.rerank.max_doc_chars` prevents.

The start scripts run in the foreground, refuse a port that is already in use
instead of picking another, and record the server's PID in
`.onemem/local-models/<name>-<port>.pid` (gitignored; override with
`ONEMEM_LOCAL_STATE_DIR`). `stop.ps1 -Name llama-server -Port 8081` (or
`stop.sh --name llama-server --port 8081`) stops only that recorded process,
and only while it still runs the recorded executable (PowerShell also checks
its start time), so a listener these scripts did not start, or a recycled PID,
is never killed. On Linux, macOS and PowerShell it asks the process to exit
first and forces it only after `-TimeoutSeconds` / `--timeout` (default 10).
Both stop scripts end the whole process tree: `unsloth run` serves through a
Python process and a child `llama-server`, and stopping only the recorded parent
would orphan them. The `.sh` scripts use `ps -o comm` on Linux and macOS; under
Git Bash (MSYS) they read the command from `ps -p` and force the Windows process
tree at once with `taskkill //T //F`, because these console processes ignore a
polite stop, then wait up to `--timeout` for the recorded PID to disappear. `smoke.ps1` (or `smoke.sh`) checks `/v1/models`, one chat turn
and one embedding, printing the vector width.

## Initialize the index

The width recorded in `index_meta` is the contract between the model and the
columns: `memory_facts`, `entities`, `skills` and `procedures` all store
`vector(n)`. `embed init` writes that contract and bumps `index_version`, which
invalidates C5 in one move. It also rebuilds the schema at the new
width in one transaction: the four `embedding` columns, their HNSW indexes and
the `v_active_facts` view (definition, options and grants are captured from the
catalog and recreated). The width must be 1..2000, the pgvector HNSW limit. It
refuses to run while a server holds the serve lock (a PostgreSQL
advisory lock), because a live server caches the old
width.

```bash
onemem embed init --model Qwen3-Embedding-0.6B-Q8_0 --dim 1024
onemem embed status     # model=… dim=… index_version=… facts=… missing=…
onemem embed backfill   # drains the queue the worker also drains
```

Changing the model or width while vectors exist requires
`--reset-embeddings --i-have-a-backup`: the command refuses to leave half the
table in the old space, and the reset deletes every stored vector, so it also
demands explicit confirmation that a backup exists. Run `embed backfill`
afterwards to re-embed.

## Verify

Stub-backed tests always run:

```bash
go test ./internal/adapter/modelclient/ ./internal/usecase/embedding/ ./internal/platform/config/
```

A real server is opt-in, because it needs weights and VRAM:

```bash
ONEMEM_LOCAL_EMBED_MODEL=Qwen3-Embedding-0.6B-Q8_0 make test-localmodel
```

The test asserts the endpoint answers, the vector width matches `--dim` and the
vector is unit length after the client's own truncation and normalization.

## What we measured here

`docs/reports/localmodel-spike-2026-11-04.md` records the host we tried this on.
The short version: the Unsloth **desktop** app is a UI backend, not an
OpenAI-compatible endpoint (`/v1/*` answers 401, `/api/health` works), so the
spike validated the client against `httptest` stubs instead of claiming a GPU
measurement. Point the client at `unsloth run`, `llama-server` or Ollama before
believing any latency number.
