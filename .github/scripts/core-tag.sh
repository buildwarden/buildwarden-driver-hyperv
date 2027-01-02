#!/bin/sh
# Checks a version of github.com/buildwarden/buildwarden: a tag,
# v<major>.<minor>.<patch> with an optional pre-release. make pin-core runs
# it on the value it was given, and module-check.sh on the version go.mod
# pins. It refuses an empty value, any other form and a pseudo-version (one
# that ends in a 14-digit time and a 12-digit commit), prints the usage and
# exits 2; it changes nothing either way.
set -eu

tag=${1:-}
usage() {
	echo "pin-core: $1" >&2
	echo "usage: make pin-core CORE_TAG=v<major>.<minor>.<patch>[-<pre-release>]" >&2
	exit 2
}

[ -n "$tag" ] || usage "CORE_TAG is not set"
if ! printf '%s\n' "$tag" |
	grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$'; then
	usage "\"$tag\" is not a tag of that form"
fi
if printf '%s\n' "$tag" | grep -Eq '[.-][0-9]{14}-[0-9a-f]{12}$'; then
	usage "\"$tag\" is a pseudo-version, not a tag"
fi
