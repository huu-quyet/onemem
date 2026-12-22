# Shared helpers for the local model scripts. Dot-source it; do not run it.
#
# A start script records the server it launches in
# $env:ONEMEM_LOCAL_STATE_DIR\<name>-<port>.pid (default .onemem\local-models,
# gitignored): PID, executable name and process start time. stop.ps1 stops only
# a process matching all three, so an unrelated listener on the same port or a
# recycled PID is never killed.

function Get-LocalModelStateDir {
  if ($env:ONEMEM_LOCAL_STATE_DIR) { return $env:ONEMEM_LOCAL_STATE_DIR }
  return (Join-Path ".onemem" "local-models")
}

function Get-LocalModelPidFile([string]$Name, [int]$Port) {
  return (Join-Path (Get-LocalModelStateDir) "$Name-$Port.pid")
}

# Read-LocalModelPidFile returns the recorded process when it is still the same
# process (PID, name and start time all match), else $null.
function Read-LocalModelPidFile([string]$File) {
  if (-not (Test-Path -LiteralPath $File)) { return $null }
  $lines = @(Get-Content -LiteralPath $File)
  if ($lines.Count -lt 3) { return $null }
  $id = 0
  if (-not [int]::TryParse($lines[0], [ref]$id)) { return $null }
  $p = Get-Process -Id $id -ErrorAction SilentlyContinue
  if (-not $p) { return $null }
  $want = [IO.Path]::GetFileNameWithoutExtension($lines[1])
  if ($p.ProcessName -ne $want) { return $null }
  try { $started = $p.StartTime.ToUniversalTime().Ticks } catch { return $null }
  if ("$started" -ne $lines[2]) { return $null }
  return $p
}

# Assert-LocalModelPortFree throws when the port is taken: by a server these
# scripts started (named by PID) or by anything else (left alone).
function Assert-LocalModelPortFree([string]$Name, [int]$Port) {
  $file = Get-LocalModelPidFile $Name $Port
  $running = Read-LocalModelPidFile $file
  if ($running) {
    throw "$Name already runs on port $Port (pid $($running.Id)); stop it with scripts\local-models\stop.ps1 -Name $Name -Port $Port"
  }
  if (Test-Path -LiteralPath $file) { Remove-Item -LiteralPath $file -Force }
  $busy = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
  if ($busy) {
    throw "port $Port is already in use by a process these scripts did not start (pid $(($busy | Select-Object -First 1).OwningProcess)); free it or pick another port"
  }
}

# Start-LocalModelServer runs the server in this console, records it, waits for
# it to exit, and removes the record it wrote.
function Start-LocalModelServer([string]$Name, [int]$Port, [string]$Bin, [string[]]$ArgumentList) {
  Assert-LocalModelPortFree $Name $Port
  $dir = Get-LocalModelStateDir
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  $p = Start-Process -FilePath $Bin -ArgumentList $ArgumentList -NoNewWindow -PassThru
  $file = Get-LocalModelPidFile $Name $Port
  $started = $p.StartTime.ToUniversalTime().Ticks
  Set-Content -LiteralPath $file -Encoding ascii -Value @("$($p.Id)", $p.ProcessName, "$started")
  Write-Host "$Name pid $($p.Id) on 127.0.0.1:$Port (record: $file)"
  try {
    $p.WaitForExit()
  } finally {
    $current = @(Get-Content -LiteralPath $file -ErrorAction SilentlyContinue)
    if ($current.Count -gt 0 -and $current[0] -eq "$($p.Id)") {
      Remove-Item -LiteralPath $file -Force -ErrorAction SilentlyContinue
    }
  }
}
