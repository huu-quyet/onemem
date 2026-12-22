# Start llama.cpp's server with a chat model and an embedding model on one port.
# Both live in VRAM at once, so pick quantizations that fit together.
#
# Runs in this console. It refuses a busy port instead of picking another one,
# and records the server in .onemem\local-models\llama-server-<port>.pid so
# stop.ps1 stops exactly this process.
param(
  [string]$ChatModel = $env:ONEMEM_CHAT_GGUF,
  [string]$EmbedModel = $env:ONEMEM_EMBED_GGUF,
  [int]$Port = 8081,
  [string]$Bin = "llama-server"
)
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "pidfile.ps1")
if (-not $ChatModel) { throw "set ONEMEM_CHAT_GGUF or pass -ChatModel" }
if (-not $EmbedModel) { throw "set ONEMEM_EMBED_GGUF or pass -EmbedModel" }
$cmd = Get-Command $Bin -ErrorAction SilentlyContinue
if (-not $cmd) { throw "$Bin not found; pass -Bin" }
Start-LocalModelServer -Name "llama-server" -Port $Port -Bin $cmd.Source -ArgumentList @(
  "--model", $ChatModel, "--embedding-model", $EmbedModel,
  "--host", "127.0.0.1", "--port", "$Port", "--no-webui", "--metrics")
