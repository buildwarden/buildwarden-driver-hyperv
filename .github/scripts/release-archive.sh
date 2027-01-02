#!/bin/sh
# Builds the service's release archive for a version, into dist/:
#   warden-hyperv-service_<version>_windows_amd64.zip          the binary,
#                                                               LICENSE and
#                                                               docs/service.md
#   warden-hyperv-service_<version>_windows_amd64.zip.sha256   its checksum
# The binary is windows/amd64, without cgo, with -trimpath and the version
# set at link time, and is refused when any module but golang.org/x/sys and
# github.com/Microsoft/go-winio is linked into it (service-deps.sh). It
# fetches public Go modules and nothing else. The
# release workflow and CI's release-build job both run it; it publishes
# nothing.
set -eu

version=${1:?usage: release-archive.sh <version>}
name=warden-hyperv-service_${version}_windows_amd64
stage=dist/$name

mkdir -p "$stage"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
	-ldflags "-X main.version=$version" \
	-o "$stage/warden-hyperv-service.exe" ./cmd/warden-hyperv-service
sh "$(dirname "$0")/service-deps.sh" "$stage/warden-hyperv-service.exe"
cp LICENSE "$stage/LICENSE"
cp docs/service.md "$stage/service.md"

(cd "$stage" && zip -q -X "../$name.zip" warden-hyperv-service.exe LICENSE service.md)
(cd dist && sha256sum "$name.zip" > "$name.zip.sha256")
echo "dist/$name.zip"
cat "dist/$name.zip.sha256"
