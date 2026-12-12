#!/bin/sh
# The test of release-tag.sh: which tags publish a release.
set -eu

script=$(dirname "$0")/release-tag.sh
failed=0

accepted() {
	if got=$(sh "$script" "$1" 2>/dev/null) && [ "$got" = "$2" ]; then
		return
	fi
	echo "FAIL: $1 should be accepted as version $2" >&2
	failed=1
}

refused() {
	if got=$(sh "$script" "$1" 2>/dev/null) || [ -n "$got" ]; then
		echo "FAIL: $1 should be refused, and print nothing" >&2
		failed=1
	fi
}

accepted service/v1.2.3 1.2.3
accepted service/v0.1.0 0.1.0
accepted service/v10.20.30 10.20.30

refused service/v1.2.3-dev.1
refused service/v1.2.3-rc.1
refused service/v1.2
refused v1.2.3
refused service/v1.2.3.4
refused service/v01.2.3
refused service/1.2.3
refused xservice/v1.2.3
refused 'service/v1.2.3 x'
refused ''

if [ "$failed" -ne 0 ]; then
	exit 1
fi
echo "release-tag: ok"
