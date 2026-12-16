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
| `hyperv-relay-boot.vhdx` and `hyperv-relay-boot.link-channel` | beside `warden-driver-hyperv.exe`, and nowhere else | `tools/relay-disk/make-disk.sh`, in Git Bash with WSL, or on Linux |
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

A network name is 1 to 32 lowercase letters, digits and inner hyphens, and
is neither `warden-<8 characters>` nor `buildwarden-hyperv-service`. A name
outside that is refused by `build`, `doctor` and `setup` alike. A network made
under such a name is not renamed: once nothing uses it, remove it from an
elevated shell (`Remove-NetNat -Name "<name>-nat"; Remove-VMSwitch -Name
"<name>-nat"`), run `setup` with the new name, and set the key.

`setup` makes or adopts exactly three things: the Internal switch
`<name>-nat`, the host's address on it, and the NAT. It reads first and
refuses before any change: no name; a name outside the rule; a `--host-ip`
outside `--nat-prefix`; a `--nat-prefix` that overlaps the build link; a
shell that is not elevated; a NAT `<name>-nat` on another prefix or with
another host address; any other NAT on the host. It removes nothing.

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
the cache and the prepared image; the account's token; the service; and
then, in one read, the host (the hypervisor, the NAT the build would use,
the resolvers). The first check that fails refuses the build before anything
exists. Then it saves the build's state file, makes the work directory, asks
the service for the network, starts the relay VM (`warden-relay-<id>`), and,
once `warden` has claimed the relay, the build VM (`warden-build-<id>`), on a
segment that holds exactly those two VMs.

At the end it removes both VMs, asks the service to remove the switch, and
removes the work directory, in that order, and reads each result. Anything
that stayed fails the build with a message naming each object and its fix,
and the work directory is then kept, so that `warden clean --driver hyperv`
finds the build again.

The teardown fits in 50 seconds. `teardown_timeout` below 60 seconds can end
it in a kill, and the reap that follows has the same 50 seconds.

`--keep-vms` leaves the VMs, their disks, the work directory and the switch
`warden-<id>`, and lists them; `warden clean --driver hyperv` removes them.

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
host uses a disk in it; otherwise it says why it kept it. The relay disk is
not in the cache.

## Images

`warden image prepare --driver hyperv` downloads the Windows base the first
time (Microsoft's Windows Server 2025 Evaluation image, unless `--source` or
`windows_image` names another), then boots it once with no network to
prepare the layer builds boot from. Each prepared layer runs on the guest's
evaluation grace period: a build is refused with less than `image_min_grace`
left, and a build starts a refresh in the background when the layer is older
than `image_refresh_after`, with its log in `<cache>\prepare.log`.

When another prepare holds the host's lock, the command prepares nothing and
says so.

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
