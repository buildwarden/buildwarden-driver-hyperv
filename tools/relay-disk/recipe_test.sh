#!/bin/sh
# Tests make-disk.sh, lock-inputs.sh and build-uki.sh's refusal with no
# network and no build tools: in a copy of the recipe under a temporary
# directory, with a stub curl first on PATH, small fixture inputs, and (for
# the cases that reach a build) stub build scripts. Linux only.
#
#   sh tools/relay-disk/recipe_test.sh
#
# Not tested: the install stopping between two of its moves. What it leaves,
# a disk with no stamp, is the "rebuilt" case here. A move refused because a
# build has the disk open is tested with a stub mv. The real mirror and the
# real build are CI's relay-disk job.
set -eu

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fails=0

fail() {
	echo "FAIL: $*" >&2
	fails=$((fails + 1))
}
# expect <exit code> <text the output must hold> <command...>
expect() {
	want="$1" text="$2"
	shift 2
	code=0
	out="$("$@" 2>&1)" || code=$?
	[ "$code" = "$want" ] || fail "$* exited $code, want $want: $out"
	case "$out" in
	*"$text"*) ;;
	*) fail "$* did not print '$text': $out" ;;
	esac
}

# The stub curl: serves $FIX/serve/<the URL's last element>, answers 404 for
# a URL listed in $FIX/404, and otherwise fails as curl does with no network.
mkdir -p "$work/bin" "$work/fix/serve"
cat >"$work/bin/curl" <<'EOF'
#!/bin/sh
out="" fmt="" url=""
while [ $# -gt 0 ]; do
	case "$1" in
	-o) out="$2"; shift ;;
	-w) fmt="$2"; shift ;;
	-*) ;;
	*) url="$1" ;;
	esac
	shift
done
if grep -qxF "$url" "$FIX/404" 2>/dev/null; then
	: >"$out"
	if [ -n "$fmt" ]; then printf 404; exit 0; fi
	echo "curl: (22) The requested URL returned error: 404" >&2
	exit 22
fi
if [ -f "$FIX/serve/${url##*/}" ]; then
	cp "$FIX/serve/${url##*/}" "$out"
	[ -z "$fmt" ] || printf 200
	exit 0
fi
echo "curl: (6) Could not resolve host" >&2
[ -z "$fmt" ] || printf 000
exit 6
EOF
chmod +x "$work/bin/curl"
export FIX="$work/fix"
export PATH="$work/bin:$PATH"

# A copy of the recipe in a repository of its own, with stub build scripts
# and a Makefile whose relay target writes a file.
new_repo() {
	r="$work/$1"
	mkdir -p "$r/tools/relay-disk"
	cp "$repo/go.mod" "$r/"
	cp "$here/make-disk.sh" "$here/lock-inputs.sh" "$here/build-uki.sh" "$here/init" \
		"$r/tools/relay-disk/"
	printf 'relay:\n\tmkdir -p tools/relay-disk/.cache\n\techo relay >tools/relay-disk/.cache/warden-relay\n' \
		>"$r/Makefile"
	printf '#!/bin/sh\nexit 0\n' >"$r/tools/relay-disk/build-uki.sh.stub"
	cat >"$r/tools/relay-disk/build-vhdx.sh" <<'EOF'
#!/bin/sh
mkdir -p "$(dirname "$0")/output"
echo disk >"$(dirname "$0")/output/warden-relay-boot.vhdx"
EOF
	echo "$r"
}

main=https://dl-cdn.alpinelinux.org/alpine/v3.21/main/x86_64
releases=https://dl-cdn.alpinelinux.org/alpine/v3.21/releases/x86_64
packages="linux-virt iptables iptables-legacy libxtables libip4tc libip6tc libmnl libnftnl"

# Fixture inputs and the index that names them, at version $1.
serve() {
	rm -rf "$FIX/serve" "$FIX/404"
	mkdir -p "$FIX/serve" "$work/index"
	echo rootfs >"$FIX/serve/alpine-minirootfs-3.21.7-x86_64.tar.gz"
	: >"$work/index/APKINDEX"
	for p in $packages; do
		echo "$p $1" >"$FIX/serve/$p-$1.apk"
		printf 'P:%s\nV:%s\n\n' "$p" "$1" >>"$work/index/APKINDEX"
	done
	tar -czf "$FIX/serve/APKINDEX.tar.gz" -C "$work/index" APKINDEX
}
sum() { sha256sum "$1" | cut -d' ' -f1; }

# lock-inputs.sh writes the nine lines the index and the files give.
r="$(new_repo lock)"
d="$r/tools/relay-disk"
serve 1.0-r0
expect 0 "wrote" sh "$d/lock-inputs.sh"
{
	f=alpine-minirootfs-3.21.7-x86_64.tar.gz
	echo "alpine-minirootfs.tar.gz $(sum "$FIX/serve/$f") $releases/$f"
	for p in $packages; do
		echo "$p.apk $(sum "$FIX/serve/$p-1.0-r0.apk") $main/$p-1.0-r0.apk"
	done
} >"$work/want.lock"
cmp -s "$work/want.lock" "$d/inputs.lock" || fail "lock-inputs.sh wrote: $(cat "$d/inputs.lock")"
expect 0 "newest build" sh "$d/lock-inputs.sh" --check

# With an index that names a newer build, --check exits 1 and changes nothing.
serve 1.0-r1
expect 1 "the index names $main/iptables-1.0-r1.apk" sh "$d/lock-inputs.sh" --check
cmp -s "$work/want.lock" "$d/inputs.lock" || fail "lock-inputs.sh --check changed inputs.lock"

# make-disk.sh, with the build scripts stubbed.
serve 1.0-r0
mv "$d/build-uki.sh.stub" "$d/build-uki.sh"
expect 1 "is not built" sh "$d/make-disk.sh" --check
expect 0 "installed dist/hyperv-relay-boot.vhdx (core=" sh "$d/make-disk.sh"
[ "$(cat "$r/dist/hyperv-relay-boot.link-channel")" = "WARDEN_LINK_CHANNEL=2" ] ||
	fail "no link-channel stamp beside the disk"
expect 0 "relay boot disk is current (core=" sh "$d/make-disk.sh"
expect 0 "relay boot disk is current (core=" sh "$d/make-disk.sh" --check

# A stale source stamp: --check exits 1 and changes nothing.
echo "core=v0 recipe=0" >"$r/dist/hyperv-relay-boot.source"
expect 1 "is stale: built from 'core=v0 recipe=0'" sh "$d/make-disk.sh" --check
[ "$(cat "$r/dist/hyperv-relay-boot.source")" = "core=v0 recipe=0" ] ||
	fail "make-disk.sh --check changed the source stamp"

# A disk with no stamp is rebuilt, from the cache alone: nothing is served.
rm -rf "$FIX/serve"
rm -f "$r/dist/hyperv-relay-boot.source" "$r/dist/hyperv-relay-boot.link-channel"
expect 0 "installed dist/hyperv-relay-boot.vhdx" sh "$d/make-disk.sh"
[ -f "$r/dist/hyperv-relay-boot.source" ] || fail "the rebuilt disk has no source stamp"

# A move refused because a build has the disk open (here a stub mv refuses
# it) leaves dist/ as it was: the old disk and both stamps, nothing beside.
real_mv="$(command -v mv)"
mkdir -p "$work/busy"
cat >"$work/busy/mv" <<EOF
#!/bin/sh
for a; do last="\$a"; done
case "\$last" in
*/hyperv-relay-boot.vhdx) echo "mv: cannot move: the file is in use" >&2; exit 1 ;;
esac
exec "$real_mv" "\$@"
EOF
chmod +x "$work/busy/mv"
echo "old disk" >"$r/dist/hyperv-relay-boot.vhdx"
listing() { (cd "$r/dist" && ls -A && sha256sum -- *); }
listing >"$work/dist.before"
expect 1 "a build is using $r/dist/hyperv-relay-boot.vhdx; run again when no build is running" \
	env PATH="$work/busy:$PATH" sh "$d/make-disk.sh" --force
listing >"$work/dist.after"
cmp -s "$work/dist.before" "$work/dist.after" ||
	fail "a refused move changed dist/: $(diff "$work/dist.before" "$work/dist.after")"
# With no build running, --force installs the new disk and stamps it.
expect 0 "installed dist/hyperv-relay-boot.vhdx (core=" sh "$d/make-disk.sh" --force
[ "$(cat "$r/dist/hyperv-relay-boot.vhdx")" = disk ] || fail "--force did not install the new disk"
[ "$(cat "$r/dist/hyperv-relay-boot.link-channel")" = "WARDEN_LINK_CHANNEL=2" ] ||
	fail "--force left no link-channel stamp"
[ "$(ls -A "$r/dist" | tr '\n' ' ')" = \
	"hyperv-relay-boot.link-channel hyperv-relay-boot.source hyperv-relay-boot.vhdx " ] ||
	fail "--force left other files in dist/: $(ls -A "$r/dist")"

# A download with another digest stops the recipe, and nothing is built.
blocked() { # name of the case
	[ ! -e "$r/dist" ] || fail "$1: something was installed"
	[ ! -e "$d/output" ] || fail "$1: something was built"
}
r="$(new_repo digest)"
d="$r/tools/relay-disk"
mv "$d/build-uki.sh.stub" "$d/build-uki.sh"
cp "$work/want.lock" "$d/inputs.lock"
serve 1.0-r0
echo other >"$FIX/serve/iptables-1.0-r0.apk"
expect 1 "tools/relay-disk: iptables.apk has SHA-256 $(sum "$FIX/serve/iptables-1.0-r0.apk"), inputs.lock says" \
	sh "$d/make-disk.sh"
blocked digest

# A 404 for a locked URL not yet in the cache.
serve 1.0-r0
echo "$main/iptables-1.0-r0.apk" >"$FIX/404"
expect 1 "tools/relay-disk: iptables.apk: $main/iptables-1.0-r0.apk answers 404" \
	sh "$d/make-disk.sh"
blocked 404

# Any other failed download.
rm -rf "$FIX/serve" "$FIX/404" "$d/.cache"
expect 1 "could not be fetched: curl: (6) Could not resolve host" sh "$d/make-disk.sh"
blocked fetch

# The real build-uki.sh with no relay binary.
r="$(new_repo uki)"
expect 1 "no relay binary at tools/relay-disk/.cache/warden-relay" \
	sh "$r/tools/relay-disk/build-uki.sh"

if [ "$fails" != 0 ]; then
	echo "recipe_test.sh: $fails failed" >&2
	exit 1
fi
echo "recipe_test.sh: ok"
