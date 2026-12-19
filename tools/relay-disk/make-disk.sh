#!/bin/sh
# Builds the relay boot disk the Hyper-V driver boots its relay VM from, and
# puts it in dist/ beside the driver with its two stamps:
#
#   dist/hyperv-relay-boot.vhdx
#   dist/hyperv-relay-boot.link-channel   what the driver requires of the disk
#   dist/hyperv-relay-boot.source         what the disk was built from
#
#   tools/relay-disk/make-disk.sh           # build if not current
#   tools/relay-disk/make-disk.sh --check   # exit 1 if not current; changes nothing
#   tools/relay-disk/make-disk.sh --force   # build regardless
#   tools/relay-disk/make-disk.sh --tools   # exit 1 naming each missing tool; changes nothing
#
# Runs on Linux, and in Git Bash on Windows. There the downloads and
# `make relay` run on the host, and build-uki.sh and build-vhdx.sh run in the
# WSL distribution WARDEN_WSL_DISTRO names (default Ubuntu). No step needs
# elevation or the Hyper-V role.
#
# The source stamp is "core=<the pinned core version> recipe=<SHA-256 over
# build-uki.sh, build-vhdx.sh, init and inputs.lock>": an edit to any of the
# four makes every existing disk stale. This script is not an input.
set -eu

mode="${1:-build}"
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
cache="$here/.cache"
dist="$repo/dist"
disk="$dist/hyperv-relay-boot.vhdx"
stampf="$dist/hyperv-relay-boot.source"
linkf="$dist/hyperv-relay-boot.link-channel"
channel="WARDEN_LINK_CHANNEL=2"
distro="${WARDEN_WSL_DISTRO:-Ubuntu}"
core=github.com/buildwarden/buildwarden
stub=/usr/lib/systemd/boot/efi/linuxx64.efi.stub
buildtools="tar gzip objcopy mformat mmd mcopy mdir sgdisk qemu-img"

case "$mode" in
build | --check | --force | --tools) ;;
*)
	echo "usage: tools/relay-disk/make-disk.sh [--check | --force | --tools]" >&2
	exit 2
	;;
esac

case "$(uname -s)" in
MINGW* | MSYS*) windows=1 ;;
*) windows=0 ;;
esac

# missing_tools prints one line per tool the recipe needs and does not find.
missing_tools() {
	for t in go make curl sha256sum; do
		command -v "$t" >/dev/null 2>&1 || echo "$t"
	done
	check="for t in $buildtools; do command -v \$t >/dev/null 2>&1 || echo \$t; done;
		[ -f $stub ] || echo $stub"
	if [ "$windows" = 1 ]; then
		if ! command -v wsl.exe >/dev/null 2>&1; then
			echo "wsl.exe"
		elif out="$(wsl.exe -d "$distro" sh -c "$check")"; then
			[ -z "$out" ] || echo "$out" | tr -d '\r'
		else
			echo "the WSL distribution $distro"
		fi
	else
		sh -c "$check"
	fi
}

if [ "$mode" = --tools ]; then
	missing="$(missing_tools)"
	[ -z "$missing" ] && exit 0
	echo "$missing" | while read -r t; do
		echo "tools/relay-disk: missing tool: $t" >&2
	done
	echo "  fix: install them where the recipe runs (Ubuntu, and WSL on Windows:" \
		"apt-get install binutils systemd-boot-efi mtools gdisk qemu-utils)" >&2
	exit 1
fi

# The pin, as go.mod's one require line for core states it (module-check.sh
# holds that there is one, and no replace).
version="$(awk -v core="$core" '$1 == core { print $2 } $1 == "require" && $2 == core { print $3 }' \
	"$repo/go.mod")"
if [ -z "$version" ]; then
	echo "tools/relay-disk: go.mod names no version of $core" >&2
	exit 1
fi
recipe="$(cat "$here/build-uki.sh" "$here/build-vhdx.sh" "$here/init" "$here/inputs.lock" |
	sha256sum | cut -d' ' -f1)"
stamp="core=$version recipe=$recipe"
have="$(cat "$stampf" 2>/dev/null || true)"
link="$(cat "$linkf" 2>/dev/null || true)"

if [ "$mode" != --force ] && [ -f "$disk" ] && [ "$have" = "$stamp" ] &&
	[ "$link" = "$channel" ]; then
	echo "relay boot disk is current ($stamp)"
	exit 0
fi
if [ "$mode" = --check ]; then
	if [ ! -f "$disk" ]; then
		echo "the relay boot disk $disk is not built"
	else
		echo "the relay boot disk $disk is stale: built from '${have:-unknown}', this" \
			"source is '$stamp', link-channel stamp '${link:-missing}' (want $channel)"
	fi
	echo "  fix: make relay-disk"
	exit 1
fi

# The inputs, by the lock: a file already there with the right digest is not
# fetched again, and nothing is built unless all nine match.
mkdir -p "$cache"
while read -r name want url; do
	f="$cache/$name"
	if [ -f "$f" ] && [ "$(sha256sum "$f" | cut -d' ' -f1)" = "$want" ]; then
		continue
	fi
	code="$(curl -sSL -o "$f.part" -w '%{http_code}' "$url" 2>"$cache/curl.err")" || code=failed
	case "$code" in
	200) ;;
	404)
		rm -f "$f.part"
		echo "tools/relay-disk: $name: $url answers 404 (Alpine keeps only a package's" \
			"newest build)" >&2
		echo "  fix: tools/relay-disk/lock-inputs.sh, review the change to inputs.lock," \
			"commit it" >&2
		exit 1
		;;
	*)
		rm -f "$f.part"
		err="$(cat "$cache/curl.err")"
		echo "tools/relay-disk: $url could not be fetched: ${err:-HTTP $code}" >&2
		echo "  fix: check the network, then run again" >&2
		exit 1
		;;
	esac
	got="$(sha256sum "$f.part" | cut -d' ' -f1)"
	if [ "$got" != "$want" ]; then
		rm -f "$f.part"
		echo "tools/relay-disk: $name has SHA-256 $got, inputs.lock says $want" >&2
		echo "  fix: check the mirror; if the input is meant to change," \
			"tools/relay-disk/lock-inputs.sh" >&2
		exit 1
	fi
	mv -f "$f.part" "$f"
done <"$here/inputs.lock"

echo "building the relay boot disk ($stamp)"
(cd "$repo" && make relay)
if [ "$windows" = 1 ]; then
	wslhere="$(wsl.exe -d "$distro" wslpath -a "$(cygpath -m "$here")" | tr -d '\r')"
	wsl.exe -d "$distro" sh -c "cd '$wslhere' && sh build-uki.sh && sh build-vhdx.sh"
else
	sh "$here/build-uki.sh"
	sh "$here/build-vhdx.sh"
fi

# Install: the old stamps are set aside, the new disk is moved into place and
# the stamps are written last, so a run that stops midway leaves a disk with
# no stamp, which the driver refuses and this script rebuilds. A refused move
# puts the old stamps back: dist/ is left as it was.
mkdir -p "$dist"
cp -f "$here/output/warden-relay-boot.vhdx" "$disk.new"
for f in "$linkf" "$stampf"; do
	if [ -f "$f" ]; then mv -f "$f" "$f.old"; else rm -f "$f.old"; fi
done
if ! mv -f "$disk.new" "$disk" 2>/dev/null; then
	rm -f "$disk.new"
	for f in "$linkf" "$stampf"; do
		if [ -f "$f.old" ]; then mv -f "$f.old" "$f"; fi
	done
	echo "a build is using $disk; run again when no build is running" >&2
	exit 1
fi
rm -f "$linkf.old" "$stampf.old"
echo "$channel" >"$linkf"
echo "$stamp" >"$stampf"
echo "installed dist/hyperv-relay-boot.vhdx ($stamp)"
