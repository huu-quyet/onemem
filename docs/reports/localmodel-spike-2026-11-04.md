# Local model spike — 2026-11-04

**Question.** Can a single 8 GB laptop GPU host one chat model and one embedding
model that mem-hub can call over the OpenAI-compatible protocol, with the whole
stack staying inside the "no CGO, no extra daemon" constraint?

**Host.** Windows 11, Go 1.27.1, NVIDIA GeForce RTX 4060 Laptop GPU (8188 MiB,
driver 610.78). Unsloth Desktop was already installed and running. No model
weights were downloaded and no installer was run for this spike; the user
explicitly asked for the client to be written against the OpenAI-compatible
contract rather than for a local runtime to be provisioned.

## What was tried

| Endpoint | Port | Result |
|---|---|---|
| Unsloth Studio (`studio --api-only`) | 8888 | `/v1/models` and `/v1/embeddings` → **401** with a bearer token, with `x-api-key`, and with no auth; `/api/health` → 200 with the desktop secret; `/api/models`, `/api/v1/models`, `/api/status`, `/api/config` → 404 |
| Docker Model Runner | 12434 | `/v1/models` → 200 `{"object":"list","data":[]}` — no models pulled |
| llama-server | 8081 | nothing listening |
| Ollama | 11434 | nothing listening |
| other common ports (8000, 8080, 1234, 5000, 7860) | — | connection refused |

Unsloth Desktop's own surface is its UI backend. The health payload says so:
`{"service":"Unsloth UI Backend","chat_only":false,...}`. Its OpenAI-compatible
server is the `unsloth run` CLI surface, which was not started.

## Conclusion

**No local OpenAI-compatible server was reachable, so this spike reports no
local latency or VRAM measurement.** Fabricating one from the UI backend would
be worse than recording the gap.

What did get built and verified:

- `internal/modelclient` speaks the OpenAI-compatible wire contract
  (`/v1/embeddings`, `/v1/chat/completions`), with presets for `openai`,
  `llama_server`, `unsloth`, `ollama` and `openai_compatible`.
- Eleven `httptest`-backed tests cover batching, query/document prefixes,
  Matryoshka truncation and normalization, `dimensions` negotiation, thinking
  stripping, error classification and timeouts.
- The client fails with typed codes the recall path can degrade on:
  `embed_timeout`, `no_embedding`, `embedding_dim_mismatch`,
  `model_unavailable`, `model_unauthorized`, `model_budget_exhausted`.
- `memhub models check` masks secrets, warns when a base URL leaves the machine,
  and probes every configured capability.
- `make test-localmodel` (build tag `localmodel`) runs the same assertions
  against a real server, asserting the vector width and unit norm.

## Decision

Ship the client and the presets; treat the local runtime as environment, not
code. `docs/local-dev-models.md` documents how to start `llama-server` or
`unsloth run` and how to verify it. The earlier plan expectation — co-residency
of chat and embeddings in 7.5 GB — stays **unproven** and is recorded as such in
`docs/roadmap.md`; whoever first runs `make test-localmodel` on real weights
should append the numbers here.

## Reproduce the probe

```powershell
Get-NetTCPConnection -State Listen | Where-Object LocalPort -in 8081,8888,11434,12434
curl.exe -s -o NUL -w "%{http_code}" http://127.0.0.1:8888/v1/models
curl.exe -s -o NUL -w "%{http_code}" -H "Authorization: Bearer <desktop llama api key>" http://127.0.0.1:8888/v1/models
```

The desktop key file and the desktop secret are host-local state under
`%USERPROFILE%\.unsloth\studio\`; they are not part of this repository and were
not copied into it.
