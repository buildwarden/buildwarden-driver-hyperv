# The Hyper-V driver

`warden-driver-hyperv.exe` is the BuildWarden driver for Hyper-V: it runs a
build in a Windows guest on a Windows host, behind a relay VM that is the
build VM's only network peer. It speaks the driver contract, version 1
(`specs/driver-contract/v1.md` in `buildwarden/buildwarden`), and `warden`
calls it when it finds the file on `PATH` or beside itself:

```
warden build --driver hyperv ...
warden doctor --driver hyperv
```

The driver reads no environment variable. Everything it is told comes from
`warden`'s request: flags, and keys of `warden.toml`.

## What a host needs

| What | Where | How it gets there |
|---|---|---|
| `warden-driver-hyperv.exe` | on `PATH` or beside `warden.exe` | `make build` in this repository writes it to `dist\`, with the guest executor inside |
| `hyperv-relay-boot.vhdx` and `hyperv-relay-boot.link-channel` | beside `warden-driver-hyperv.exe`, and nowhere else | `make relay-disk` (`tools/relay-disk/make-disk.sh`), in Git Bash with WSL, or on Linux; it writes them to `dist\` |
| `hyperv-relay-boot.source` | beside the disk; the driver never reads it | the same recipe writes it, to tell a current disk from a stale one |
| The Hyper-V network service | installed once, from an elevated shell: `warden-hyperv-service.exe install` | `make build` writes it to `dist\`; see [`service.md`](service.md) |
| A prepared Windows base image | the driver's cache | `warden image prepare --driver hyperv`, once before the first build |
| The account | a member of Hyper-V Administrators | add it, then sign out and in again |

The driver, the relay disk and the service are built from one commit of this
repository. A driver built with plain `go build` has no guest executor: it
answers `describe`, `doctor`, `setup`, `reap`, `clean` and the image
commands, and refuses a build with `this warden-driver-hyperv.exe was built
without the guest executor`; build it with `make build`.

`warden doctor --driver hyperv` shows every check of a build as one row each
and ends `Not ready: <first reason>` when one blocks. It changes nothing on
the host.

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

`warden hyperv service ...` is `warden`'s own command and is not this
driver's: the network service is managed only by `warden-hyperv-service.exe`.

## Flags and keys

| Flag | Key in `warden.toml` | Commands | Meaning |
|---|---|---|---|
| `--network` | `[driver.hyperv] network` | build, doctor, setup | the durable network whose NAT builds use; no default |
| | `[driver.hyperv] cache_dir` | build, doctor, image commands, clean | the driver's cache, an absolute path; default `%LOCALAPPDATA%\buildwarden\hyperv` |
| | `[driver.hyperv] windows_image` | image prepare | the Windows base, a URL or a local path, when no `--source` is given |
| | `[driver.hyperv] windows_image_update` | image prepare | `auto` (pick up new media at that URL) or `reuse` |
| | `[driver] image_refresh_after` | build | age at which a prepared image is refreshed in the background (default 7 days) |
| | `[driver] image_min_grace` | build | least evaluation grace a build needs (default 24 hours) |
| `--nat-prefix`, `--host-ip` | | setup | the durable NAT's prefix and the host's address in it (default `192.168.240.0/20`, `192.168.240.1`) |
| `--sha256`, `--force`, `--name`, `--keep-vms` | | image prepare | pin and verify the download; fetch again; the registry name; keep the prepare VM |

The keys that had a name under `[vm]` (`network`, `windows_image`,
`windows_image_update`, `image_refresh_after`, `image_min_grace`) are still
read under it until 1.0. `setup` has no `--slots`: this driver makes and uses
no slot switch.

`--image <file>` boots a prepared disk as it is: `.vhd` is generation 1 and
`.vhdx` generation 2. A `.vhdx` cannot be made to boot generation 1.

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

When the service refuses a build's network, the message is `the Hyper-V
network service refused the network of build <id> (<code>): <its message>`
with the fix for that code: the service's own for `nat_unusable`,
`ambiguous_name` and `switch_wrong_type`; `warden clean --driver hyperv` for
`too_many_networks`; build again for `timeout`; the Application event log
for `host_failed` and `internal`.

## A build

The driver checks, in order: the settings; the relay disk, the executor,
the cache and the prepared image; the account's token; the chain of an
`--image`; the service; and then, in one read, the host (the hypervisor, the
NAT the build would use, the resolvers). The first check that fails refuses
the build before anything exists. Then it saves the build's state file, makes
the work directory, asks the service for the network (refusing a switch the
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
the Hyper-V Administrators membership every build needs. Network slots and
an in-process network are the Hyper-V driver linked into `warden`, not this
driver: it has neither.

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
  `--keep-vms`. The relay VM keeps its COM1: it is the relay's console, and
  its init reads nothing from it.
- **No integration service.** Every integration service Hyper-V lists for
  the build VM (Guest Service Interface, Heartbeat, Key-Value Pair Exchange,
  Shutdown, Time Synchronization, VSS, and any other) is disabled at its
  creation and read back before it starts; one that is on is a defect and
  the VM is not started. The guest keeps the clock its firmware took at
  boot. The prepare VM, which runs outside any build, keeps its services.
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
  ones running. The relay disk's init accepts on that adapter only
  established traffic and new TCP 8301, and the claim listener closes once
  answered, so a claimed relay answers nothing another relay dials; in the
  window before another build's claim, that relay's claim listener answers
  and asks for its token. This rests on every VM on the NAT being a relay
  whose init drops new upstream flows: a VM that is not one, or a relay from
  an older disk (the linked driver's, sharing the NAT), can answer a build
  through its relay with nothing checked or refused.
- **Hyper-V sockets** are a channel the hypervisor gives every VM, as the
  virtual Mac's platform devices are vz's; no VM setting removes them. A VM
  reaches a host service on them only when the host registers it under
  `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Virtualization\GuestCommunicationServices`
  and a host process listens on it. A host whose software does both (Docker
  Desktop's Hyper-V backend, for one) can answer a build there, with nothing
  checked or refused.

The relay's limit: through its relay a build reaches the host's vNIC on the
NAT, the LAN and 169.254.169.254, each recorded in its ledger, since a
vm-mode relay refuses only its own build link. That is the relay's, not this
driver's. Hyper-V's management (VMConnect, the synthetic keyboard, connecting
an adapter) is the control of the build's own user over its VMs, as a process
of the same user is on qemu; it is no path that answers a build.

It is validated natively on `windows-hyperv` with `make build-link`, in both
configurations; each run's evidence names the host's Windows build and the
guest's image. On the link every address must answer the build exactly as
one that exists nowhere (192.0.2.1) does, with one exception: a Windows
guest holds 169.254.0.0/16 on-link and looks for such an address by ARP on
the build's switch, not through the relay, so there nothing answering on any
protocol also passes, and its line says so.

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
<reason>` and fails with `the cache <dir> was kept: <reason>`. The relay
disk is not in the cache. The reasons:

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

The files beside the driver, and the executor. `<dir>` is the driver's
directory and `<v>` its version; the fix of the first four is one text:
build the disk from this driver's source at `<v>`
(`tools/relay-disk/make-disk.sh`, in Git Bash, needs WSL), then put
`hyperv-relay-boot.vhdx` and `hyperv-relay-boot.link-channel` in `<dir>`.

| Message | Fix |
|---|---|
| `the relay boot disk hyperv-relay-boot.vhdx is not beside the driver (looked in <dir>)` | build it and put it there, as above |
| `the relay boot disk <path> has no link-channel stamp (<stamp path>)` | the same: the stamp is written with the disk |
| `the relay boot disk <path> holds link channel <n>; this driver needs 2` | the same: the disk is of another driver version |
| `the relay boot disk <path>: <error>` (a stamp that cannot be read) | the same |
| `<what> <dir> is redirected by Windows app virtualization to <place>, where Hyper-V cannot see it`, `<path> exists only in a Windows app-package copy (<place>), where Hyper-V cannot see it` | for the relay disk: move the driver and its relay boot disk to a folder outside `AppData`, or run from a terminal that is not started by a packaged app; for the cache: set `[driver.hyperv] cache_dir` to a folder outside `AppData` and prepare again, or use such a terminal |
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
packaged app; for the relay disk, move the driver and its disk to a folder
outside `AppData`.

## Beside a warden that has its own Hyper-V driver

A `warden` that carries a Hyper-V driver of its own prefers a driver file on
`PATH` or beside it. Once `warden-driver-hyperv.exe` is there, every command
with `--driver hyperv` goes to it. On such a host:

- This driver has its own store. Images prepared before are not seen: run
  `warden image prepare --driver hyperv` once. Two stores take twice the disk
  space and have two grace clocks; their prepares exclude each other.
- To use the earlier store's base without a second download, register it in
  place: `warden image prepare --driver hyperv --source <path of that base>`.
  The file stays the earlier store's, which may delete it; a build then
  names the missing file and the fix, `warden image prepare --driver hyperv`.
- This driver reads only the relay disk beside itself.
- `setup` makes no slot switches; ones already there are left as they are
  and named as not used.
- `warden clean --cache --driver hyperv` removes this driver's cache, and
  `warden` then removes its own.
- The variables `WARDEN_HYPERV_CACHE_DIR`, `WARDEN_RELAY_BOOT_VHDX`,
  `WARDEN_HYPERV_BUILD_IMAGE`, `WARDEN_HYPERV_BUILD_GEN` and
  `WARDEN_HYPERV_BUILD_COM_PIPE` are not read by this driver.
- The service `WardenHyperV` is not used by this driver; `doctor` shows one
  row when it is registered. Both services can stay installed. On a host that
  runs builds through both, run `warden setup` once and configure the durable
  network.
- A running build of either keeps the other's `clean --cache` from removing
  a cache: both hold host locks of the same names.
