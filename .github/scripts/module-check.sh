#!/bin/sh
# make lint's checks of this module's go.mod and of what the service
# imports:
#   - go.mod has no replace and no exclude directive, and requires
#     github.com/buildwarden/buildwarden at a tag, not a pseudo-version;
#   - go mod tidy would change nothing;
#   - the service's packages and their tests depend on exactly three
#     modules: this one, golang.org/x/sys and github.com/Microsoft/go-winio.
# It lints the tracked go.mod; nothing checks at build or run time which
# core a driver was built from.
#
# The script's own test gives it its inputs: MODULE_CHECK_GOMOD=<file> is the
# go.mod to read, MODULE_CHECK_TIDY=<file> holds go mod tidy -diff's output
# and MODULE_CHECK_DEPS=<file> the service's module list.
set -eu

core=github.com/buildwarden/buildwarden
self=github.com/buildwarden/buildwarden-driver-hyperv
gomod=${MODULE_CHECK_GOMOD:-go.mod}
bad=0
refuse() {
	echo "module-check: $1" >&2
	bad=1
}

for directive in replace exclude; do
	line=$(grep -E "^$directive[[:space:](]" "$gomod" | head -n 1) || true
	if [ -n "$line" ]; then
		refuse "$gomod has a $directive directive: $line"
	fi
done

version=$(awk -v m="$core" \
	'$1 == m { print $2 } $1 == "require" && $2 == m { print $3 }' "$gomod" | head -n 1)
if [ -z "$version" ]; then
	refuse "$gomod does not require $core"
elif ! sh "$(dirname "$0")/core-tag.sh" "$version" 2>/dev/null; then
	refuse "$gomod pins $core at $version, which is not a tag (move the pin with make pin-core)"
fi

if [ -n "${MODULE_CHECK_TIDY:-}" ]; then
	tidy=$(cat "$MODULE_CHECK_TIDY")
else
	# The diff is on standard output; what go prints while it downloads is
	# not one. A tidy that fails without a diff is refused with its error.
	errors=$(mktemp)
	if ! tidy=$(GOWORK=off GOFLAGS=-mod=mod go mod tidy -diff 2>"$errors") &&
		[ -z "$tidy" ]; then
		tidy=$(cat "$errors")
	fi
	rm -f "$errors"
fi
if [ -n "$tidy" ]; then
	refuse "go mod tidy would change go.mod or go.sum:"
	printf '%s\n' "$tidy" >&2
fi

if [ -n "${MODULE_CHECK_DEPS:-}" ]; then
	deps=$(cat "$MODULE_CHECK_DEPS")
else
	deps=$(GOWORK=off GOOS=windows go list -deps -test \
		-f '{{with .Module}}{{.Path}}{{end}}' \
		./internal/service/... ./cmd/warden-hyperv-service | sort -u)
fi
for module in $deps; do
	case $module in
	"$self" | golang.org/x/sys | github.com/Microsoft/go-winio) ;;
	*) refuse "the service depends on the module $module; it may depend only on golang.org/x/sys and github.com/Microsoft/go-winio" ;;
	esac
done

exit $bad
