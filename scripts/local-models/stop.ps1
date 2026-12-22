# Stop a local model server that start-llama-server.ps1 or start-unsloth.ps1
# started. It stops only the process recorded in the PID file, and only while
# that PID still matches the recorded executable and start time: a listener
# these scripts did not start and a recycled PID are never touched.
param(
  [ValidateSet("llama-server", "unsloth")]
  [string]$Name = "llama-server",
  [int]$Port = 0,
  [int]$TimeoutSeconds = 10
)
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "pidfile.ps1")
if ($Port -le 0) {
  if ($Name -eq "unsloth") { $Port = 8888 } else { $Port = 8081 }
}
$file = Get-LocalModelPidFile $Name $Port
if (-not (Test-Path -LiteralPath $file)) {
  Write-Host "no $Name started by these scripts on port $Port ($file missing); nothing stopped"
  exit 0
}
$p = Read-LocalModelPidFile $file
if (-not $p) {
  Write-Host "the process recorded in $file is gone or was replaced; removing the stale file"
  Remove-Item -LiteralPath $file -Force
  exit 0
}
Write-Host "stopping $Name (pid $($p.Id)) on port $Port"
# /T covers the children: `unsloth run` is unsloth.exe -> python -> python ->
# llama-server.exe, and stopping the root alone leaves the GPU-holding
# llama-server behind. taskkill without /F asks the tree to close; escalate
# only on timeout (console processes usually need /F).
& taskkill.exe /PID $p.Id /T 2>$null | Out-Null
if (-not $p.WaitForExit($TimeoutSeconds * 1000)) {
  Write-Warning "pid $($p.Id) did not exit within $TimeoutSeconds s; forcing its process tree"
  & taskkill.exe /PID $p.Id /T /F 2>$null | Out-Null
  $p.WaitForExit(5000) | Out-Null
}
Remove-Item -LiteralPath $file -Force -ErrorAction SilentlyContinue
Write-Host "stopped"
