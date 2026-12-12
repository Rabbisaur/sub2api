# Activate the sub2api 0.2.28 + PR 9376 (GPT-6.3 Astra) + local gptcc patch build in the running container.
# Run:      powershell -File $HOME\.gptcc\deploy-20261212-v0.2.28-gpt63\activate.ps1 -NewSha <sha256 of sub2api.new>
# Rollback: ... activate.ps1 -Rollback   (binary only; the database dump is pg_backup_pre.dump)
param([switch] $Rollback, [string] $NewSha)
$ErrorActionPreference = 'Stop'
$dir      = Split-Path -Parent $MyInvocation.MyCommand.Path
$expected = '7fe6f0f2a92846434c497df1d06199f9b4e2834cdca91ed4acd60030c4693d5e'  # live stock 0.2.27 (4f41f253f)
$backup   = Join-Path $dir 'sub2api.live-0.2.27'
$dump     = Join-Path $dir 'pg_backup_pre.dump'
function LiveSha { (docker exec sub2api sha256sum /app/sub2api).Split(' ')[0] }

if ($Rollback) {
    if (-not (Test-Path $backup)) { throw "no backup at $backup" }
    $src = $backup; $want = $expected
} else {
    $new = Join-Path $dir 'sub2api.new'
    if (-not $NewSha) { throw "-NewSha is required" }
    if ((Get-FileHash $new -Algorithm SHA256).Hash.ToLower() -ne $NewSha) { throw "sub2api.new hash mismatch" }
    $live = LiveSha
    if ($live -eq $NewSha) { "already active"; return }
    if ($live -ne $expected) { throw "live binary $live is not the expected $expected; stopping" }
    if (-not (Test-Path $dump)) { throw "no database dump at $dump; make it first" }
    if (-not (Test-Path $backup)) { docker cp sub2api:/app/sub2api ($backup -replace '\\', '/') }
    if ((Get-FileHash $backup -Algorithm SHA256).Hash.ToLower() -ne $expected) { throw "backup hash mismatch" }
    $src = $new; $want = $NewSha
}
docker cp ($src -replace '\\', '/') sub2api:/app/sub2api.new
$staged = (docker exec sub2api sha256sum /app/sub2api.new).Split(' ')[0]
if ($staged -ne $want) { docker exec sub2api rm -f /app/sub2api.new; throw "staged hash $staged != $want" }
docker exec sub2api chown sub2api:sub2api /app/sub2api.new
docker exec sub2api chmod 755 /app/sub2api.new
docker exec sub2api mv -f /app/sub2api.new /app/sub2api   # never `compose up --force-recreate`: the image is 0.1.178
docker restart sub2api | Out-Null
$ok = $false
for ($i = 0; $i -lt 120; $i++) {
    Start-Sleep -Seconds 1
    try { Invoke-RestMethod 'http://127.0.0.1:8080/health' -TimeoutSec 2 | Out-Null; $ok = $true; break } catch { }
}
$final = LiveSha
if ($final -ne $want) { throw "running binary $final != $want" }
if (-not $ok) { throw "no healthy answer after 120 s; run with -Rollback" }
"OK after $i s: sub2api now $final"
