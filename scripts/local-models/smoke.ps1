# Smoke-test a local OpenAI-compatible server: models list, one chat turn and
# one embedding, printing the vector width so it can be compared with index_meta.
param(
  [string]$BaseUrl = "http://127.0.0.1:8081/v1",
  [string]$ChatModel = $env:ONEMEM_CHAT_MODEL,
  [string]$EmbedModel = $env:ONEMEM_EMBED_MODEL,
  [string]$ApiKey = $env:ONEMEM_LOCAL_API_KEY
)
$ErrorActionPreference = "Stop"
$headers = @{}
if ($ApiKey) { $headers["Authorization"] = "Bearer $ApiKey" }

$models = Invoke-RestMethod -Uri "$BaseUrl/models" -Headers $headers -TimeoutSec 10
Write-Host "models: $($models.data.id -join ', ')"

if ($ChatModel) {
  $body = @{ model = $ChatModel; messages = @(@{ role = "user"; content = "Reply with the single word: ready" }); max_tokens = 8 } | ConvertTo-Json -Depth 5
  $chat = Invoke-RestMethod -Uri "$BaseUrl/chat/completions" -Method Post -Headers $headers -ContentType "application/json" -Body $body -TimeoutSec 60
  Write-Host "chat: $($chat.choices[0].message.content)"
}
if ($EmbedModel) {
  $body = @{ model = $EmbedModel; input = @("smoke test") } | ConvertTo-Json -Depth 5
  $emb = Invoke-RestMethod -Uri "$BaseUrl/embeddings" -Method Post -Headers $headers -ContentType "application/json" -Body $body -TimeoutSec 60
  Write-Host "embedding dim: $($emb.data[0].embedding.Count)"
}
