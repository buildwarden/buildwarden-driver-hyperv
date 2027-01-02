package hyperv

import (
	"github.com/buildwarden/buildwarden/driver/drivercmd"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The defaults of setup's NAT: the prefix and the host's address in it.
const (
	DefaultNATPrefix = protocol.NATPrefix
	DefaultHostIP    = protocol.HostIP
)

// storeCommands are the commands that read the cache directory.
var storeCommands = []string{drivercmd.CmdRun, drivercmd.CmdDoctor,
	drivercmd.CmdImagePrepare, drivercmd.CmdImageList, drivercmd.CmdImageVerify,
	drivercmd.CmdClean}

// relayCommands are the commands that read the relay's keys.
var relayCommands = []string{drivercmd.CmdRun, drivercmd.CmdDoctor}

// Settings are the hyperv driver's flags and keys
// (specs/driver-contract/v1.md, Configuration): the two common keys of the
// prepared image and the five of the relay's release and its VM's size, read
// in [driver.hyperv] and then in [driver]; the durable network, the Windows
// base image and the cache directory in [driver.hyperv]; the old name in
// [vm] of each key that had one, read until 1.0; and the flags of setup and
// image prepare. The driver reads no environment variable.
var Settings = []drivercmd.Setting{
	{Name: "image-refresh-after", Type: drivercmd.Age,
		Common: "image_refresh_after", Aliases: []string{"vm.image_refresh_after"},
		Commands: []string{drivercmd.CmdRun},
		Usage:    "age at which a prepared Windows image is refreshed in the background"},
	{Name: "image-min-grace", Type: drivercmd.Age,
		Common: "image_min_grace", Aliases: []string{"vm.image_min_grace"},
		Commands: []string{drivercmd.CmdRun},
		Usage:    "least evaluation grace a prepared Windows image must still have"},
	{Name: "relay-source", Type: drivercmd.String, Common: "relay_source",
		Commands: relayCommands,
		Usage: "where the relay's release comes from, a path or an https URL " +
			"(default " + defaultRelaySource + ")"},
	{Name: "relay-shapes", Type: drivercmd.StringList, Common: "relay_shapes",
		Commands: relayCommands,
		Usage: "what to take from the relay's release, in order (default [\"" +
			relayEntry + "\"], the one entry this driver runs)"},
	{Name: "relay-verify", Type: drivercmd.String, Common: "relay_verify",
		Commands: relayCommands,
		Usage: "what to check of the relay's release: none (default), manifest or " +
			"sha256:<hex>"},
	{Name: "relay-memory", Type: drivercmd.Int, Common: "relay_memory_mb",
		Commands: relayCommands,
		Usage: "the relay VM's memory in MiB, an even number up to this host's " +
			"(default and least: what the relay's release states)"},
	{Name: "relay-cpus", Type: drivercmd.Int, Common: "relay_cpus",
		Commands: relayCommands,
		Usage: "the relay VM's CPUs, from 1 to this host's (default 4, or half this " +
			"host's, rounded up, whichever is lower)"},
	{Name: "network", Type: drivercmd.String, Flag: "network",
		Key: "driver.hyperv.network", Aliases: []string{"vm.network"},
		Commands: []string{drivercmd.CmdRun, drivercmd.CmdDoctor, drivercmd.CmdSetup},
		Usage: "durable network whose NAT builds use (default: none, the network " +
			"service's own NAT)"},
	{Name: "windows-image", Type: drivercmd.String,
		Key: "driver.hyperv.windows_image", Aliases: []string{"vm.windows_image"},
		Commands: []string{drivercmd.CmdRun, drivercmd.CmdImagePrepare},
		Usage: "Windows base image, a URL or local path, for image prepare " +
			"with no source"},
	{Name: "windows-image-update", Type: drivercmd.String,
		Key:      "driver.hyperv.windows_image_update",
		Aliases:  []string{"vm.windows_image_update"},
		Commands: []string{drivercmd.CmdRun, drivercmd.CmdImagePrepare},
		Usage:    "auto (pick up new media at that URL) or reuse (keep the current base)"},
	{Name: "cache-dir", Type: drivercmd.String,
		Key: "driver.hyperv.cache_dir", Commands: storeCommands,
		Usage: "the driver's cache directory, an absolute path (default: " +
			`%LOCALAPPDATA%\buildwarden\hyperv)`},
	{Name: "nat-prefix", Type: drivercmd.String, Flag: "nat-prefix",
		Commands: []string{drivercmd.CmdSetup},
		Usage:    "CIDR of the durable network's NAT (default " + DefaultNATPrefix + ")"},
	{Name: "host-ip", Type: drivercmd.String, Flag: "host-ip",
		Commands: []string{drivercmd.CmdSetup},
		Usage: "the host's address on the durable network's NAT (default " +
			DefaultHostIP + ")"},
	{Name: "sha256", Type: drivercmd.String, Flag: "sha256",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "expected SHA256; verified and pinned"},
	{Name: "force", Type: drivercmd.Bool, Flag: "force",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "re-acquire even if a valid cached copy exists"},
	{Name: "name", Type: drivercmd.String, Flag: "name",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "registry name of the image (default windows-server-2025)"},
	{Name: "keep-vms", Type: drivercmd.Bool, Flag: "keep-vms",
		Commands: []string{drivercmd.CmdImagePrepare},
		Usage:    "leave the prepare VM and its disk for inspection"},
}

// networkOf is the durable network a command was configured with: --network
// or [driver.hyperv] network. An empty value is none configured; there is no
// default name.
func networkOf(set interface{ String(string) (string, bool) }) string {
	v, _ := set.String("network")
	return v
}
