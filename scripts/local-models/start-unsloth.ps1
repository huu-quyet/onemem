# Start the Unsloth runtime's OpenAI-compatible server, if this build ships one.
# The desktop UI itself is NOT an OpenAI-compatible endpoint: its /v1/* paths
# answer 401 and only /api/* exists. Prefer the `unsloth run` CLI surface, which
# serves the usual /v1/chat/completions and /v1/embeddings.
#
# Runs in this console. It refuses a busy port instead of picking another one,
# and records the server in .onemem\local-models\unsloth-<port>.pid so stop.ps1
# stops exactly this process. This script does not install Unsloth or download
# weights.
param(
  [string]$ChatModel = $env:ONEMEM_CHAT_MODEL,
  [string]$EmbedModel = $env:ONEMEM_EMBED_MODEL,
  [int]$Port = $(if ($env:ONEMEM_UNSLOTH_PORT) { [int]$env:ONEMEM_UNSLOTH_PORT } else { 8888 }),
  [string]$Bin = "unsloth",
  # Passed through to `unsloth run`, for example @("--max-seq-length", "32768").
  [string[]]$ExtraArgs = @()
)
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "pidfile.ps1")
$cmd = Get-Command $Bin -ErrorAction SilentlyContinue
if (-not $cmd) {
  throw "unsloth CLI not found; install it yourself (see docs/local-dev-models.md) or pass -Bin"
}
# `unsloth run` serves exactly one model per process: start it once per model,
# each on its own port.
if ($ChatModel -and $EmbedModel) { throw "pass only one of -ChatModel and -EmbedModel; run this script once per model on separate ports" }
$Model = if ($ChatModel) { $ChatModel } else { $EmbedModel }
if (-not $Model) { throw "set ONEMEM_CHAT_MODEL or ONEMEM_EMBED_MODEL (or pass -ChatModel / -EmbedModel)" }
# --api-only skips the web UI; --disable-tools keeps Unsloth's server-side tools
# from adding ~1,950 prompt tokens to every request.
$argv = @("run", "--model", $Model, "--host", "127.0.0.1", "--port", "$Port", "--api-only", "--disable-tools") + $ExtraArgs
Start-LocalModelServer -Name "unsloth" -Port $Port -Bin $cmd.Source -ArgumentList $argv
