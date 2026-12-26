#!/bin/sh
# Builds the driver's release archive for a version, into dist/:
#   warden-driver-hyperv_<version>_windows_amd64.zip          the binary,
#                                                              LICENSE and
#                                                              docs/driver.md
#   warden-driver-hyperv_<version>_windows_amd64.zip.sha256   its checksum
# The binary is the one `make driver` builds, with the guest executor
# embedded and the version set at link time. The archive holds no network
# service, which a build needs, and no relay, which the driver downloads. CI's
# release-build job runs it; it publishes nothing.
set -eu

version=${1:?usage: driver-archive.sh <version>}
name=warden-driver-hyperv_${version}_windows_amd64
stage=dist/$name

make driver VERSION="$version"
mkdir -p "$stage"
cp dist/warden-driver-hyperv.exe "$stage/warden-driver-hyperv.exe"
cp LICENSE "$stage/LICENSE"
cp docs/driver.md "$stage/driver.md"

(cd "$stage" && zip -q -X "../$name.zip" warden-driver-hyperv.exe LICENSE driver.md)
(cd dist && sha256sum "$name.zip" > "$name.zip.sha256")
echo "dist/$name.zip"
cat "dist/$name.zip.sha256"
