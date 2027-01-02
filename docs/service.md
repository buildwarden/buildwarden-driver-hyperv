# The Hyper-V network service

`warden-hyperv-service.exe` is a small Windows service for hosts that run
BuildWarden builds on Hyper-V. A build needs a network of its own, and
making a virtual switch needs a full administrator. The service does that
one thing for the members of the Hyper-V Administrators group, so their
builds run without elevation.

It is its own program with its own version line. Its interface is protocol
3, in [`specs/hyperv-service/v3.md`](../specs/hyperv-service/v3.md).

## Get it

A release of the Hyper-V driver, tagged `v*`, does not hold the service. The
service's own [releases](https://github.com/buildwarden/buildwarden-driver-hyperv/releases)
are tagged `service/v*`, each an archive with `warden-hyperv-service.exe`.
A driver works with any version of the service that speaks its protocol, 3.

Download the archive and its checksum, and compare the two before you open the
archive. In PowerShell:

```powershell
$version = '0.1.0'
$base = "https://github.com/buildwarden/buildwarden-driver-hyperv/releases/download/service/v$version"
$zip = "warden-hyperv-service_${version}_windows_amd64.zip"
curl.exe -fLO "$base/$zip"
curl.exe -fLO "$base/$zip.sha256"
$sum = (Get-FileHash $zip).Hash.ToLower()
Select-String -SimpleMatch "$sum  $zip" "$zip.sha256"
```

The last line prints the archive's line of the `.sha256` when the archive has the
digest there, and nothing when it has not: then do not open it. The digest shows
that the archive is the one released, not who made it ("A release", below). Then
unpack it:

```powershell
Expand-Archive $zip warden-hyperv-service
cd warden-hyperv-service
(Get-FileHash warden-hyperv-service.exe).Hash.ToLower()
```

`warden-hyperv-service.exe` there is the file to install. The last line prints its
SHA-256, which `install` prints too.

### Build it yourself

This needs [Go](https://go.dev/dl/), and neither git nor make. It builds the
service from this repository's source, at the tag of your driver's release. In
PowerShell:

```powershell
$version = 'v1.0.0-dev.2'    # your driver's release
curl.exe -fLo hyperv-source.zip "https://github.com/buildwarden/buildwarden-driver-hyperv/archive/refs/tags/$version.zip"
Expand-Archive hyperv-source.zip hyperv-source
cd hyperv-source\*
go build -o dist\warden-hyperv-service.exe ./cmd/warden-hyperv-service
```

The last line writes `dist\warden-hyperv-service.exe`, the file to install. In
a clone of this repository that line does the same, and so does `make service`
where there is a make.

## Install

From an elevated shell (Run as administrator), with the file you downloaded
or built (a source build installs exactly as a released file does):

```
warden-hyperv-service.exe install
```

It prints:

```
Installed BuildWardenHyperVService (LocalSystem, automatic start).
  file: C:\Program Files\BuildWarden\warden-hyperv-service.exe
  sha256: <the file's SHA-256>
  pipe: \\.\pipe\buildwarden-hyperv-service (protocol 3)
```

What `install` does, in order, stopping at the first failure:

1. When the service is already registered, it takes none of the steps
   below and checks what is installed instead: see "Install again".
2. Its directory is `BuildWarden` under the Program Files directory, which
   it asks of Windows, and it creates it when it is absent. Before it
   writes anything there it reads back the directory's owner and access
   list. Unless only LocalSystem, Administrators and TrustedInstaller can
   write, delete or change the directory, and it is not a link, it refuses,
   saying what it read, with nothing written: a file already there is left
   as it is, and a directory it created is removed.
3. It copies itself to `warden-hyperv-service.exe` there, as a new file:
   whatever is at that path, with no service registered, is removed first,
   and a link there is removed and never written through. The copy's
   SHA-256 must equal the running file's, and is printed, so you can
   compare it with what `Get-FileHash` says of the file you unpacked. A
   release's `.sha256` is the archive's digest, which is another.
4. It reads back the owner and the access list of the directory again and
   of the copy. Unless only LocalSystem, Administrators and TrustedInstaller
   can write, delete or change them, and neither is a link, it removes its
   copy (and the directory, if it created it), changes no access list and
   refuses, saying what it read.
5. It registers the event log source and the service
   `BuildWardenHyperVService` ("BuildWarden Hyper-V network service",
   LocalSystem, automatic start, no recovery action) and starts it.
6. It reports success only when, within 30 seconds, the service is Running,
   the pipe is served by the service's own process, and a ping answers at
   protocol 3.

The service is registered to run the copy, so the file you ran `install`
from can be moved or deleted afterwards.

Neither file is on `PATH`. PowerShell runs yours from its directory as
`.\warden-hyperv-service.exe install`, and the copy, from any shell, as
`& "$env:ProgramFiles\BuildWarden\warden-hyperv-service.exe" request ping`. Run
`uninstall` with a file of your own: the copy cannot remove itself.

`install`'s refusals, each with its fix:

| Message | To fix |
|---|---|
| `install needs an elevated shell` | open a terminal with Run as administrator and run it again |
| `BuildWardenHyperVService is already installed (<its command>)`, when it runs another file; the same followed by `, with another file: its sha256 is <the copy's>, this file's <yours>`, or by `, and its file cannot be read: <why>` | run `warden-hyperv-service.exe uninstall`, then `install` |
| `BuildWardenHyperVService is marked for deletion` | close the Services console and any tool that has the service open, then install again; a restart clears it |
| `<directory or file> can be written by <principal>`, or `... is a link` | give write access to that directory to administrators only, or remove it, then install again |
| `the copy does not match the running file` | run install again |
| `BuildWardenHyperVService did not reach Running: <why>`, `the pipe name is held by another process`, or `BuildWardenHyperVService does not answer at protocol 3: <why>`, each followed by `; registered: <file>`, on a first install or over a service already installed | see the Application event log, source `BuildWardenHyperVService`; then uninstall and install |
| `read the state of BuildWardenHyperVService: <why>` | see the Application event log, source `BuildWardenHyperVService`; then uninstall and install |

### Install again

`install` can be run again, for example by a setup script on every boot,
with no check of its own first. When the service is already registered,
`install` copies nothing, registers nothing and never replaces it. It
succeeds only when all of these hold:

- the service is registered to run the copy under Program Files, and the
  copy's SHA-256 equals the SHA-256 of the file you ran `install` from;
- the directory and the copy pass the checks of steps 2 and 4: only
  LocalSystem, Administrators and TrustedInstaller can change them, and
  neither is a link;
- the service is Running, its own process serves the pipe, and a ping
  answers at protocol 3, as in step 6. When the service is Stopped,
  `install` starts it first.

It then prints, and exits 0:

```
BuildWardenHyperVService is already installed from this file; it runs.
  file: C:\Program Files\BuildWarden\warden-hyperv-service.exe
  sha256: <the file's SHA-256>
  pipe: \\.\pipe\buildwarden-hyperv-service (protocol 3)
```

The first line ends `it was stopped and is started.` when `install`
started it. Any other registration is refused, with the fix to uninstall
and then install: another file, or a copy that differs from the file you
ran. A service marked for deletion is refused as on a first install.

## Uninstall, and a new version

From an elevated shell:

```
warden-hyperv-service.exe uninstall
```

It stops the service and waits up to 30 seconds for its process to exit.
Then it removes the registration, the event log source, the copy and the
`BuildWarden` directory when that is then empty, reads each again and
prints one line for each:

```
service: removed
event source: removed
file: removed
directory: removed
Networks are left as they are. To remove the service's NAT: Remove-NetNat -Name buildwarden-hyperv-service-nat; then Remove-VMSwitch -Name buildwarden-hyperv-service-nat
```

A line reads `remains: <why>` for a thing that is still there, and the
command then exits 1 with the fix. A directory that holds anything else
reads `left: not empty`, which is not a failure. When the service's
process has not exited, nothing more is removed:
`BuildWardenHyperVService did not stop in 30 s; nothing was removed`, with
the fix `end the process warden-hyperv-service.exe from an elevated shell,
then uninstall again`. When the service is not installed, `uninstall` says
`BuildWardenHyperVService is not installed.`, removes a copy, an event log
source and an empty directory that are still there, and exits 0.

**A new version is one step: `uninstall` with either file, then `install`
with the new file.** `install` never replaces a registered service: with
the new file and the old one registered, it refuses and names the fix.

## Who may use it

LocalSystem, and the members of the built-in Administrators and Hyper-V
Administrators groups, from the same machine only. A member needs no
elevation. To add a user: add them to Hyper-V Administrators, and have them
sign in again.

The service keeps no record of who asked for what and does not tell one
member from another. Any member can remove any build's switch that has no
VM attached, and can fill the 64 build switches or keep the service busy
for a while; members are the machine's Hyper-V administrators, who can
already stop each other's VMs.

The service runs as LocalSystem with its full privileges.

## What it creates on the host, and what it leaves

- Per build: one Private switch named `warden-<build ID>`. A request for a
  build removes it again (`teardown_network`), unless a VM network adapter
  is still attached to it, whatever the VM's state.
- Once: its own NAT, `buildwarden-hyperv-service-nat`, with an Internal
  switch of the same name, on `192.168.240.0/20` with the host address
  `192.168.240.1`. It is made the first time a build asks for a network
  without naming a durable network, and only on a host that has no NAT at
  all. It is shared by every build and nothing removes it: not a teardown,
  and not `uninstall`.

When a request names a durable network (the one `warden setup --driver
hyperv --network <name>` makes), the service uses that network's NAT,
`<name>-nat`, and creates no NAT. It never uses any other NAT: on a host
that has another NAT and no durable network named, it refuses and names
that NAT, and changes nothing.

**The cap.** A host holds at most 64 switches named as a build's
(`warden-` and eight lowercase letters and digits), of any type. Past that
a new build is refused with `too_many_networks`; remove the ones no build
uses:

```
warden-hyperv-service.exe request teardown_network --build-id <id>
```

**Removing the service's NAT.** Once no build is running, from an elevated
shell:

```
Remove-NetNat -Name buildwarden-hyperv-service-nat
Remove-VMSwitch -Name buildwarden-hyperv-service-nat
```

The service makes it again when a build next needs it.

## The commands

| Command | What it does |
|---|---|
| `install`, `uninstall` | above; each from an elevated shell |
| `request <ping\|ensure_network\|teardown_network> [--build-id <id>] [--network <name>]` | sends one request to the service and prints its response as one line of JSON |
| `run` | the service control manager's entry. From a shell it refuses: `run is started by the service control manager` |
| `version` | prints `warden-hyperv-service <version> (protocol 3)`; a source build says `dev` |
| `--help` | prints the usage |

Anything else, `help`, `-h` and a flag written as `--build-id=<id>`
included, prints the usage on standard error and exits 2: a flag's value is
the argument after it.

Each command prints its result on standard output. An error is `ERROR:
<message>` and, when there is one, `To fix: <fix>`, on standard error.
Exit codes: 0 done, 1 failed, 2 a usage error.

`request` sends the build ID and the network exactly as given, without
checking them, so that the service's own answers can be seen. It exits 0
when the response's `ok` is true, and 1 when it is false or the pipe did
not answer. It waits 5 seconds to connect, then 165 seconds for
`ensure_network`, 105 for `teardown_network` and 2 for `ping`. For example:

```
> warden-hyperv-service.exe request ensure_network --build-id k3v9x2ab
{"version":3,"ok":true,"network":{"build_switch":"warden-k3v9x2ab","build_switch_id":"5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90","build_switch_created":true,"nat":"buildwarden-hyperv-service-nat","nat_switch_id":"0d9e8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b","nat_created":true,"nat_prefix":"192.168.240.0/20","host_ip":"192.168.240.1"}}
```

When the pipe does not open, `request` says `the service does not answer on
\\.\pipe\buildwarden-hyperv-service: <why>`; the fix is to install the
service or start it (`Start-Service BuildWardenHyperVService`), and, when
Windows refused access, to join the Hyper-V Administrators group and sign
in again. When the pipe is served by a process that is not the registered
service, it sends nothing and says `the pipe ... is not served by
BuildWardenHyperVService`.

The error codes of a response, with each one's message and fix, are in
the specification, under "Error codes".

## The event log

The service logs to the Windows Application event log, under the source
`BuildWardenHyperVService`, and keeps no file. In Event Viewer: Windows
Logs, Application; or:

```
Get-WinEvent -FilterHashtable @{LogName='Application'; ProviderName='BuildWardenHyperVService'}
```

| Event | What |
|---|---|
| 1 | started: the version, the protocol and the pipe |
| 2 | stopped |
| 3 | it could not listen, or could no longer accept connections, with why; for example the pipe name is held by another process. The service then stops |
| 10 | one `ensure_network` or `teardown_network`: the build ID, how it ended, what it made, found, removed and did not remove, and the time it took |
| 11 | how many operations of the last minute were not logged, past 60 a minute |
| 12 | the refused requests of the last minute, counted by error code, with none of their text |
| 13 | a request that was dropped because its client left before its turn |
| 14 | an operation the service's stop ended, with what it had begun and made |

A ping is not logged. Text from the host is logged with control characters
removed and percent signs replaced, so the log cannot expand it.

## Beside the old service

`warden.exe` up to v0.7.0-dev.10 has an older helper of its own: the service
`WardenHyperV` on the pipe `\\.\pipe\warden-hyperv-svc`, which only the Hyper-V
driver inside those versions uses. A later `warden` has neither the driver nor a
command for the service, which no longer starts once that `warden.exe` replaces the
old one. Remove it once nothing runs that driver, from an elevated shell: with the
`warden.exe` that installed it, before you replace that,

```
warden hyperv service uninstall
```

or afterwards:

```
sc.exe stop WardenHyperV
sc.exe delete WardenHyperV
```

`install` and `uninstall` here never touch it. This service has another name and
another pipe, so both can be installed at once, and neither answers for the other.

What the two share on one machine:

- Both name a build's switch `warden-<build ID>`. This service acts on any
  such switch that passes its checks, whichever of the two created it.
- Both would put a NAT on `192.168.240.0/20`, and a host has one NAT in
  practice. **On a machine that runs both, run `warden setup --driver
  hyperv` once, from an elevated shell, and send the durable network's
  name** (`--network <name>` with `request`): both then use the durable
  network's NAT.
- The two do not wait for each other. Where their work meets, one request
  is refused or answers `host_failed`, and changes nothing.

## How it reaches the host

Through Windows PowerShell, started by its full path under the system
directory with `-NoProfile -NonInteractive`, an environment the service
builds itself, and constant scripts. A request's build ID and network name
are matched whole against strict patterns before any use, and reach a
script only as environment variables it reads as data. The specification
says more under "How a value reaches the host".

Each call to the host starts PowerShell once, and the time of a request is
mostly those starts. An `ensure_network` is three: one script reads
everything the request is judged by, one creates the build switch, and the
same read again gives the answer. It is two when the build switch is there
already, six the one time the service's own NAT is made, and one when it
is refused before any change. A `teardown_network` is two: one script
reads the switch of the build's name, and one counts its adapters and,
when there are none, removes it and reads the host again. It is two as
well when it answers `in_use`, where the second script ends with the
count, and one when the switch is absent, the name is refused, or the
host cannot be read. An `ensure_network` that fails after it began to
create something adds one start for each thing it created, which removes
the thing and reads the host again, and one start, a read, for each thing
whose creating call failed. Event 10 gives the time each request took.

When `ensure_network`'s read of the host fails, the `host_failed` message
says which part of it failed: `read the switches`, `read the NATs`,
`read the host addresses of <the NAT>`, or `read the network` when that is
not known. When a read of `teardown_network` fails, the message says
`read the switch <the build switch>`. When a creating call or
`teardown_network`'s removal fails, the message names the thing:
`create the switch <name>`, `add the host address to <name>`,
`create the NAT <name>` or `remove the switch <name>`.

## A release

A release is a GitHub release named for its tag, `service/v<version>`,
with `warden-hyperv-service_<version>_windows_amd64.zip` (the binary,
`LICENSE` and this page) and its `.sha256`. It is windows/amd64 only. It
has no code signature and no attestation: the checksum tells you which
archive you have, and is not a statement about who made it. A file you built
or patched yourself is installed and used in exactly the same way.
