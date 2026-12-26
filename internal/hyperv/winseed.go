package hyperv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/winguest"
)

// Windows guest seeds for the Hyper-V driver. Both are directories packaged as
// a DVD ISO (makeISO) and found by volume label:
//
//   - The build seed (winguest.SeedLabel) carries warden-io.exe and
//     warden-run.ps1. The prepared image's warden-run startup task finds it and
//     runs warden-run.ps1 as SYSTEM, exactly as on qemu.
//   - The prepare seed (winguest.PrepareSeedLabel, staged by
//     winguest.StagePrepareSeed) carries the OOBE answer file and
//     warden-prepare.ps1, which turns a generalized image into a prepared
//     layer (see prepare.go).
//
// Staging is pure I/O, so it is tested on any platform.

// isoLock serializes IMAPI2 image creation across warden processes on the
// host: IMAPI2FS.MsftFileSystemImage fails to instantiate (c0aab138) when two
// processes create an image at once, and two builds starting together make
// four (each build's seed and its relay's).
const isoLock = "hyperv-iso"

// withISOLock runs makeISO while holding isoLock, taken with lock, and only
// around it, so the wait is never longer than one other image.
func withISOLock(lock func(string) (func(), error), makeISO func() error) error {
	unlock, err := lock(isoLock)
	if err != nil {
		return fmt.Errorf("ISO lock: %w", err)
	}
	defer unlock()
	return makeISO()
}

// stageSeedDir writes the per-build seed into <workDir>/seed: the guest
// executor, whose bytes the driver carries, as warden-io.exe, and
// warden-run.ps1 for the build link, which first corrects the guest's clock.
// now is the host's time, in the host's zone.
func stageSeedDir(workDir string, executor []byte, link buildlink.Link,
	now time.Time) (string, error) {
	seedDir := filepath.Join(workDir, "seed")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		return "", fmt.Errorf("seed dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "warden-io.exe"), executor,
		0o755); err != nil {
		return "", fmt.Errorf("stage warden-io.exe: %w", err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "warden-run.ps1"),
		[]byte(guestClockPS1(now)+winguest.WardenRunPS1(link)), 0o644); err != nil {
		return "", fmt.Errorf("write warden-run.ps1: %w", err)
	}
	return seedDir, nil
}

// guestClockPS1 is warden-run.ps1's first line. Hyper-V sets the build VM's
// firmware clock to the host's local time, the guest reads it as local time in
// its own zone, and the VM's integration services, which would correct it, are
// off. So the guest's clock is wrong by the difference of the two zones'
// offsets from UTC, and the line moves it by that, before the executor opens a
// connection. The guest's offset is read there: the prepared image is in UTC,
// an --image disk may not be.
func guestClockPS1(now time.Time) string {
	_, east := now.Zone()
	return fmt.Sprintf("Set-Date -Date (Get-Date).AddSeconds("+
		"[TimeZoneInfo]::Local.GetUtcOffset((Get-Date)).TotalSeconds - (%d)) | "+
		"Out-Null\n", east)
}

// buildSeed assembles the seed ISO the build VM boots with: the WARDEN
// volume the prepared image's warden-run task looks for.
func (d *Driver) buildSeed(ctx context.Context, workDir string, executor []byte,
	link buildlink.Link) (seedISO string, err error) {
	seedDir, err := stageSeedDir(workDir, executor, link, d.now())
	if err != nil {
		return "", err
	}
	seedISO = filepath.Join(workDir, "seed.iso")
	return seedISO, d.makeISO(ctx, seedDir, seedISO, winguest.SeedLabel)
}

// buildPrepareSeed stages the prepare seed in workDir and packs it as an
// ISO labelled winguest.PrepareSeedLabel. It returns the ISO and the staged
// directory, whose files are the prepared layer's recorded inputs.
func (d *Driver) buildPrepareSeed(ctx context.Context, workDir string) (seedISO,
	seedDir string, err error) {
	seedDir = filepath.Join(workDir, "prepare-seed")
	if err := winguest.StagePrepareSeed(seedDir, "amd64"); err != nil {
		return "", "", err
	}
	seedISO = filepath.Join(workDir, "prepare-seed.iso")
	return seedISO, seedDir, d.makeISO(ctx, seedDir, seedISO, winguest.PrepareSeedLabel)
}

// makeISO packs seedDir into an ISO with the in-box IMAPI2 COM API through
// PowerShell, under isoLock. IMAPI2 needs no elevation and writes a Joliet
// image, so the seed's long file names survive and Windows gives the mounted
// DVD a drive letter. The image's stream is saved with a small Add-Type
// helper.
func (d *Driver) makeISO(ctx context.Context, seedDir, outISO, label string) error {
	script, v := isoScript(seedDir, outISO, label)
	return withISOLock(driver.HostLock, func() error {
		if _, err := d.ps.done(ctx, "packing the seed image "+outISO, psLimit,
			script, v); err != nil {
			return fmt.Errorf("seed image %s: %w", outISO, err)
		}
		return nil
	})
}

// isoScript is makeISO's script and the three values it reads.
func isoScript(seedDir, outISO, label string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @"
using System;
using System.IO;
using System.Runtime.InteropServices;
using System.Runtime.InteropServices.ComTypes;
public static class WardenIso {
  public static void Save(object comStream, string path) {
    IStream s = (IStream)comStream;
    System.Runtime.InteropServices.ComTypes.STATSTG stat; s.Stat(out stat, 1);
    int size = (int)stat.cbSize;
    byte[] buf = new byte[size];
    IntPtr read = Marshal.AllocHGlobal(8);
    try { s.Read(buf, size, read); File.WriteAllBytes(path, buf); }
    finally { Marshal.FreeHGlobal(read); }
  }
}
"@
$fsi = New-Object -ComObject IMAPI2FS.MsftFileSystemImage
$fsi.FileSystemsToCreate = 3   # ISO9660 (1) + Joliet (2)
$fsi.VolumeName = %[1]s
$fsi.Root.AddTree(%[2]s, $false)
$result = $fsi.CreateResultImage()
[WardenIso]::Save($result.ImageStream, %[3]s)
'%[4]s'
`, v.add(label), v.add(seedDir), v.add(outISO), psDone)
	return script, v
}
