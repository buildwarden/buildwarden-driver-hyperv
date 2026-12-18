#!/bin/sh
# Rewrites inputs.lock, the list of what make-disk.sh downloads: one line per
# input, "<file name> <SHA-256> <URL>". The Alpine release and its minirootfs
# are named here; each package's version is the one the branch's APKINDEX
# names now, because Alpine's main/ keeps only a package's newest build.
#
#   tools/relay-disk/lock-inputs.sh           # download the nine inputs, rewrite inputs.lock
#   tools/relay-disk/lock-inputs.sh --check   # exit 1 if the index names a newer build; changes nothing
#
# A new inputs.lock is a change like any other: review it and commit it.
# Needs curl, tar and sha256sum.
set -eu

alpine=3.21
rootfs=3.21.7
packages="linux-virt iptables iptables-legacy libxtables libip4tc libip6tc libmnl libnftnl"
main="https://dl-cdn.alpinelinux.org/alpine/v$alpine/main/x86_64"
releases="https://dl-cdn.alpinelinux.org/alpine/v$alpine/releases/x86_64"

mode="${1:-lock}"
here="$(cd "$(dirname "$0")" && pwd)"
lock="$here/inputs.lock"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fetch() { # url, file
	if ! curl -fsSL -o "$2" "$1" 2>"$work/curl.err"; then
		echo "tools/relay-disk: $1 could not be fetched: $(cat "$work/curl.err")" >&2
		echo "  fix: check the network, then run again" >&2
		exit 1
	fi
}

fetch "$main/APKINDEX.tar.gz" "$work/APKINDEX.tar.gz"
tar -xzf "$work/APKINDEX.tar.gz" -C "$work" APKINDEX
# P: names a package and the V: after it its version.
version() {
	awk -v want="$1" '/^P:/ { p = substr($0, 3) }
		/^V:/ { if (p == want) { print substr($0, 3); exit } }' "$work/APKINDEX"
}

urls="$work/urls"
echo "alpine-minirootfs.tar.gz $releases/alpine-minirootfs-$rootfs-x86_64.tar.gz" >"$urls"
for p in $packages; do
	v="$(version "$p")"
	if [ -z "$v" ]; then
		echo "tools/relay-disk: $p is not in the Alpine $alpine APKINDEX" >&2
		exit 1
	fi
	echo "$p.apk $main/$p-$v.apk" >>"$urls"
done

if [ "$mode" = --check ]; then
	stale=0
	while read -r name url; do
		have="$(awk -v n="$name" '$1 == n { print $3 }' "$lock" 2>/dev/null || true)"
		if [ "$have" != "$url" ]; then
			echo "tools/relay-disk: $name: inputs.lock has ${have:-no line}, the index names $url"
			stale=1
		fi
	done <"$urls"
	if [ "$stale" = 1 ]; then
		echo "  fix: tools/relay-disk/lock-inputs.sh, review the change to inputs.lock, commit it"
		exit 1
	fi
	echo "inputs.lock names the newest build of each input"
	exit 0
fi

new="$work/inputs.lock"
: >"$new"
while read -r name url; do
	fetch "$url" "$work/$name"
	sum="$(sha256sum "$work/$name" | cut -d' ' -f1)"
	echo "$name $sum $url" >>"$new"
done <"$urls"
cp "$new" "$lock"
echo "wrote $lock; review the change and commit it"
