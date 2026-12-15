# Activate the sub2api 0.2.28 + PR 9376 (GPT-6.3 Astra) + local gptcc patch build in the running container.
# Run:      powershell -File $HOME\.gptcc\deploy-20261212-v0.2.28-gpt63\activate.ps1 -NewSha <sha256 of sub2api.new> [-FromSha <sha>]
#           For upgrades from a build other than stock 0.2.27, pass its live SHA-256 as -FromSha.
# Rollback: ... activate.ps1 -Rollback   (binary only; the database dump is pg_backup_pre.dump)
# The connection guard runs once, right before the first container write.
# Both modes abort on open connections or unknown connection state. Stop the clients,
# resolve any probe error, and run it again. If -Rollback is refused because the
# container crash-loops or has no listener, manual recovery is a last resort.
# This cuts connected clients. From the directory containing the verified backup:
#   docker stop sub2api
#   docker cp sub2api.live-0.2.27 sub2api:/app/sub2api
#   docker start sub2api
#   docker exec sub2api chown sub2api:sub2api /app/sub2api
#   docker exec sub2api chmod 755 /app/sub2api
param(
    [switch] $Rollback, [string] $NewSha,
    [ValidateRange(1,2147483)][int] $QuietTimeoutSec = 480,
    [ValidateRange(0,2147483)][int] $PollSeconds = 2,
    [ValidateRange(1,2147483)][int] $ProbeTimeoutSec = 15,
    [ValidatePattern('^([0-9a-f]{64})?$')][string] $FromSha = ''
)
$ErrorActionPreference = 'Stop'
$dir      = Split-Path -Parent $MyInvocation.MyCommand.Path
$expected = '7fe6f0f2a92846434c497df1d06199f9b4e2834cdca91ed4acd60030c4693d5e'  # live stock 0.2.27 (4f41f253f)
$backup   = Join-Path $dir 'sub2api.live-0.2.27'
$dump     = Join-Path $dir 'pg_backup_pre.dump'
function Invoke-Docker {
    $ErrorActionPreference = 'Continue'  # Redirected native stderr is not an exit status in PS 5.1.
    $global:LASTEXITCODE = $null
    try { & docker @args } catch { throw }
    if ($LASTEXITCODE -ne 0) { throw "docker $args exited $LASTEXITCODE" }
}
function LiveSha { (Invoke-Docker exec sub2api sha256sum /app/sub2api).Split(' ')[0] }

function Read-TcpTables($path, $clock, $limit) {
    $cmd = 'exec sub2api cat /proc/net/tcp /proc/net/tcp6'
    $p = New-Object System.Diagnostics.Process
    try {
        $info = $p.StartInfo
        $info.FileName = $path
        $info.Arguments = $cmd
        if ($path -match '\.(cmd|bat)$') {
            $info.FileName = $env:ComSpec
            $info.Arguments = '/d /s /c ""' + $path + '" ' + $cmd + '"'
        }
        $info.UseShellExecute = $false
        $info.CreateNoWindow = $true
        $info.RedirectStandardOutput = $true
        if (-not $p.Start()) { throw 'could not start docker' }
        $output = $p.StandardOutput.ReadToEndAsync()
        if (-not $p.WaitForExit([int][Math]::Max(0L, $limit - $clock.ElapsedMilliseconds))) {
            & "$env:SystemRoot\System32\taskkill.exe" /T /F /PID $p.Id | Out-Null
            throw "probe timed out after $ProbeTimeoutSec seconds"
        }
        if ($p.ExitCode -ne 0) { throw "probe exited $($p.ExitCode)" }
        if (-not $output.Wait([int][Math]::Max(0L, $limit - $clock.ElapsedMilliseconds))) { throw 'probe output timed out' }
        $output.Result
    } finally { $p.Dispose() }
}

function Get-OpenCount($path) {
    try {
        $clock = [Diagnostics.Stopwatch]::StartNew()
        $limit = $ProbeTimeoutSec * 1000
        $text = Read-TcpTables $path $clock $limit
        if ([string]::IsNullOrWhiteSpace($text)) { throw 'empty probe output' }
        $headers = $count = 0
        $listener = $false
        $header = '^sl\s+local_address\s+rem(?:ote)?_address\s+st\s+tx_queue\s+rx_queue\s+tr\s+tm->when\s+retrnsmt\s+uid\s+timeout\s+inode$'
        $ip = '(?:[0-9a-f]{8}|[0-9a-f]{32})'
        $row = "^\d+:\s+($ip):([0-9a-f]{4})\s+($ip):[0-9a-f]{4}\s+([0-9a-f]{2})\s+" +
               '[0-9a-f]{8}:[0-9a-f]{8}\s+[0-9a-f]{2}:[0-9a-f]{8}\s+[0-9a-f]{8}\s+\d+\s+\d+\s+\d+(?:\s+\d+\s+(?:[0-9a-f]{8}|[0-9a-f]{16})(?:\s+-?\d+)*)?$'
        foreach ($line in $text.Split("`n")) {
            $line = $line.Trim()
            if (-not $line) { continue }
            if ($line -match $header) { $headers++; continue }
            if ($line -notmatch $row -or $Matches[1].Length -ne $Matches[3].Length -or !$headers) { throw 'malformed TCP row' }
            if ($Matches[2] -ne '1F90') { continue }
            $peer = $Matches[3]; $state = $Matches[4]
            if ($state -eq '0A') { $listener = $true; continue }
            if ($state -in '06','07' -or $peer -match '^(?:0000000000000000FFFF0000)?[0-9a-f]{6}7F$|^00000000000000000000000001000000$') { continue }
            $count++
        }
        if ($headers -ne 2) { throw "expected two TCP headers, found $headers" }
        if (-not $listener) { throw 'no listener on port 8080' }
        if ($clock.ElapsedMilliseconds -gt $limit) { throw 'probe exceeded time limit' }
        return $count
    } catch { throw "connection state unknown: $($_.Exception.Message)" }
}

function Wait-Quiet {
    $clock = [Diagnostics.Stopwatch]::StartNew()
    $limit = $QuietTimeoutSec * 1000
    $quiet = 0
    try { $path = (Get-Command docker -CommandType Application -TotalCount 1).Path }
    catch { throw "connection state unknown: $($_.Exception.Message)" }
    do {
        $count = Get-OpenCount $path
        if ($count) { $quiet = 0 } else { $quiet++ }
        $left = $limit - $clock.ElapsedMilliseconds
        if ($left -le 0) { break }
        if ($quiet -eq 3) { return }
        if ($PollSeconds) { Start-Sleep -Milliseconds ([Math]::Min($left, $PollSeconds * 1000L)) }
    } while ($clock.ElapsedMilliseconds -lt $limit)
    throw "connections remain: last count $count"
}

if ($Rollback) {
    if (-not (Test-Path $backup)) { throw "no backup at $backup" }
    $src = $backup; $want = $expected
} else {
    $new = Join-Path $dir 'sub2api.new'
    if (-not $NewSha) { throw "-NewSha is required" }
    if ((Get-FileHash $new -Algorithm SHA256).Hash.ToLower() -ne $NewSha) { throw "sub2api.new hash mismatch" }
    $live = LiveSha
    if ($live -eq $NewSha) { "already active"; return }
    if ($live -ne $expected -and (-not $FromSha -or $live -ne $FromSha.ToLowerInvariant())) {
        throw "live binary $live is not the expected $expected; stopping"
    }
    if (-not (Test-Path $dump)) { throw "no database dump at $dump; make it first" }
    if (-not (Test-Path $backup)) {
        if ($live -ne $expected) { throw "no backup at $backup; copy the stock 0.2.27 binary there first" }
        Invoke-Docker cp sub2api:/app/sub2api ($backup -replace '\\', '/')
    }
    if ((Get-FileHash $backup -Algorithm SHA256).Hash.ToLower() -ne $expected) { throw "backup hash mismatch" }
    $src = $new; $want = $NewSha
}
# Staging (docker cp, sha256sum, chown, chmod, mv) runs after this check; the window to the restart is that staging time.
Wait-Quiet
try {
    Invoke-Docker cp ($src -replace '\\', '/') sub2api:/app/sub2api.new
    $staged = (Invoke-Docker exec sub2api sha256sum /app/sub2api.new).Split(' ')[0]
    if ($staged -ne $want) { throw "staged hash $staged != $want" }
    Invoke-Docker exec sub2api chown sub2api:sub2api /app/sub2api.new
    Invoke-Docker exec sub2api chmod 755 /app/sub2api.new
} catch {
    try { Invoke-Docker exec sub2api rm -f /app/sub2api.new } catch { }
    throw
}
Invoke-Docker exec sub2api mv -f /app/sub2api.new /app/sub2api   # never `compose up --force-recreate`: the image is 0.1.178
try { Invoke-Docker restart -t 45 sub2api | Out-Null } catch {
    throw "Binary replaced but restart failed: $($_.Exception.Message); the old process may still run. For activation, a rerun will say already active. Restart the container by hand."
}
$ok = $false
for ($i = 0; $i -lt 120; $i++) {
    Start-Sleep -Seconds 1
    try { Invoke-RestMethod 'http://127.0.0.1:8080/health' -TimeoutSec 2 | Out-Null; $ok = $true; break } catch { }
}
if (-not $ok) { throw "no healthy answer after 120 s; run with -Rollback. If rollback is refused, see manual recovery in the script header." }
$final = LiveSha
if ($final -ne $want) { throw "running binary $final != $want" }
"OK after $i s: sub2api now $final"
