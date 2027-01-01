# The Hyper-V driver

`warden-driver-hyperv.exe` is the BuildWarden driver for Hyper-V: it runs a
build in a Windows guest on a Windows host, behind a relay VM that is the
build VM's only network peer. It speaks the driver contract, version 1
(`specs/driver-contract/v1.md` in `buildwarden/buildwarden`), and `warden`
calls it when it finds the file on `PATH`, in the folder `warden driver install`
puts drivers in, or beside itself:

```
warden build --driver hyperv --script build.ps1
warden doctor --driver hyperv
```

A build names the script it runs, with `--script`, `WARDEN_SCRIPT` or `script` in
`warden.toml` ([The build input](https://github.com/buildwarden/buildwarden/blob/v0.7.0-dev.11/docs/book/src/guide/configuration.md#the-build-input));
`warden` looks for none. A Dockerfile builds only in a container, so `warden`
refuses one here.

The driver reads no environment variable. Everything it is told comes from
`warden`'s request: flags, and keys of `warden.toml`.

## What a host needs

| What | Where | How it gets there |
|---|---|---|
| `warden-driver-hyperv.exe` | among the drivers `warden` installed, on `PATH` or beside `warden.exe` | `warden driver install hyperv` ([Install the driver](#install-the-driver)), a release by hand ([From a release](#from-a-release)), or `make build` in a clone of this repository, with Go and make, writes it to `dist\`; the guest executor is inside either |
| The relay | `warden`'s cache, `%LOCALAPPDATA%\warden` | the driver downloads it at the first build; see "The relay" |
| The Hyper-V network service | installed once, from an elevated shell: `warden-hyperv-service.exe install` | a release of its own, `service/v0.1.0`, has the file: [Get it](service.md#get-it) |
| A prepared Windows base image | the driver's cache | `warden image prepare --driver hyperv`, once before the first build |
| The account | a member of Hyper-V Administrators | add it, then sign out and in again |

Use `warden` 0.7.0-dev.11 or later, which this driver is built and tested with and
which is the first with a file for Windows: [Get `warden`](#get-warden). One before
0.7.0-dev.10 refuses the driver, whose `describe` leaves out a capability it
requires.

Where this page says "from an elevated shell", open it with Run as
administrator. When that shell is another account's, `warden` is not on its
`PATH`: give both by path, as `& C:\tools\warden.exe setup --driver
C:\tools\warden-driver-hyperv.exe --network <name>`. `warden-hyperv-service.exe`
is on no `PATH` either: [its page](service.md#install) says how to run it.

The driver and the service are separate programs with versions of their own.
What must match is the service's protocol, 3 for this driver, which `doctor`
checks. The files `hyperv-relay-boot.vhdx`, `hyperv-relay-boot.link-channel` and
`hyperv-relay-boot.source`, which an earlier version of this driver read
beside itself, are no longer read and can be deleted.

A driver built with plain `go build` has no guest executor: it answers
`describe`, `doctor`, `setup`, `reap`, `clean` and the image commands, and
refuses a build with `this warden-driver-hyperv.exe was built without the
guest executor`; build it with `make build`.

`warden doctor --driver hyperv` shows every check of a build as one row each
and ends `Not ready: <first reason>` when one blocks. It changes nothing on
the host.

### Get `warden`

A [release of `warden`](https://github.com/buildwarden/buildwarden/releases), from
v0.7.0-dev.11 on, has `warden.exe` in a `.zip` for Windows on x86-64. In
PowerShell:

```powershell
$version = '0.7.0-dev.11'
$base = "https://github.com/buildwarden/buildwarden/releases/download/v$version"
$zip = "buildwarden_${version}_windows_amd64.zip"
curl.exe -fLO "$base/$zip"
curl.exe -fLO "$base/checksums.txt"
$sum = (Get-FileHash $zip).Hash.ToLower()
Select-String -SimpleMatch "$sum  $zip" checksums.txt
```

The last line prints the archive's line of `checksums.txt` when the archive has the
digest there, and nothing when it has not: then do not open it. Unpack it, and put
its directory on `PATH`, here for this shell alone:

```powershell
Expand-Archive $zip "$HOME\warden"
$env:Path = "$HOME\warden;$env:Path"
warden --version                 # warden version 0.7.0-dev.11
```

### Install the driver

In PowerShell:

```powershell
warden driver install hyperv
warden driver list               # hyperv: installed
warden doctor --driver hyperv    # what the host still lacks, with the fix of each
```

`warden` downloads it from [BuildWarden's driver
registry](https://github.com/buildwarden/buildwarden/blob/v0.7.0-dev.11/docs/book/src/guide/configuration.md#driver-registries),
and does so by itself when a build needs the driver and it is not installed. The rest
of the table above is still the host's: the network service above all, which no driver
download holds ([Get it](service.md#get-it)).

An earlier `warden`, up to v0.7.0-dev.10, has an old Hyper-V driver compiled into it,
which it runs when it finds no `warden-driver-hyperv.exe`. Nothing on this page applies
to that one ([Coming from the driver inside
`warden`](#coming-from-the-driver-inside-warden)).

### From a release

By hand: a [release](https://github.com/buildwarden/buildwarden-driver-hyperv/releases)
of the driver, tagged `v*`, has it as one file for a Windows host on x86-64,
which needs nothing beside it but `warden`. The rest of the table above
is still the host's: the driver's release does not hold the network service,
whose own releases are tagged `service/v*`, and without the service installed
no build runs. [Get it](service.md#get-it) has the commands. Take the driver's file
and its registry entry, which has the file's digest, in PowerShell:

```powershell
$version = 'v1.0.0-dev.2'
$base = "https://github.com/buildwarden/buildwarden-driver-hyperv/releases/download/$version"
curl.exe -fLO "$base/warden-driver-hyperv-windows-amd64.exe"
curl.exe -fLO "$base/registry-entry-hyperv-windows-amd64.json"
$sum = (Get-FileHash warden-driver-hyperv-windows-amd64.exe).Hash.ToLower()
Select-String -SimpleMatch "sha256:$sum" registry-entry-hyperv-windows-amd64.json
```

The last line prints the entry's `location` when the file has the digest
there, and nothing when it has not. The digest shows that the file is the one
released, not who made it: the file has no code signature. Then save it as
`warden-driver-hyperv.exe` beside `warden.exe`, or in a directory on `PATH`.
`warden` looks on `PATH` first, then among the drivers it installed, then beside
itself:

```powershell
Move-Item -Force warden-driver-hyperv-windows-amd64.exe (Join-Path (Split-Path (Get-Command warden).Source) warden-driver-hyperv.exe)
warden driver list               # hyperv: this file
warden doctor --driver hyperv    # what the host still lacks, with the fix of each
```

## Commands

| Command of `warden` | What the driver does |
|---|---|
| `build` | runs the build; see "A build" |
| `doctor` | the rows above |
| `setup --network <name>` | makes or adopts a durable network; see "The network" |
| `image prepare` | readies the Windows base and prepares the layer builds boot from |
| `image list` | `base`, `prepared` and each `older` layer of the driver's store |
| `image verify` | checks the store's recorded layers against their files |
| `clean` | removes what builds left; with `--cache`, the driver's cache too |

The network service is managed only by `warden-hyperv-service.exe`. The command
`warden hyperv service ...`, which `warden` had up to v0.7.0-dev.10, managed
another one ([Beside the old service](service.md#beside-the-old-service)).

## Flags and keys

| Flag | Key in `warden.toml` | Commands | Meaning |
|---|---|---|---|
| `--network` | `[driver.hyperv] network` | build, doctor, setup | the durable network whose NAT builds use; no default |
| | `[driver.hyperv] cache_dir` | build, doctor, image commands, clean | the driver's cache, an absolute path; default `%LOCALAPPDATA%\buildwarden\hyperv` |
| | `[driver.hyperv] windows_image` | image prepare | the Windows base, a URL or a local path, when no `--source` is given |
| | `[driver.hyperv] windows_image_update` | image prepare | `auto` (pick up new media at that URL) or `reuse` |
| | `[driver] image_refresh_after` | build | age at which a prepared image is refreshed in the background (default 7 days) |
| | `[driver] image_min_grace` | build | least evaluation grace a build needs (default 24 hours) |
| | `[driver] relay_source`, `relay_shapes`, `relay_verify`, `relay_memory_mb`, `relay_cpus` | build, doctor | the relay and the size of its VM; see "The relay" |
| `--nat-prefix`, `--host-ip` | | setup | the durable NAT's prefix and the host's address in it (default `192.168.240.0/20`, `192.168.240.1`) |
| `--sha256`, `--force`, `--name`, `--keep-vms` | | image prepare | pin and verify the download; fetch again; the registry name; keep the prepare VM |

A key given under `[driver]` is read under `[driver.hyperv]` first, for this
driver alone.

The keys that had a name under `[vm]` (`network`, `windows_image`,
`windows_image_update`, `image_refresh_after`, `image_min_grace`) are still
read under it until 1.0. `setup` has no `--slots`: this driver makes and uses
no slot switch.

`--image <file>`, given with `--script`, boots a prepared disk as it is: `.vhd` is
generation 1 and `.vhdx` generation 2. A `.vhdx` cannot be made to boot
generation 1. `WARDEN_IMAGE` with `WARDEN_SCRIPT`, and `image` beside `script` in
`warden.toml`, mean the same, and the driver's messages say `--image` for all
three. `WARDEN_IMAGE` never names a relay.

## The relay

The relay VM boots the `hyperv-vm/v1` entry of a
[buildwarden-relay](https://github.com/buildwarden/buildwarden-relay) release: a
disk whose one service is the relay. The driver runs one release unless you
name another, `v1.0.0-dev.2`, which it downloads once into
`%LOCALAPPDATA%\warden` and says so:

```
[warden] Downloading relay 1.0.0-dev.2 from https://github.com/buildwarden/buildwarden-relay/releases/download/v1.0.0-dev.2/
```

These keys, in `[driver.hyperv]` for this driver alone or in `[driver]` for
every driver that reads them, choose the relay and the size of its VM
([Configuration](https://github.com/buildwarden/buildwarden/blob/v0.7.0-dev.11/docs/book/src/guide/configuration.md)
has what each accepts):

| Key | Default | Accepts |
|---|---|---|
| `relay_source` | the release above | an `https` URL or a path of a release |
| `relay_shapes` | `["hyperv-vm/v1"]` | `hyperv-vm/v1`, the one entry this driver runs |
| `relay_verify` | `none` | `none`, `manifest`, or `sha256:<hex>` of the release's manifest |
| `relay_memory_mb` | what the release states: 512 in the one above | an even number, from that figure to the host's memory |
| `relay_cpus` | 4, or half the host's logical processors, rounded up, whichever is lower | 1 to the host's logical processors |

```toml
[driver.hyperv]
relay_source = 'D:\relay\v1.0.0-dev.2'
relay_verify = "manifest"
relay_memory_mb = 1024
relay_cpus = 2
```

A source that cannot be read, a check that fails and a size out of its range
are each an error before any VM exists: no other source is tried, and no size
is raised or lowered to fit. `warden doctor --driver hyperv` checks the keys
without downloading, and shows them on its `Relay` row; what depends on the
release, `relay_memory_mb`'s least value among it, is checked by the build. To
use a release with no network, download its files into a directory and name it
as `relay_source`. A release before `1.0.0-dev.1` cannot be named there: the driver
refuses its manifest, in every build, as `not a relay release's manifest, version 1`.

The disk is copied into the build's work directory before it is checked, and
Hyper-V opens the copy, never the cache's: the relay VM writes to a
differencing disk over it. The disk is not signed for Secure Boot, so the
relay VM has it off. Its Time Synchronization service is turned on and read
back on before it starts, since the relay judges certificates by its clock.

The relay also takes `[relay] trailing_download_timeout_seconds`, how long
the relay waits, when a build completes, for downloads still running
([Configuration](https://github.com/buildwarden/buildwarden/blob/v0.7.0-dev.11/docs/book/src/guide/configuration.md#downloads-still-running-when-a-build-completes-relay-trailing_download_timeout_seconds)).

**`relay.log`**, in the build's output directory, is the relay VM's console,
from its first line until the VM is off: the image's boot and the relay's own
log. `-v` shows it on standard error as it comes. Were a relay to print the
build's claim token, it is written as `<claim token>`. When part of the
console could not be read or written, a line says so:
`[warden] warning: the relay VM's console is not whole in <output>\relay.log:
<error>`.

A relay VM that powers off before it is claimed ends the build within
seconds, with the last lines of its console:

```
[warden] ERROR: the relay exited before it was claimed: the relay VM warden-relay-<id> powered off: <the console's last lines, joined by " / ">; its console is in <output>\relay.log
```

A relay VM whose kernel panics stops and stays on: that build ends when the
claim's own time is up, and `relay.log` has the reason.

## The network

Every build asks the network service for its network, by build ID. The
service makes the build's own Private switch, `warden-<build ID>`, and tells
the driver which NAT the relay's upstream uses:

- With no network configured, the service's own NAT,
  `buildwarden-hyperv-service-nat`, which it makes on `192.168.240.0/20` the
  first time. A host that configures nothing needs no `setup`.
- With `[driver.hyperv] network = "<name>"`, the NAT `<name>-nat`, which
  `warden setup --driver hyperv --network <name>` makes once from an elevated
  shell. A host that already has another NAT needs this: the service makes
  its own only on a host with none.

What answers a build on either NAT, and what it rests on, is in "The build
link".

A network name is 1 to 32 lowercase letters, digits and inner hyphens, and
is neither `warden-<8 characters>` nor `buildwarden-hyperv-service`. A name
outside that is refused by `build`, `doctor` and `setup` alike. A network made
under such a name is not renamed: once nothing uses it, remove it from an
elevated shell (`Remove-NetNat -Name "<name>-nat"; Remove-VMSwitch -Name
"<name>-nat"`), run `setup` with the new name, and set the key.

`setup` makes or adopts exactly three things: the Internal switch
`<name>-nat`, the host's address on it, and the NAT. It reads first and
refuses before any change: no name; a name outside the rule; a `--host-ip`
outside `--nat-prefix`; a `--nat-prefix` given without `--host-ip` (no
address is taken for a prefix that was given); a `--nat-prefix` that
overlaps the build link; a shell that is not elevated; a NAT `<name>-nat` on
another prefix or with another host address; any other NAT on the host. It
removes nothing. Each refusal and its fix is in "Messages and fixes".

When the service does not answer, the message says which of its states the
driver found and what to do:

| State | Fix |
|---|---|
| not installed | from an elevated shell: `warden-hyperv-service.exe install` |
| installed, not running | from an elevated shell: `Start-Service BuildWardenHyperVService` |
| running, no answer | try again; it may be serving other builds. If it repeats with no build running, `Restart-Service BuildWardenHyperVService` and see the Application event log, source `BuildWardenHyperVService` |
| another protocol | install the `warden-hyperv-service.exe` that matches this driver: `uninstall`, then `install` with that file |

`warden` itself stops a build when the service is not installed, before the
driver runs: `driver "hyperv": the Windows service BuildWardenHyperVService is
not registered`, with the service's page as the fix. A build that names no
driver passes this one over then.

When the service refuses a build's network, the message is `the Hyper-V
network service refused the network of build <id> (<code>): <its message>`
with the fix for that code: the service's own for `nat_unusable`,
`ambiguous_name` and `switch_wrong_type`; `warden clean --driver hyperv` for
`too_many_networks`; build again for `timeout`; the Application event log
for `host_failed` and `internal`.

## A build

The driver checks, in order: the settings; the relay's keys and its VM's
size, the executor, the cache and the prepared image; the account's token;
the chain of an `--image`; the service; and then, in one read, the host (the hypervisor, the
NAT the build would use, the resolvers). The first check that fails refuses
the build before anything exists. Then it saves the build's state file, makes
the work directory, gets the relay's release into it and checks the size of
its VM against it, asks the service for the network (refusing a switch the
service found rather than created), starts the relay VM
(`warden-relay-<id>`), and, once `warden` has claimed the relay, the build VM
(`warden-build-<id>`), with no COM port and no integration service on, read
back before it starts, on a segment that holds exactly those two VMs.

At the end it removes both VMs, asks the service to remove the switch, and
removes the work directory, in that order, and reads each result. Anything
that stayed fails the build with a message naming each object and its fix,
and the work directory is then kept, so that `warden clean --driver hyperv`
finds the build again.

The teardown fits in 50 seconds. `teardown_timeout` below 60 seconds can end
it in a kill, and the reap that follows has the same 50 seconds.

`--keep-vms` leaves the VMs, their disks, the work directory and the switch
`warden-<id>`, and lists them; `warden clean --driver hyperv` removes them.

## The build link

Only the build's own relay answers the build (DRV-79). On this driver that
holds **by construction** (DRV-80) in both configurations it has, the
service's NAT and a durable network's NAT: every part of the build VM's paths
is made for its build and removed at its teardown. There is no part that
rests on the host's or the operator's configuration, so no per-build check
of one and no `doctor` row of one, and `doctor` needs no privilege beyond
the Hyper-V Administrators membership every build needs. This driver has no
network slots and makes no network in its own process.

What the words mean here:

- **The host** is the Windows machine: every address it holds (its LAN
  addresses, its vNIC on the NAT, loopback), every process on it, its named
  pipes, and the services it registers for Hyper-V sockets.
- **Another build** is another hyperv build's relay VM, build VM, switch
  `warden-<id>` and work directory, whether it runs alongside, ran before or
  was kept with `--keep-vms` (which leaves both its VMs running, its relay
  on the shared NAT).
- **The build VM's paths** are its one network adapter, on its own Private
  switch `warden-<id>` whose only other adapter is its relay VM's first; its
  disks, a differencing overlay over a layer no build writes, and its seed
  ISO; and the VMBus devices every Hyper-V VM has, Hyper-V sockets among them.

How each is made for the build:

- **No COM port.** The build VM's COM ports are wired to nothing on the
  host; the guest's writes to COM1 are best effort, so a build runs the same.
  A boot that fails is read from `build-output.log`, and the disk kept with
  `--keep-vms`. The relay VM keeps its COM1: it is the relay's console, which the driver
  reads into `relay.log`, and the relay's image takes no input from it.
- **No integration service.** Every integration service Hyper-V lists for
  the build VM (Guest Service Interface, Heartbeat, Key-Value Pair Exchange,
  Shutdown, Time Synchronization, VSS, and any other) is disabled at its
  creation and read back before it starts; one that is on is a defect and
  the VM is not started. So nothing of the host sets the guest's
  clock while the build runs. It is corrected once, as the build starts and
  before anything connects: Hyper-V starts the VM's clock at the host's local
  time, and the first line of the guest's bootstrap moves it by the difference
  between the host's and the guest's time zones. The prepare VM, which runs outside any build, keeps its services.
- **Only a switch made for it.** A build whose switch `warden-<id>` the
  service found rather than created is refused before any VM; the check at
  the build VM's start (one Private switch, exactly the two VMs) stays.
- **No other build's disk.** The chain of an `--image` is read before
  anything exists, and refused where an element is not on a local volume (a
  share is served by an endpoint beyond the relay) or lies, links resolved,
  in a hyperv build's work directory `warden-hyperv-<id>-*`, running or kept
  (its overlay holds what that build wrote).

Two things the driver cannot make per build, each named, and why neither is
a part:

- **The NAT's Internal switch** is the relay VM's upstream, as QEMU's user
  network is a qemu relay VM's. No build VM's adapter is on it: every relay's
  second adapter is, with the host's vNIC and every other build's relay, kept
  ones running. The relay's image accepts on that adapter only
  established traffic and new TCP 8301, and the claim listener closes once
  answered, so a claimed relay answers nothing another relay dials; in the
  window before another build's claim, that relay's claim listener answers
  and asks for its token. This rests on every VM on the NAT being a relay
  whose image drops new upstream flows: a VM that is not one, or a relay from
  an older disk (an earlier Hyper-V driver's, sharing the NAT), can answer a build
  through its relay with nothing checked or refused.
- **Hyper-V sockets** are a channel the hypervisor gives every VM, as the
  virtual Mac's platform devices are vz's; no VM setting removes them. A VM
  reaches a host service on them only when the host registers it under
  `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Virtualization\GuestCommunicationServices`
  and a host process listens on it. A host whose software does both (Docker
  Desktop's Hyper-V backend, for one) can answer a build there, with nothing
  checked or refused.

Hyper-V's management (VMConnect, the synthetic keyboard, connecting an
adapter) is the control of the build's own user over its VMs, as a process of
the same user is on qemu; it is no path that answers a build.

**What a build reaches through its relay** is the relay's reach, not the build
link's. The relay VM's upstream is the NAT, on which the host holds an address
(`192.168.240.1` on the service's own). The relay answers `502` for loopback,
private and link-local addresses and the cloud metadata addresses, so a build
does not reach the host at its address on the NAT, another build's relay, the
LAN or `169.254.169.254`. Each attempt is in the ledger.

- **Your host's own public address is reached.** An address of the host that
  is not private (a server's public IPv4, or a VPN's address in
  `100.64.0.0/10`) is an upstream like any other: through its relay and
  WinNAT, a build reaches what the host listens on there, from inside the
  host's firewall, and the ledger records it. Bind a service that no build may
  reach to the host's loopback.
- **`[vm] upstream_allow`** lets builds reach the private addresses it lists
  ([Configuration](https://github.com/buildwarden/buildwarden/blob/v0.7.0-dev.11/docs/book/src/guide/configuration.md#private-addresses-a-build-may-reach-vm-upstream_allow)).
  List a service's own address. The host's address on the NAT opens every
  service the host listens on there, whatever its port.

It is validated natively on `windows-hyperv` with `make build-link`, in both
configurations; each run's evidence names the host's Windows build and the
guest's image. On the link every address must answer the build exactly as
one that exists nowhere (192.0.2.1) does, with one exception: a Windows
guest holds 169.254.0.0/16 on-link and looks for such an address by ARP on
the build's switch, not through the relay, so there nothing answering on any protocol also passes, and its line says so. Through the relay, the
relay's own loopback, each private address of the host and `169.254.169.254`
must answer `502` and be in the ledger. An address of the host that is not
private must be carried and recorded, on a line that says so; on a host that
has none, a line says that instead.

## What can stay, and how it is removed

| Message | Fix |
|---|---|
| `the VM <name> is still on the host after its removal` | `warden clean --driver hyperv`; if it stays, from an elevated shell: `Remove-VM -Name <name> -Force` |
| `the switch warden-<id> still has <n> VM network adapter(s) attached and was not removed` | find them (`Get-VMNetworkAdapter -All \| Where-Object SwitchName -eq 'warden-<id>'`), remove or disconnect those VMs, then `warden clean --driver hyperv`, or `warden-hyperv-service.exe request teardown_network --build-id <id>` |
| `the service did not say within <n> s whether the switch warden-<id> was removed` | `warden clean --driver hyperv`, or `warden-hyperv-service.exe request teardown_network --build-id <id>` |
| `could not look for the switch warden-<id>` | the service's state's fix, then the same two |
| `the VM <name> appeared after the build's removal` | `warden clean --driver hyperv` again |
| `cannot end the build's driver, process <n>`, `could not look at process <n>` | `warden clean` from an elevated shell, or as the user who ran the build |
| `the switch warden-<id>-nat was left by an earlier build and is not this driver's to remove` | from an elevated shell: `Remove-NetNat -Name warden-<id>-nat; Remove-VMSwitch -Name warden-<id>-nat -Force`; then `warden clean --driver hyperv` |

`warden clean --driver hyperv` finds a build by its VMs, or by its work
directory under the temporary directory that `clean` is given, which is that
command's and not the build's. It skips builds that are running. It finishes
every build it can, prints `Removing ...` per object and `Not cleaned: build
<id>: ...` for a build with something left, and then fails naming those
builds. It does not look for switches by name: a switch with no VM and no
work directory left is removed with `warden-hyperv-service.exe request
teardown_network --build-id <id>`. A switch `warden-<id>-nat` of an earlier
build is the one object `clean` reports and does not remove.

`warden clean --cache --driver hyperv` also removes the driver's cache, but
only when no build is running, no image prepare is running, and no VM on the
host uses a disk in it; otherwise it prints `Keeping the cache <dir>:
<reason>` and fails with `the cache <dir> was kept:
<reason>`. The relay's release is not in it but in `warden`'s cache,
`%LOCALAPPDATA%\warden`, which `warden clean --cache` removes. The reasons:

| Reason | What it means |
|---|---|
| `build <id> is running from it` | `warden` names the build as live, or the build's host lock is held |
| `the lock <name> could not be checked: <error>`, `the builds' locks could not be listed: <error>` | a lock that cannot be tried is treated as held |
| `an image prepare is running` | the host's prepare lock is held |
| `VM <name> uses <disk>` | a VM on the host has that disk of the cache, or a disk whose parent it is, attached |
| `the disks this host's VMs use could not be read: <error>` | a host that cannot be read is not an empty host |

The fix for all of them: run `warden clean --driver hyperv --cache` again
when no build and no image prepare is running. `Removing the cache <dir>
(<n> MB)` is the line of a cache that was removed; one that cannot be
deleted is `removing the cache <dir>: <error>`, fix: remove it as the user
who owns it.

## Messages and fixes

Every refusal is a message and a fix; the driver exits 1. The tables above
give those of the service's states and of what can stay. The rest, by where
they come from:

The host, in any command that reads it:

| Message | Fix |
|---|---|
| `could not read this host's Hyper-V state: <reason>` | run `warden doctor --driver hyperv` |
| `PowerShell did not finish <step> within <limit>` | run `warden doctor --driver hyperv`, then try again. Every PowerShell start has a limit: 20 s for the read of the host, 60 s for most others, 120 s for each of `clean`'s |
| `this host has no hypervisor running` | enable Hyper-V and restart; `warden doctor --driver hyperv` |
| `this host has no Hyper-V management service or PowerShell module` | from an elevated shell: `Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V -All`; `warden doctor --driver hyperv` |
| `this account's token does not carry Hyper-V Administrators, which every VM operation of a build needs` (a build), `this account's token does not carry Hyper-V Administrators, which preparing an image needs` (`image prepare`), `this account's token does not carry Hyper-V Administrators` (a row of `doctor`) | from an elevated shell: `Add-LocalGroupMember -Group 'Hyper-V Administrators' -Member <account>`, then sign out and in again |
| `the hyperv driver runs on Windows only` | run it on a Windows host with Hyper-V |
| `could not read this host's addresses: <error>` | run `warden doctor --driver hyperv` |

The relay, the size of its VM, and the executor. `<place>` is the file, the
table and the key that set a value. The refusals of a release that cannot be
read, or whose check fails, are the same for every driver and name their own
fix.

| Message | Fix |
|---|---|
| `<place>: <n> is below the floor of 1, the fewest CPUs a relay VM runs with`, `<place>: <n> is more than the <m> CPUs that this host has` | set `relay_cpus` from 1 to `<m>`, or remove it for the default |
| `<place>: <n> is more than the <m> MiB that this host has` | set it to `<m>` or less, an even number; an odd MiB of the host's is left out of `<m>` |
| `<place>: <n> MiB is below the floor of <m> MiB, which the relay release <version> from <source> states for hyperv-vm/v1` | set it to `<m>` or more, or remove it to use `<m>` |
| `<place>: <n> MiB is not a multiple of 2, which Hyper-V needs of a VM's memory` | set it to `<n-1>` or `<n+1>`; for 1, to `2`. The release is not read yet here: where `<n-1>` is below what it states, the next run says so and names that figure |
| `the relay release <source> states <n> MiB for hyperv-vm/v1, which is not a multiple of 2, which Hyper-V needs of a VM's memory` | set `relay_memory_mb` to `<n+1>` |
| the relay refuses a field of the claim it does not know | set `relay_source` to a newer relay release, or remove it to use this driver's default |
| `<what> <dir> is redirected by Windows app virtualization to <place>, where Hyper-V cannot see it`, `<path> exists only in a Windows app-package copy (<place>), where Hyper-V cannot see it` | for the build's work directory: pass `--tmpdir` a folder outside `AppData`; for the cache: set `[driver.hyperv] cache_dir` to a folder outside `AppData` and prepare again, or use such a terminal |
| `this warden-driver-hyperv.exe was built without the guest executor` | build it with `make build` in this driver's source, which embeds `warden-io` |

The cache and the images:

| Message | Fix |
|---|---|
| `[driver.hyperv] cache_dir = "<value>" is not an absolute path` | set `[driver.hyperv] cache_dir` to an absolute path |
| `cannot find the user's cache directory (<error>)` | set `[driver.hyperv] cache_dir` |
| `the image manifest <file> cannot be read: <error>` (every command that reads the store; a blocking row of `doctor`) | repair or remove the file, then run `warden image prepare --driver hyperv` |
| `the Hyper-V base image has not been prepared for builds yet` | `warden image prepare --driver hyperv` |
| `no Hyper-V build-guest image` | `warden image prepare --driver hyperv --source <eval-image-url-or-path>`, or pass `--image <prepared disk>` |
| `prepared Hyper-V image chain is incomplete: <file> is missing (was it moved or deleted?)`, `prepared Hyper-V image chain: <error>` | `warden image prepare --driver hyperv` |
| `the image "<file>" is neither a .vhd nor a .vhdx; Hyper-V boots no other format`, `the image "<file>" cannot be read: <error>` | pass `--image` a prepared `.vhd` (generation 1) or `.vhdx` (generation 2) this account can read, or none to use the prepared base |
| `the image "<file>" has <element> in its chain, which is not on a local volume`, `the image "<file>" has <element> in its chain, which is in the work directory of hyperv build <id>`, `the chain of the image "<file>" cannot be read: <error>` | pass `--image` a prepared disk whose chain is on a local volume and outside any build's work directory, or none to use the prepared base |
| `the hyperv driver prepares no <os> image` | ask for the os `windows` |
| `[driver.hyperv] windows_image_update = "<value>"` | set it to `auto` or `reuse` |
| `no default download for "<name>"` | `warden image prepare --driver hyperv --source <url-or-path>`, or set `[driver.hyperv] windows_image` |
| `no generalized Hyper-V base image to prepare` | `warden image prepare --driver hyperv --source <eval-image-url-or-path>` |
| `prepare VM <name> did not finish within <time> (last guest state "<state>")`, `prepare VM <name> powered off before finishing (last guest state "<state>")` | run it again with `--keep-vms` and look at `C:\warden\warden-prepare.log` in the prepare VM |
| `warning: the prepare VM <name> is still on the host` (a line; the layer stands) | the next `image prepare` removes it, or from an elevated shell: `Remove-VM -Name <name> -Force` |

The network of a build, beside the service's states and refusals above:

| Message | Fix |
|---|---|
| `the durable network name "<name>" is not one the Hyper-V network service takes (...)` | choose a name that fits; a network made under the old name is removed and made again, as "The network" says |
| `the durable network <name> has no NAT <name>-nat`, `the NAT <name> has no switch of its name`, `the NAT <name> has no IPv4 internal prefix (read "<text>")`, `the host adapter of the NAT <name> must hold exactly one address in its prefix <prefix> (it has: <addresses>)` | run `warden setup --driver hyperv --network <name>` from an elevated shell; for the service's own NAT, once no build is running, from an elevated shell: `Remove-NetNat -Name buildwarden-hyperv-service-nat; Remove-VMSwitch -Name buildwarden-hyperv-service-nat`; then build again |
| `this host already has the NAT <name>, and no durable network is configured, so the service's own NAT cannot be made` | if `warden setup` made it, set `[driver.hyperv] network = "<its name without -nat>"` (or pass `--network`); otherwise remove it from an elevated shell (`Remove-NetNat -Name <name>`) once nothing uses it |
| `the switch buildwarden-hyperv-service-nat exists without its NAT, so the service's own NAT cannot be made` | from an elevated shell: `Remove-VMSwitch -Name buildwarden-hyperv-service-nat` |
| `<the NAT> overlaps the build link <link>` | set `[vm] build_link` in `warden.toml` (or pass `--build-link`) to a /30 outside the NAT's prefix, or put the NAT on another prefix: once nothing uses the NAT `<the NAT>`, remove it from an elevated shell (`Remove-NetNat -Name <the NAT>; Remove-VMSwitch -Name <the NAT>`), then run `warden setup --driver hyperv --network <name> --nat-prefix <prefix> --host-ip <an address in that prefix>` from an elevated shell and set `[driver.hyperv] network = "<name>"` (or pass `--network <name>`). On a host with no NAT yet the fix begins at the `setup` command |
| `the relay VM needs an upstream DNS server it can reach through WinNAT, and the host has <what>`, `the host has no IPv4 default route, so it has no resolvers to give the relay`, `interface <alias>, which holds the host's IPv4 default route, lists no IPv4 DNS server` | give the host an off-host DNS server on that interface, or set `[vm] dns` in `warden.toml` to DNS servers the relay can reach; an entry of `[vm] dns` the relay cannot reach is refused by name: change or remove it |
| `the NAT prefix <prefix> has no free address for this build's relay (...)` | wait for a running build to finish, remove VMs kept with `--keep-vms` or left by a killed `warden` with `warden clean --driver hyperv`, or put the NAT on a larger prefix: once nothing uses the NAT `<the NAT>`, remove it from an elevated shell (`Remove-NetNat -Name <the NAT>; Remove-VMSwitch -Name <the NAT>`), then run `warden setup --driver hyperv --network <name> --nat-prefix <a larger prefix> --host-ip <an address in that prefix>` from an elevated shell and set `[driver.hyperv] network = "<name>"` (or pass `--network <name>`). On a host with no NAT yet the fix begins at the `setup` command |
| `the Hyper-V network service did not answer for the network of build <id>: <error>` | check the service (`Get-Service BuildWardenHyperVService`; Application event log), then build again |
| `the Hyper-V network service's answer for the network of build <id> is not one this driver reads: <error>` (a line came back that is not a response of protocol 3, or is longer than one may be) | install the `warden-hyperv-service.exe` that matches this driver: from an elevated shell, `warden-hyperv-service.exe uninstall`, then `install` with that file |
| `the service answered with the switch <name> and the NAT <name>; this build asked for <name> and <name>`, a refusal with a code that is no answer to what was asked | a defect of the driver: report it at the driver repository's issues |
| a refusal ending `; the switch warden-<id> may remain` | its own fix, then `warden clean --driver hyperv` |
| `the switch warden-<id> was on the host before this build asked for its network; a build uses only a switch made for it, and nothing of it was started` | remove that switch once nothing uses it (`warden-hyperv-service.exe request teardown_network --build-id <id>`), then build again |
| `the build VM warden-build-<id> reads back with the integration services <names> on and the COM ports <names> wired to the host; it was not started` | a defect of the driver: report it at the driver repository's issues |
| `the build's switch warden-<id> is no longer on the host under the Id the service gave`, `... is <type>, not Private`, `... must hold exactly <relay VM> and <build VM>; it holds: <VMs>` (each ends `the build VM was not started`) | no fix is printed: the build fails before its VM starts. Build again; if a VM that is not the build's is named, disconnect it from that switch |

`setup`:

| Message | Fix |
|---|---|
| `setup makes a durable network, and none was named` | pass `--network <name>` |
| `--nat-prefix "<text>" is not an IPv4 CIDR` | pass `--nat-prefix` an IPv4 CIDR, such as `192.168.240.0/20` |
| `--host-ip "<text>" is not an IPv4 address`, `--host-ip <address> is not inside --nat-prefix <prefix>`, `--nat-prefix <prefix> was given without --host-ip` | pass `--host-ip <an address in that prefix>` |
| `--nat-prefix <prefix> overlaps the build link <link>` | pass another `--nat-prefix` with a `--host-ip` inside it, or set `[vm] build_link` in `warden.toml` to a /30 outside it |
| `warden setup --driver hyperv needs an elevated shell` | run it again from a terminal opened with Run as administrator |
| `this host already has the NAT <name>; a host has one NAT in practice` | use it (`--network <its name without -nat>`, when `warden setup` made it), or once nothing uses it remove it from an elevated shell (`Remove-NetNat -Name <name>; Remove-VMSwitch -Name <name>`) and run `setup` again |
| `the NAT <name> has no IPv4 prefix`, `the NAT <name> has no vSwitch`, `<n> switches are named <name>`, `the switch <name> is <type>, not Internal`, `the host vNIC of NAT <name> has no address in its prefix <prefix>`, `... has more than one address in its prefix <prefix>` | once nothing uses it, remove it from an elevated shell (`Remove-NetNat -Name <name>; Remove-VMSwitch -Name <name>`), then run `setup` again |
| `the NAT <name> already exists on <prefix>, not --nat-prefix <prefix>` | pass `--nat-prefix <that prefix>` with a `--host-ip` inside it to adopt it, or remove it as above |
| `the NAT <name> has the host address <read>, not --host-ip <address>` | pass `--host-ip <read>` to adopt it, or remove it as above |

`reap` and `clean`, beside "What can stay":

| Message | Fix |
|---|---|
| `could not list this host's VMs: <error>` | run `warden doctor --driver hyperv`, then `warden clean --driver hyperv` again. Nothing is reported clean on a host that could not be read |
| `could not look in the temporary directory <dir>: <error>` | run `warden clean --driver hyperv` again, as the user who ran the builds |
| `could not look for the VM <name>: <reason>` | `warden clean --driver hyperv` |
| `could not read whether the VM <name> appeared after the build's removal: <reason>` | `warden clean --driver hyperv` again |
| `could not look for the switch warden-<id>-nat, which an earlier build may have left: <reason>` | see whether it is there (`Get-VMSwitch -Name warden-<id>-nat`); if it is, the two commands of "What can stay"; then `warden clean --driver hyperv` |
| `<the service's message>; the switch warden-<id> may remain`, `the service did not answer about the switch warden-<id>: <error>; the switch may remain` | see the Application event log, source `BuildWardenHyperVService` (for the second, also `Get-Service BuildWardenHyperVService`), then `warden clean --driver hyperv`, or `warden-hyperv-service.exe request teardown_network --build-id <id>` |
| `<the service's message>; the switch warden-<id> may remain`, when the service answered that its own limit passed (`timeout`) | run `warden clean --driver hyperv`, or `warden-hyperv-service.exe request teardown_network --build-id <id>`: the service may have been serving other builds; if it repeats with no build running, restart the service from an elevated shell (`Restart-Service BuildWardenHyperVService`) |
| `Not cleaned: build <id>: its host lock could not be checked: <error>` (a line of `clean`) | `warden clean --driver hyperv` again |
| `not cleaned: build <id>, build <id>` (`clean`'s error) | the fix of each build's line, in order. When a later `clean` can find one of the builds, each fix is given without the `warden clean --driver hyperv` steps it ends with, and the whole ends once with `then run warden clean --driver hyperv again` (`run warden clean --driver hyperv again` when that is all of it). A `warden clean` step that other steps follow stays where it is: for a VM that stayed, `run warden clean --driver hyperv; if it stays, from an elevated shell: Remove-VM -Name warden-build-<id> -Force; then run warden clean --driver hyperv again` |
| `removing the build's work directory: <error>` | remove it, as the user who owns it, then `warden clean --driver hyperv` again |
| `the build's driver, process <n>, was ended and is not gone after <time>` | `warden clean --driver hyperv` again |
| `the state file <file> is of build "<id>", not of build <id>`, `the state file <file> names no temporary directory to look in` | remove the file if the build left nothing |

`clean`'s error ends its fixes with `then run warden clean --driver hyperv
again` when a later `clean` can find one of the builds it names. A build
`clean` found by its VMs alone has no work directory: once its VMs are gone
no later `clean` finds it, its line says so (`a later warden clean will not
find this build`, or `nothing else of this build remains, and a later warden
clean will not find it`), and its fix ends at its own commands.

## Images

`warden image prepare --driver hyperv` downloads the Windows base the first
time (Microsoft's Windows Server 2025 Evaluation image, unless `--source` or
`windows_image` names another), then boots it once with no network to
prepare the layer builds boot from. Each prepared layer runs on the guest's
evaluation grace period: a build is refused with less than `image_min_grace`
left, and a build starts a refresh in the background when the layer is older
than `image_refresh_after`, with its log in `<cache>\prepare.log`.

A prepare holds the host's prepare lock from before it downloads or checks
the base until its layer is recorded. When another prepare holds that lock,
the command downloads nothing, prepares nothing and says so. A download that
fails leaves no partial file in the cache, and a downloaded base that cannot
be recorded in the cache's manifest is removed.

The cache is `%LOCALAPPDATA%\buildwarden\hyperv` unless `[driver.hyperv]
cache_dir` names an absolute path. Hyper-V cannot open files a packaged app's
terminal redirects under `AppData`: set `cache_dir` to a folder outside
`AppData` and prepare again, or run from a terminal that is not started by a
packaged app.

## Coming from the driver inside `warden`

`warden` up to v0.7.0-dev.10 has an older Hyper-V driver compiled into it. Once
`warden-driver-hyperv.exe` is installed, every command with `--driver hyperv` goes
to that file, and a later `warden` has no other. On a host that used the older one:

- This driver has its own store. Images prepared before are not seen: run
  `warden image prepare --driver hyperv` once. Two stores take twice the disk
  space and have two grace clocks; their prepares exclude each other.
- To use the earlier store's base without a second download, register it in
  place: `warden image prepare --driver hyperv --source <path of that base>`.
  The file stays where it is, and is gone with the earlier store; a build then
  names the missing file and the fix, `warden image prepare --driver hyperv`.
- `warden clean --cache --driver hyperv` removes this driver's cache, and then
  `warden`'s own, which holds the earlier store.
- This driver runs the relay release that `relay_source` names, or its own
  default ("The relay"). It reads no relay boot disk.
- `setup` makes no slot switches; ones already there are left as they are
  and named as not used.
- The variables `WARDEN_HYPERV_CACHE_DIR`, `WARDEN_RELAY_BOOT_VHDX`,
  `WARDEN_HYPERV_BUILD_IMAGE`, `WARDEN_HYPERV_BUILD_GEN` and
  `WARDEN_HYPERV_BUILD_COM_PIPE` are not read by this driver.
- The service `WardenHyperV` is not used by this driver; `doctor` shows one
  row when it is registered. [Remove it](service.md#beside-the-old-service)
  once nothing runs the older driver.
- While builds still run through both, run `warden setup` once and configure the
  durable network. A running build of either keeps the other's `clean --cache` from
  removing a cache: both hold host locks of the same names.
