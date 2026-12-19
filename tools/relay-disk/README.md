# The relay boot disk

The Hyper-V driver boots each build's relay VM from one read-only disk,
`hyperv-relay-boot.vhdx`, found beside the driver binary. This directory is
its recipe: this repository controls what goes into the disk and how it is
put together.

```
make relay-disk         # dist/hyperv-relay-boot.vhdx and its two stamps
make relay-disk-check   # exit 1 if the disk in dist/ is not current
```

Both run `make-disk.sh`, on Linux or in Git Bash on Windows.

| File | What it does | From core, at `v0.7.0-dev.7` |
|---|---|---|
| `make-disk.sh` | the entry: fetches the inputs by the lock, runs `make relay` and the two build scripts, installs the disk and its stamps in `dist/` | `tools/relay-vm/hyperv/refresh-cache.sh` |
| `build-uki.sh` | Alpine minirootfs, iptables, kernel modules, `init` and the relay program into one Unified Kernel Image | `tools/relay-vm/hyperv/build.sh` |
| `build-vhdx.sh` | the UKI into a FAT32 EFI partition, a GPT image, a fixed VHDX | `tools/relay-vm/hyperv/build-boot-vhdx.sh` |
| `init` | the relay VM's init | `tools/relay-vm/init`, copied unchanged; from here on it is this repository's to change |
| `inputs.lock` | the nine downloaded inputs: file name, SHA-256, URL | new |
| `lock-inputs.sh` | rewrites `inputs.lock` from Alpine's index; `--check` reports a newer build | new |
| `recipe_test.go`, `recipe_test.sh` | the text tests of the init and the scripts; the recipe's tests with no network and no build | `driver/relayvm/init_test.go`; new |

## What a build needs

- Go, `make`, `curl` and `sha256sum`, where `make-disk.sh` runs.
- Where the two build scripts run: `tar`, `gzip`, `objcopy`, the
  systemd-boot EFI stub, `mformat`, `mmd`, `mcopy`, `mdir`, `sgdisk` and
  `qemu-img`. On Ubuntu: `apt-get install binutils systemd-boot-efi mtools
  gdisk qemu-utils`.
- On Windows the two build scripts run in a WSL distribution with those
  packages, named by `WARDEN_WSL_DISTRO` (default `Ubuntu`). The variable is
  the script's; the driver reads no environment variable.

`make-disk.sh --tools` exits 1 naming each tool that is missing and changes
nothing. No step needs elevation or the Hyper-V role.

## The inputs

`inputs.lock` names every file the recipe downloads, with its digest: the
Alpine minirootfs, the `linux-virt` kernel package, and `iptables` with its
libraries. `make-disk.sh` downloads each into `.cache/` (untracked), compares
the digest, and builds nothing unless all nine match. A file already there
with the right digest is not fetched again.

Alpine keeps only a package's newest build, so a locked URL can stop
resolving. The recipe then stops and says so; it does not look for another
build. `lock-inputs.sh` rewrites the lock from the branch's current index;
the new lock is reviewed and committed like any other change. The lock is
the recipe's list of inputs. It is not checked at run time, and an operator
who builds from other inputs edits it.

The relay program in the disk is `cmd/relay` of `buildwarden/buildwarden` at
the version `go.mod` pins, built by `make relay` into `.cache/warden-relay`.
`build-uki.sh` stops when it is not there: a disk is never built without a
relay.

A kernel module the package does not carry is skipped with a line (it may be
built in to the kernel).

## The stamps

| File | Holds | Read by |
|---|---|---|
| `hyperv-relay-boot.link-channel` | `WARDEN_LINK_CHANNEL=2`: the boot interface the disk implements | the driver, before every build; it refuses a disk with no stamp or another number |
| `hyperv-relay-boot.source` | `core=<core version> recipe=<SHA-256 over build-uki.sh, build-vhdx.sh, init and inputs.lock>` | `make-disk.sh`, to tell a current disk from a stale one |

An edit to any of the four files, a comment included, makes every existing
disk stale. The install sets both stamps aside, moves the new disk into
place and writes the stamps last, so a run that stops midway leaves a disk
with no stamp, which the driver refuses and the recipe rebuilds. When a build
has the disk open, the move fails: the old stamps are put back, so `dist/` is
left as it was, and the recipe exits 1 with `a build is using <disk>; run
again when no build is running`.

The link-channel stamp states the boot interface, not who built the disk: a
disk built another way that implements channel 2, placed beside the driver
under this name with its stamp, is accepted.

## The boot interface

A Hyper-V generation 2 VM boots the disk over UEFI and loads
`\EFI\BOOT\BOOTX64.EFI`, the UKI. The kernel command line is fixed in the
UKI and carries no per-build value.

The init brings the relay VM's two interfaces up, installs the iptables
rules that hold the build VM behind the relay, and starts `/sbin/relay -mode
vm` unconfigured, waiting for one claim on port 8301. On the upstream
interface the rules accept established traffic and new TCP connections to
port 8301, and drop every other inbound flow; the relay binds DNS, HTTP,
HTTPS and its control plane at its build-link address alone. Its pre-claim
values come from the **relay seed**: a small ISO 9660 image with volume label
`WARDENRELAY`, attached to the relay VM as a DVD before it starts, holding
one file, `warden-relay.conf`, one `warden.<key>=<value>` per line:

```
warden.seed=1
warden.net=static
warden.nat_ip=192.168.240.7
warden.nat_prefix=20
warden.nat_gw=192.168.240.1
warden.claim_token=<64 lowercase hex digits>
```

| Key | Value | Checked |
|---|---|---|
| `warden.seed` | the seed's format version | `1` |
| `warden.net` | `dhcp` (default) or `static`: how the upstream interface is addressed | one of the two |
| `warden.nat_ip` | the relay's static upstream address, where it accepts the claim | a dotted quad |
| `warden.nat_prefix` | its prefix length | 1 to 30 |
| `warden.nat_gw` | its default gateway | a dotted quad |
| `warden.claim_token` | the claim token, passed to the relay and never printed | 64 lowercase hex digits |

The init reads only these keys and never evaluates the words. It waits up
to 10 s for the CD, mounts it read-only, copies the file and unmounts it. No
CD, no `warden-relay.conf`, no `warden.seed=1` or a malformed value stops
the init with a line on the console and COM1: no relay starts, and the claim
times out with that line as the evidence. On Hyper-V the seed is the only
source: a `warden.*` word on the kernel command line stops the init, naming
the key. The driver writes a fresh seed for each build, with the relay's
address on the NAT and a fresh token; Hyper-V's NAT gives no DHCP lease, so
a seed names a static upstream.

Everything else the relay needs, among it the build link, the collector and
its upstream DNS servers (`upstream_dns`), arrives in the claim. The init
writes no `/etc/resolv.conf` on a static upstream, so the claim must carry
`upstream_dns`.

The init also carries the command-line path other hypervisors use; this
repository builds and tests only the Hyper-V path.
