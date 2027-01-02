#!/bin/sh
# Prints the version of a release tag of the service, or refuses the tag.
# Only a tag of the exact form service/v<major>.<minor>.<patch> publishes a
# release: a -dev or -rc tag, which any login with write access can create,
# publishes nothing.
set -eu

tag=${1:-}
if printf '%s\n' "$tag" | grep -Eqx 'service/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'; then
	printf '%s\n' "${tag#service/v}"
	exit 0
fi
echo "release-tag: '$tag' is not service/v<major>.<minor>.<patch>; nothing is published" >&2
exit 1
