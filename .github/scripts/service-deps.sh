#!/bin/sh
# Checks a built warden-hyperv-service.exe: the modules linked into it, the
# dep lines of go version -m, are exactly golang.org/x/sys and
# github.com/Microsoft/go-winio. Any other module, BuildWarden's kit
# included, is refused by name.
#
# The script's own test gives it go version -m's output in the file
# SERVICE_DEPS_LISTING names.
set -eu

exe=${1:?usage: service-deps.sh <warden-hyperv-service.exe>}
if [ -n "${SERVICE_DEPS_LISTING:-}" ]; then
	listing=$(cat "$SERVICE_DEPS_LISTING")
else
	listing=$(go version -m "$exe")
fi

deps=$(printf '%s\n' "$listing" | awk '$1 == "dep" { print $2 }' | sort -u)
bad=0
for module in $deps; do
	case $module in
	golang.org/x/sys | github.com/Microsoft/go-winio) ;;
	*)
		echo "service-deps: $exe links the module $module; the service may link only golang.org/x/sys and github.com/Microsoft/go-winio" >&2
		bad=1
		;;
	esac
done
for module in golang.org/x/sys github.com/Microsoft/go-winio; do
	if ! printf '%s\n' "$deps" | grep -qx "$module"; then
		echo "service-deps: $exe does not link $module" >&2
		bad=1
	fi
done
exit $bad
