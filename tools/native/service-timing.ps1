<#
.SYNOPSIS
Times the installed Hyper-V network service: one ensure_network, one
teardown_network, and two ensure_network requests sent at once.

.DESCRIPTION
For a native round on a Windows host with Hyper-V. Run it from a shell that
is not elevated, as a member of Hyper-V Administrators, once the service of
the build under test is installed (warden-hyperv-service.exe install, from
an elevated shell). It sends every request through
"warden-hyperv-service.exe request", so it reaches the host only as any
client does.

It prints, for each request, the response, the exit code and the time the
client waited; then the service's own entries for those requests from the
Application event log (event 10, which ends with "took <time>"). The
service's time is the one to record: the client's adds the start of the
client's own process. It removes every build switch it asked for before it
ends, also after a failure, and exits 1 when a request failed or a switch
could not be removed.

It makes three build switches in all, one at a time or two at once, under
build IDs it draws at random, and nothing else. On a host whose only NAT is
a durable network's, name that network with -Network: without it the
service refuses, because it makes its own NAT only on a host with no NAT.

.EXAMPLE
powershell -NoProfile -ExecutionPolicy Bypass -File tools\native\service-timing.ps1 -Network warden-dev
#>
param(
    # The binary whose request command is used: the one this worktree built.
    [string]$Exe = (Join-Path $PSScriptRoot '..\..\dist\warden-hyperv-service.exe'),
    # The durable network to name in ensure_network; none when empty.
    [string]$Network = ''
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$Exe = (Resolve-Path -LiteralPath $Exe).Path
$began = Get-Date
$script:failed = $false
$made = New-Object System.Collections.Generic.List[string]

function New-BuildId {
    $letters = 'abcdefghijklmnopqrstuvwxyz0123456789'
    $id = ''
    foreach ($i in 1..8) { $id += $letters[(Get-Random -Maximum $letters.Length)] }
    return $id
}

function Get-RequestArguments([string]$Op, [string]$Id) {
    $arguments = @('request', $Op, '--build-id', $Id)
    if ($Op -eq 'ensure_network' -and $Network -ne '') { $arguments += @('--network', $Network) }
    return $arguments
}

# Sends one request, waits for it and prints what came back.
function Send-Request([string]$Op, [string]$Id) {
    $arguments = Get-RequestArguments $Op $Id
    $watch = [System.Diagnostics.Stopwatch]::StartNew()
    $response = & $Exe @arguments
    $code = $LASTEXITCODE
    $watch.Stop()
    Write-Output ('{0} {1}: exit {2}, the client waited {3:N3} s' -f $Op, $Id, $code, $watch.Elapsed.TotalSeconds)
    Write-Output ('    ' + ($response -join ' '))
    if ($code -ne 0) { $script:failed = $true }
}

try {
    Write-Output ('binary: ' + $Exe)
    Write-Output ('sha256: ' + (Get-FileHash -LiteralPath $Exe -Algorithm SHA256).Hash.ToLower())
    $response = & $Exe request ping
    Write-Output ('ping: exit ' + $LASTEXITCODE + ' ' + ($response -join ' '))
    if ($LASTEXITCODE -ne 0) { throw 'the service does not answer a ping' }

    Write-Output ''
    Write-Output '== one ensure_network, then one teardown_network =='
    $one = New-BuildId
    $made.Add($one)
    Send-Request 'ensure_network' $one
    Send-Request 'teardown_network' $one

    Write-Output ''
    Write-Output '== two ensure_network requests at once =='
    $pair = @((New-BuildId), (New-BuildId))
    $started = @()
    foreach ($id in $pair) {
        $made.Add($id)
        $out = Join-Path ([System.IO.Path]::GetTempPath()) ('service-timing-' + $id + '.txt')
        $p = Start-Process -FilePath $Exe -ArgumentList (Get-RequestArguments 'ensure_network' $id) `
            -NoNewWindow -PassThru -RedirectStandardOutput $out
        $null = $p.Handle   # keeps the exit code and the exit time readable
        $started += @{ Id = $id; Process = $p; Out = $out }
    }
    foreach ($s in $started) {
        $s.Process.WaitForExit()
        $waited = ($s.Process.ExitTime - $s.Process.StartTime).TotalSeconds
        Write-Output ('ensure_network {0}: exit {1}, the client waited {2:N3} s' -f $s.Id, $s.Process.ExitCode, $waited)
        Write-Output ('    ' + ((Get-Content -LiteralPath $s.Out) -join ' '))
        Remove-Item -LiteralPath $s.Out
        if ($s.Process.ExitCode -ne 0) { $script:failed = $true }
    }
} finally {
    Write-Output ''
    Write-Output '== removing the build switches this run asked for =='
    foreach ($id in $made) {
        $response = & $Exe request teardown_network --build-id $id
        Write-Output ('teardown_network ' + $id + ': exit ' + $LASTEXITCODE + ' ' + ($response -join ' '))
        if ($LASTEXITCODE -ne 0) { $script:failed = $true }
    }

    Write-Output ''
    Write-Output '== the service''s entries (event 10) since this run began =='
    $filter = @{ LogName = 'Application'; ProviderName = 'BuildWardenHyperVService'; Id = 10; StartTime = $began }
    $events = @(Get-WinEvent -FilterHashtable $filter -ErrorAction SilentlyContinue | Sort-Object TimeCreated)
    foreach ($e in $events) {
        Write-Output ($e.TimeCreated.ToString('HH:mm:ss.fff') + ' ' + $e.Message)
    }
    if ($events.Count -eq 0) { Write-Output '(none found)' }
}

if ($script:failed) { exit 1 }
exit 0
