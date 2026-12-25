# Model endpoints: chat, embeddings and rerank

OneMem can use three kinds of model, each optional:

- A **chat** model for extraction, summaries and query rewriting.
- An **embedding** model for vector search over facts, decisions and queries.
- A **rerank** model that reorders the top recall candidates.

A server works without any of them. Without an embedding model, recall uses
word matching and the journal, and reports `degraded: no_embedding`. Without a
chat model, extraction does not run and summaries use a rule-based fallback.
Nothing fails closed.

The models speak the OpenAI-compatible wire protocol, so any server that offers
`/v1/chat/completions` and `/v1/embeddings` works. That includes hosted APIs,
vLLM, llama.cpp, Ollama and LiteLLM. OneMem has no provider presets. A provider
is just a base URL.

## 1. Where the endpoints are set

Model endpoints are set only by environment variables. The memory policy never
carries an endpoint, a key or tuning values. The policy can only name a model
profile and cap the daily token budget, so a copied policy cannot point the
server at someone else's model.

| Prefix | Used for | Wire format |
|---|---|---|
| `ONEMEM_LLM_` | Extraction, summaries, query rewriting | Chat completions |
| `ONEMEM_EMBEDDING_` | Facts, decisions and queries | Embeddings, or a batch route |
| `ONEMEM_RERANK_` | Reranking recall candidates | Cohere or TEI |

An endpoint is switched on by its `BASE_URL`. Every endpoint takes these suffixes:

| Suffix | Meaning |
|---|---|
| `BASE_URL` | Server address, including the version segment, such as `https://api.example.com/v1` |
| `MODEL` | Model name. Required, except for a TEI rerank server, which hosts one model. |
| `API_KEY` | Sent as `Authorization: Bearer`. Leave it empty for a local server. |
| `API_KEY_FILE` | A file that holds the key instead of `API_KEY`. Use one or the other. On Linux and macOS the file must be mode `0600`. |
| `AUTH_HEADER` | Send the key in this header instead, for example `X-API-Key` |
| `HEADERS` | A JSON object of extra headers, such as `{"X-Org":"7"}`. Do not put credentials here. |

Optional tuning, by suffix:

| Suffix | Endpoints | Default | Meaning |
|---|---|---|---|
| `TIMEOUT_MS` | All | Per client | Deadline of one call |
| `MAX_RETRIES` | Chat, embedding | `0`, at most `5` | Retries for document embeddings and chat. Query embeddings are never retried. |
| `RETRY_BACKOFF_MS` | Chat, embedding | `200` | Base of the exponential backoff, with jitter, capped at 5 seconds |
| `CIRCUIT_FAILURES` | Chat, embedding | `5` | Consecutive retryable failures that open the circuit. `-1` turns it off. |
| `CIRCUIT_COOLDOWN_MS` | Chat, embedding | `30000` | How long an open circuit fails fast before one trial call |
| `MAX_INPUT_TOKENS` | Chat, embedding | Server default | Input limit of the model |
| `MAX_TOKENS`, `TEMPERATURE`, `TOP_P` | Chat | Server default | Sampling |
| `EXTRA_BODY` | Chat, embedding | None | A JSON object merged into every request body |
| `DIM` | Embedding | None | Vector width. It must match the width recorded in the database. |
| `SEND_DIMENSIONS` | Embedding | `true` | Whether to send `dimensions` in the request. Set `false` for a server that rejects it. |
| `MAX_BATCH` | Embedding | Client default | Texts per request |
| `QUERY_TIMEOUT_MS` | Embedding | `50`, at most `5000` | Deadline for the query embedding during recall. When it expires, recall answers with words and reports `embed_timeout`. |
| `QUERY_PREFIX`, `DOCUMENT_PREFIX` | Embedding | None | Text placed before queries or documents. Spaces are kept. |
| `FORMAT` | Embedding | `openai` | `openai`, or `batch`, which posts `{"texts","normalize"}` to `/embed-batch` |
| `FORMAT` | Rerank | `cohere` | `cohere` or `tei`. Both use `/rerank` by default. |
| `PATH` | Embedding, rerank | Per format | Route below the base URL |

A malformed value, an unknown variable under one of these prefixes, a model
without a base URL, or an old `ONEMEM_MODEL_*` name stops the server. The error
names the variable.

Check what the server resolved, with the keys masked:

```bash
onemem models check
```

The command reports each endpoint and warns when a base URL is not on loopback,
because content then leaves the machine. It probes each endpoint on the route
that endpoint uses, so a chat-only or rerank-only server passes its own check.

## 2. Start a local server

The scripts in `scripts/local-models/` start a local server in the foreground.
They do not install a model and they do not download weights. Give the scripts
the path of a model file you already have.

**llama.cpp**, with chat and embeddings on separate ports:

```powershell
$env:ONEMEM_CHAT_GGUF  = "<path to the chat model file>.gguf"
$env:ONEMEM_EMBED_GGUF = "<path to the embedding model file>.gguf"
.\scripts\local-models\start-llama-server.ps1
```

```bash
ONEMEM_CHAT_GGUF=/models/chat.gguf ONEMEM_EMBED_GGUF=/models/embed.gguf \
  ./scripts/local-models/start-llama-server.sh
```

**Unsloth** runs one model per process. Start it once for each model, each on
its own port, with `ONEMEM_CHAT_MODEL` or `ONEMEM_EMBED_MODEL` and
`ONEMEM_UNSLOTH_PORT`. Unsloth must be installed beforehand. Its bearer key is
printed in its log, and that key goes in `ONEMEM_LLM_API_KEY_FILE`. Keep the log
out of the repository.

Points to know before you choose a server:

- Use `llama-server --embedding` for embeddings. The Unsloth proxy adds a noticeable delay to each request, and the query embedding has a short deadline during recall.
- Run rerank with `llama-server --reranking` directly, and point `ONEMEM_RERANK_*` at it. Give it enough parallel slots for the number of candidates, and enough context for the longest candidate. `retrieval.rerank.max_doc_chars` in the policy keeps candidates short.
- Start one Unsloth instance at a time. A second one started while the first is initializing fails.

The scripts run in the foreground and refuse a port that is already in use, instead of picking another one. They record the server's process id under `.onemem/local-models/`. Set `ONEMEM_LOCAL_STATE_DIR` to change that directory. `stop.ps1` and `stop.sh` stop only a process that the scripts recorded, and they stop the whole process tree.

`smoke.ps1` and `smoke.sh` check that `/v1/models` answers, that one chat turn works and that one embedding returns, and they print the vector width.

## 3. Set up the vector index

The vector width is a contract between the model and the database. Every vector
column uses the same width, and the width is recorded in the index metadata. The
commands below set it.

```bash
onemem embed init --model Qwen3-Embedding-0.6B-Q8_0 --dim 1024
onemem embed status     # model, width, index version, counts
onemem embed backfill   # embed the facts that have no vector yet
```

- `embed init` changes the width of the vector columns and their indexes, in one transaction. It bumps the index version, which invalidates cached results. It refuses to run while a server is running on the same database.
- The width must be between 1 and 2000.
- Changing the model or the width while vectors exist needs `--reset-embeddings --i-have-a-backup`. The reset deletes every stored vector, so take a backup first. Then run `embed backfill`.
- A fact without a vector is still found by word search. The server's background worker fills the vectors in, and a text that the model refuses waits longer before each retry.

## 4. Verify

- Run `onemem models check` to confirm the configuration.
- Run `scripts/local-models/smoke.sh` or `smoke.ps1` for a live check of a running model server.
- Run `onemem embed status` and confirm that the width matches `DIM`.
- Run one recall. If `no_embedding` is absent from `degraded` in the response, the query was embedded.

## 5. Limits and cost

- Model calls add latency to ingestion and recall. Recall calls the embedding model only for the query, and only within `QUERY_TIMEOUT_MS`.
- Extraction and summaries use the chat model once per window of stored turns, subject to the daily token budgets in the policy.
- Content sent to a hosted model leaves your infrastructure. Check the terms of the provider, and keep credentials in `API_KEY_FILE` or your secret store.

## 6. Related

- [configuration.md](configuration.md#28-model-endpoints): the policy blocks that use the models.
- [operations.md](operations.md#74-embedding-index): index operations and recovery.
- [api.md](api.md#3-post-v1recall-find-relevant-memory): the `degraded` codes that recall returns.
