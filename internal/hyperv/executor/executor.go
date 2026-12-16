// Package executor holds the Windows guest executor, warden-io, that the
// driver stages into every build's seed. make executor builds it from the
// pinned github.com/buildwarden/buildwarden and the driver binary embeds it
// (build tag executor); nothing is looked for beside the binary and nothing
// is built at run time.
package executor

import (
	"bytes"
	"debug/buildinfo"

	"github.com/buildwarden/buildwarden/driver"
)

// core is the module the executor is built from.
const core = "github.com/buildwarden/buildwarden"

// Missing is what a driver built without the executor says, in run's
// refusal and in doctor's row.
const (
	Missing    = "this warden-driver-hyperv.exe was built without the guest executor"
	MissingFix = "build it with 'make build' in this driver's source, which embeds warden-io"
)

// Bytes returns the embedded executor, or a fixable error in a build that
// has none.
func Bytes() ([]byte, error) {
	if len(embedded) == 0 {
		return nil, driver.Fixable(MissingFix, "%s", Missing)
	}
	return embedded, nil
}

// Version is the version of github.com/buildwarden/buildwarden the embedded
// executor was built from, read from its build information; "" when there
// is no executor or it names none.
func Version() string { return versionOf(embedded) }

// versionOf reads a Go binary's main module version when that module is
// core's.
func versionOf(exe []byte) string {
	if len(exe) == 0 {
		return ""
	}
	info, err := buildinfo.Read(bytes.NewReader(exe))
	if err != nil || info.Main.Path != core {
		return ""
	}
	return info.Main.Version
}
