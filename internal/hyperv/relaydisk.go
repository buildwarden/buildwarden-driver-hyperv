package hyperv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// The relay boot disk is the relay VM's whole system. The driver finds it
// beside its own binary and nowhere else; no key, flag or variable names
// another place. Three files live there:
//
//	hyperv-relay-boot.vhdx          the disk, the parent of each build's relay overlay
//	hyperv-relay-boot.link-channel  one line, WARDEN_LINK_CHANNEL=2
//	hyperv-relay-boot.source        the recipe's own stamp; the driver never reads it
//
// tools/relay-disk/make-disk.sh builds them.

// relayDiskName is the disk's file name. It carries the driver's name: the
// directory may also hold warden.exe and other drivers.
const relayDiskName = "hyperv-relay-boot.vhdx"

// relayBootChannel is the link-channel stamp make-disk.sh writes beside the
// disk: 2 is a disk whose init reads the per-build relay seed and whose
// relay takes upstream_dns in the claim. It states the disk's boot
// interface, not who built the disk.
const relayBootChannel = 2

// relayDiskSource finds the disk beside the driver binary.
var relayDiskSource = relaysource.Bundled("", relaysource.File{
	Role: relaysource.RelayDisk, Release: relayDiskName})

// relayDiskFix is the one fix of every refusal of the disk.
func relayDiskFix(dir string) string {
	return "build it from this driver's source at " + Version +
		" (buildwarden/buildwarden-driver-hyperv: tools/relay-disk/make-disk.sh, " +
		"in Git Bash, needs WSL), then put " + relayDiskName + " and " +
		relayStampPath(relayDiskName) + " in " + dir
}

// relayStampPath is the link-channel stamp of a disk: its stem plus
// .link-channel.
func relayStampPath(disk string) string {
	return strings.TrimSuffix(disk, filepath.Ext(disk)) + ".link-channel"
}

// exeDir is the directory of the path the driver was started from.
func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "the driver's directory"
	}
	return filepath.Dir(exe)
}

// errRelayMissing is in the chain of the refusal of a disk that is not
// beside the driver, which doctor's row says in its own short form.
var errRelayMissing = errors.New("the relay boot disk is not beside the driver")

// relayDisk resolves the relay boot disk and checks it: found beside the
// driver as a regular file, the configured digest checks (none unless a
// later item configures one), then the link-channel stamp. Each refusal is
// fixable and raised before anything of a build exists.
func relayDisk(ctx context.Context, src relaysource.RelaySource, dir string) (string, error) {
	fix := relayDiskFix(dir)
	missing := tagged{tag: errRelayMissing, error: driver.Fixable(fix,
		"the relay boot disk %s is not beside the driver (looked in %s)",
		relayDiskName, dir)}
	relay, err := src.Relay(ctx)
	// The source's second place, a source tree, is not beside the driver.
	if err != nil || relay.Origin != "bundled" {
		return "", missing
	}
	disk := relay.Files[relaysource.RelayDisk].Path
	if info, err := os.Stat(disk); err != nil || !info.Mode().IsRegular() {
		return "", missing
	}
	if err := relay.Verify(); err != nil {
		return "", err
	}
	stamp := relayStampPath(disk)
	n, err := buildlink.ReadStamp(stamp)
	switch {
	case errors.Is(err, buildlink.ErrNoStamp):
		return "", driver.Fixable(fix,
			"the relay boot disk %s has no link-channel stamp (%s)", disk, stamp)
	case err != nil:
		return "", driver.Fixable(fix, "the relay boot disk %s: %v", disk, err)
	case n != relayBootChannel:
		return "", driver.Fixable(fix,
			"the relay boot disk %s holds link channel %d; this driver needs %d",
			disk, n, relayBootChannel)
	}
	return disk, nil
}
