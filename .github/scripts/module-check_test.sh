#!/bin/sh
# The test of module-check.sh, service-deps.sh and core-tag.sh: each input
# they must refuse is refused, naming what is wrong, and the good ones pass.
set -eu

dir=$(dirname "$0")
tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT
failed=0

good_mod() {
	cat <<'EOF'
module github.com/buildwarden/buildwarden-driver-hyperv

go 1.26.3

require (
	github.com/Microsoft/go-winio v0.6.2
	github.com/buildwarden/buildwarden v0.7.0-dev.6
)
EOF
}
good_deps() {
	echo github.com/Microsoft/go-winio
	echo github.com/buildwarden/buildwarden-driver-hyperv
	echo golang.org/x/sys
}

# check <name> <text the refusal must hold, or "" for a pass>: runs
# module-check.sh on $tmp/go.mod, $tmp/tidy and $tmp/deps.
check() {
	if out=$(MODULE_CHECK_GOMOD=$tmp/go.mod MODULE_CHECK_TIDY=$tmp/tidy \
		MODULE_CHECK_DEPS=$tmp/deps sh "$dir/module-check.sh" 2>&1); then
		code=0
	else
		code=$?
	fi
	if [ -z "$2" ]; then
		[ "$code" = 0 ] || { echo "FAIL: $1: refused: $out" >&2; failed=1; }
	elif [ "$code" = 0 ] || ! printf '%s' "$out" | grep -qF "$2"; then
		echo "FAIL: $1: want a refusal holding \"$2\", got exit $code: $out" >&2
		failed=1
	fi
}
reset() {
	good_mod > "$tmp/go.mod"
	: > "$tmp/tidy"
	good_deps > "$tmp/deps"
}

reset
check "a good module" ""

reset
echo 'replace github.com/buildwarden/buildwarden => ../buildwarden' >> "$tmp/go.mod"
check "a replace" "has a replace directive"

reset
echo 'exclude golang.org/x/sys v0.1.0' >> "$tmp/go.mod"
check "an exclude" "has a exclude directive"

reset
sed 's/v0.7.0-dev.6/v0.7.0-dev.6.0.20261214120000-848a2027abcd/' "$tmp/go.mod" > "$tmp/m"
mv "$tmp/m" "$tmp/go.mod"
check "a pseudo-version" "v0.7.0-dev.6.0.20261214120000-848a2027abcd, which is not a tag"

reset
echo '+	github.com/example/extra v1.0.0 // indirect' > "$tmp/tidy"
check "an untidy module" "go mod tidy would change"

reset
echo github.com/buildwarden/buildwarden >> "$tmp/deps"
check "the kit among the service's modules" \
	"the service depends on the module github.com/buildwarden/buildwarden;"

# service-deps.sh on a go version -m listing.
listing() {
	printf 'x.exe: go1.26.3\n\tpath\tx\n\tmod\tx\t(devel)\n'
	printf '\tdep\tgithub.com/Microsoft/go-winio\tv0.6.2\th1:a=\n'
	printf '\tdep\tgolang.org/x/sys\tv0.47.0\th1:b=\n'
}
listing > "$tmp/listing"
if ! SERVICE_DEPS_LISTING=$tmp/listing sh "$dir/service-deps.sh" x.exe 2>/dev/null; then
	echo "FAIL: service-deps: the two modules should pass" >&2
	failed=1
fi
printf '\tdep\tgithub.com/buildwarden/buildwarden\tv0.7.0-dev.6\th1:c=\n' >> "$tmp/listing"
if out=$(SERVICE_DEPS_LISTING=$tmp/listing sh "$dir/service-deps.sh" x.exe 2>&1) ||
	! printf '%s' "$out" | grep -qF "links the module github.com/buildwarden/buildwarden;"; then
	echo "FAIL: service-deps: a third module should be refused by name: $out" >&2
	failed=1
fi

# core-tag.sh: what make pin-core takes.
for tag in v0.7.0 v0.7.0-dev.6 v1.2.3-rc.1; do
	sh "$dir/core-tag.sh" "$tag" 2>/dev/null || {
		echo "FAIL: core-tag: $tag should be accepted" >&2
		failed=1
	}
done
for tag in "" latest main 0.7.0 v0.7 v0.7.0-dev.6.0.20261214120000-848a2027abcd \
	v0.0.0-20261214120000-848a2027abcd; do
	if sh "$dir/core-tag.sh" "$tag" 2>/dev/null; then
		code=0
	else
		code=$?
	fi
	[ "$code" = 2 ] || {
		echo "FAIL: core-tag: \"$tag\" should exit 2, got $code" >&2
		failed=1
	}
done

exit $failed
