# Suspends or resumes a process by ID, for the native round's case of a
# driver that cannot run its teardown. Windows has no command for it.
#
#   suspend-process.ps1 -Id <pid>           suspends every thread of the process
#   suspend-process.ps1 -Id <pid> -Resume   resumes them
#
# It needs the right to suspend the process: the same user, or an elevated
# shell. Exit 0 when the call succeeded, 1 with the system's error otherwise.
param(
    [Parameter(Mandatory = $true)][int]$Id,
    [switch]$Resume
)
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class WardenSuspend {
    [DllImport("kernel32.dll", SetLastError = true)]
    public static extern IntPtr OpenProcess(uint access, bool inherit, int pid);
    [DllImport("kernel32.dll", SetLastError = true)]
    public static extern bool CloseHandle(IntPtr handle);
    [DllImport("ntdll.dll")]
    public static extern int NtSuspendProcess(IntPtr handle);
    [DllImport("ntdll.dll")]
    public static extern int NtResumeProcess(IntPtr handle);
}
"@
# PROCESS_SUSPEND_RESUME
$handle = [WardenSuspend]::OpenProcess(0x0800, $false, $Id)
if ($handle -eq [IntPtr]::Zero) {
    $code = [System.Runtime.InteropServices.Marshal]::GetLastWin32Error()
    Write-Error "cannot open process $Id (error $code)"
    exit 1
}
try {
    if ($Resume) { $status = [WardenSuspend]::NtResumeProcess($handle) }
    else { $status = [WardenSuspend]::NtSuspendProcess($handle) }
} finally {
    [void][WardenSuspend]::CloseHandle($handle)
}
if ($status -ne 0) {
    Write-Error ("the system refused (status 0x{0:X8})" -f $status)
    exit 1
}
if ($Resume) { "resumed process $Id" } else { "suspended process $Id" }
