package hyperv

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// defaultRelaySource is the relay release a build runs when nothing names
// another: one release, moved by an ordinary change here, so that the relay
// a build gets does not depend on the day.
const defaultRelaySource = "https://github.com/buildwarden/buildwarden-relay/releases/" +
	"download/v1.0.0-dev.1/"

// relayEntry is the one entry this driver runs, and its default
// relay_shapes: the release's own disk for Hyper-V, which boots nothing else.
const relayEntry = "hyperv-vm/v1"

// byDefault is where a value nobody set comes from, as relaysource's
// messages put it.
const byDefault = "by the driver's default"

// relayDiskName is the release's disk in a build's work directory. Hyper-V
// knows a disk's format by its extension, which relaysource.Get gives none.
const relayDiskName = "relay-disk.vhdx"

// oldRelayFix is the fix of a relay that refuses a claim field it does not
// know: the relay is a release's, so another release is the remedy.
const oldRelayFix = "set relay_source to a newer relay release, or remove it to use " +
	"this driver's default"

// relayChoice is the relay a build runs and the size of its VM, as the
// relay's five keys name them, in the kit's terms.
type relayChoice struct {
	// source is relay_source or the driver's default, and where the place
	// that set it.
	source, where string
	shapes        relaysource.Preference
	check         relaysource.Check
	memory, cpus  relaysource.VMSetting
}

// relaySettings reads the relay the settings name. The kit has already
// refused a value that is not one. Nothing is downloaded.
func relaySettings(set driver.Settings) (relayChoice, error) {
	c := relayChoice{source: defaultRelaySource, where: byDefault,
		shapes: relaysource.Preference{Entries: []string{relayEntry}, Where: byDefault},
		memory: vmSetting(set, "relay-memory"), cpus: vmSetting(set, "relay-cpus")}
	if v, ok := set.String("relay-source"); ok {
		c.source, c.where = v, inFile(set, "relay-source")
	}
	var shapes []string
	if ok, err := set.Decode("relay-shapes", &shapes); err != nil {
		return relayChoice{}, err
	} else if ok {
		c.shapes = relaysource.Preference{Entries: shapes,
			Where: inFile(set, "relay-shapes")}
	}
	if v, ok := set.String("relay-verify"); ok {
		var err error
		c.check, err = relaysource.ParseCheck(v, inFile(set, "relay-verify"))
		if err != nil {
			return relayChoice{}, err
		}
	}
	return c, nil
}

// inFile is where a key was set, as relaysource's messages put it: they name
// the key themselves, so only the file is left of the source the kit gives,
// "<file> [table] key".
func inFile(set driver.Settings, name string) string {
	source := set.Source(name)
	if i := strings.LastIndex(source, " ["); i >= 0 {
		source = source[:i]
	}
	return "in " + source
}

func vmSetting(set driver.Settings, name string) relaysource.VMSetting {
	v, ok := set.Int(name)
	if !ok {
		return relaysource.VMSetting{}
	}
	return relaysource.VMSetting{Set: true, Value: v, Where: set.Source(name)}
}

// checkText is the check as relay_verify writes it.
func (c relayChoice) checkText() string {
	switch c.check.Kind {
	case "":
		return relaysource.CheckNone
	case relaysource.CheckSHA256:
		return relaysource.CheckSHA256 + ":" + c.check.Digest
	}
	return c.check.Kind
}

// hostLimits is the most a VM of this host can be given: Hyper-V refuses
// more virtual processors than the host has logical ones, and more startup
// memory than it has.
type hostLimits struct {
	cpus, memoryMiB int
}

// relaySize is the relay VM's size, which the kit decides (DRV-86) from the
// two keys, the release's figure and this host's limits. r is nil before the
// relay was got, in the probe of run and in doctor. Hyper-V takes startup
// memory only in steps of 2 MiB, so an odd figure, the release's included, is
// refused here, never rounded.
func (d *Driver) relaySize(c relayChoice, r *relaysource.Relay) (relaysource.VMSize,
	error) {
	host, err := d.limits()
	if err != nil {
		return relaysource.VMSize{}, fmt.Errorf("reading this host's size: %w", err)
	}
	size, err := relaysource.CheckVMSize(relaysource.VMSizeRequest{Driver: "hyperv",
		Memory: c.memory, CPUs: c.cpus,
		// Windows' figure may be odd, and the fix names it as a value to set.
		MaxMemory: &relaysource.VMLimit{Max: host.memoryMiB &^ 1, By: "this host has"},
		MaxCPUs:   &relaysource.VMLimit{Max: host.cpus, By: "this host has"},
		Relay:     r})
	switch {
	case err != nil:
		return relaysource.VMSize{}, err
	case size.MemoryMiB%2 == 0:
		return size, nil
	case c.memory.Set:
		// The probe refuses every odd key, before the relay is got, so the
		// release's figure is not known here: the lower value may be under it,
		// which the next run's refusal says, naming the figure. The one above
		// is within the host's even limit.
		fix := fmt.Sprintf("set it to %d or %d", size.MemoryMiB-1, size.MemoryMiB+1)
		if size.MemoryMiB == 1 { // 0 is below the least the key takes
			fix = fmt.Sprintf("set it to %d", size.MemoryMiB+1)
		}
		return relaysource.VMSize{}, driver.Fixable(fix,
			"%s: %d MiB is not a multiple of 2, which Hyper-V needs of a VM's memory",
			c.memory.Where, size.MemoryMiB)
	}
	return relaysource.VMSize{}, driver.Fixable(
		fmt.Sprintf("set relay_memory_mb to %d", size.MemoryMiB+1),
		"the relay release %s states %d MiB for %s, which is not a multiple of 2, "+
			"which Hyper-V needs of a VM's memory",
		c.source, size.MemoryMiB, relayEntry)
}

// fetchRelay gets the relay's disk into the build's work directory, where the
// relay VM's own disk is a child of it, and returns its path and the VM's
// size. What relay_verify checked is that copy, and the cache is never handed
// to Hyper-V. No other source is tried when this one fails (GLOBAL-10).
func (d *Driver) fetchRelay(ctx context.Context, c relayChoice, workDir string,
	stderr io.Writer) (string, relaysource.VMSize, error) {
	r, err := d.getRelay(ctx, relaysource.Request{Source: c.source, Where: c.where,
		Shapes: c.shapes, Compatible: []string{relayEntry}, Arch: guestArch,
		Check: c.check, Dir: workDir, CacheDir: driver.CacheDir(),
		Log: func(line string) { fmt.Fprintf(stderr, "[warden] %s\n", line) }})
	if err != nil {
		return "", relaysource.VMSize{}, err
	}
	size, err := d.relaySize(c, r)
	if err != nil {
		return "", relaysource.VMSize{}, err
	}
	disk := filepath.Join(workDir, relayDiskName)
	if err := os.Rename(r.Files[relaysource.RelayDisk].Path, disk); err != nil {
		return "", relaysource.VMSize{}, fmt.Errorf("naming the relay's disk: %w", err)
	}
	return disk, size, nil
}
